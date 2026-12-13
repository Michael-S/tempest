package servermain

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// fakeAppPersistent is an AppPersistent that hands back a fixed object id so
// tests can save it repeatedly and compare tokens.
type fakeAppPersistent struct {
	marker uint64
	label  string
}

func (f *fakeAppPersistent) Save(_ context.Context, p grain.AppPersistent_save) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	oid, err := capnp.NewStruct(results.Segment(), capnp.ObjectSize{DataSize: 8})
	if err != nil {
		return err
	}
	oid.SetUint64(0, f.marker)
	if err := results.SetObjectId(oid.ToPtr()); err != nil {
		return err
	}
	label, err := util.NewLocalizedText(results.Segment())
	if err != nil {
		return err
	}
	if err := label.SetDefaultText(f.label); err != nil {
		return err
	}
	return results.SetLabel(label)
}

// openTestDBFile opens an on-disk database. The concurrency and restart tests
// need real persistence: ":memory:" gives each pooled connection its own
// database, and a reopened server must see rows written before it started.
func openTestDBFile(t *testing.T) (database.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sqlite3")
	sqlDB, err := sql.Open("sqlite3", "file:"+path+"?_busy_timeout=10000")
	require.NoError(t, err)
	require.NoError(t, sqlDB.Ping())
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	return db, path
}

func reopenTestDB(t *testing.T, path string) database.DB {
	t.Helper()
	sqlDB, err := sql.Open("sqlite3", "file:"+path+"?_busy_timeout=10000")
	require.NoError(t, err)
	require.NoError(t, sqlDB.Ping())
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	return db
}

func newSaveTestAPI(db database.DB, store session.Store, grainID string) (*sandstormApiImpl, grain.SandstormApi, *fakeMainView) {
	view := &grainMainView{}
	fake := &fakeMainView{}
	view.set(grain.MainView(grain.MainView_ServerToClient(fake)))
	api := &sandstormApiImpl{
		db:       db,
		sessions: store,
		grainID:  types.GrainID(grainID),
		view:     view,
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	client := grain.SandstormApi_ServerToClient(api)
	return api, client, fake
}

func saveCap(t *testing.T, api grain.SandstormApi, cap grain.AppPersistent) []byte {
	t.Helper()
	fut, rel := api.Save(context.Background(), func(p grain.SandstormApi_save_Params) error {
		return p.SetCap(capnp.Client(cap.AddRef()))
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	token, err := res.Token()
	require.NoError(t, err)
	return append([]byte(nil), token...)
}

func restoreCap(t *testing.T, api grain.SandstormApi, token []byte) capnp.Client {
	t.Helper()
	fut, rel := api.Restore(context.Background(), func(p grain.SandstormApi_restore_Params) error {
		return p.SetToken(token)
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	return res.Cap().AddRef()
}

func TestSaveRestoreRoundTrip(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer db.Close()
	store := session.NewStore([][32]byte{{}})
	_, api, view := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	persistClient := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 42, label: "board"})
	defer persistClient.Release()

	// What MainView.restore hands back; it must be the capability restore()
	// returns to the app.
	restoredTarget := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 42, label: "board"})
	defer restoredTarget.Release()
	restoredMarker := uint64(0)
	view.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		restoredMarker = oid.Uint64(0)
		return capnp.Client(restoredTarget.AddRef()), nil
	}

	token := saveCap(t, api, persistClient)
	require.NotEmpty(t, token)

	got := restoreCap(t, api, token)
	defer got.Release()
	assert.True(t, got.IsSame(capnp.Client(restoredTarget)),
		"restore must return the capability MainView.restore produced")
	assert.Equal(t, uint64(42), restoredMarker,
		"MainView.restore must receive the object id the app saved")
}

func TestSaveDedupesByObjectID(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer db.Close()
	store := session.NewStore([][32]byte{{}})
	_, api, _ := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	persistClient := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 7, label: "board"})
	defer persistClient.Release()

	first := saveCap(t, api, persistClient)
	second := saveCap(t, api, persistClient)
	assert.Equal(t, first, second, "saving the same object must return the same token")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, 7)
	ref, found, err := tx.FindGrainObjectRef("grain123", oid)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "board", ref.Label)
}

func TestSaveConcurrent(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer db.Close()
	store := session.NewStore([][32]byte{{}})
	impl, api, _ := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	const n = 10
	tokens := make([][]byte, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// capnp's in-process local server shares an args buffer between
			// callers, so each goroutine needs its own client (and its own
			// fake app) to make the calls genuinely concurrent. What must
			// serialize is the database write, not the test harness.
			client := grain.SandstormApi_ServerToClient(impl)
			defer client.Release()
			persist := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 99, label: "board"})
			defer persist.Release()
			fut, rel := client.Save(context.Background(), func(p grain.SandstormApi_save_Params) error {
				return p.SetCap(capnp.Client(persist.AddRef()))
			})
			defer rel()
			res, err := fut.Struct()
			if err != nil {
				errs[i] = err
				return
			}
			tok, err := res.Token()
			tokens[i] = append([]byte(nil), tok...)
			errs[i] = err
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		require.NoError(t, errs[i])
		assert.Equal(t, tokens[0], tokens[i],
			"every concurrent save of one object must return the same token")
	}

	// The unique index forbids a second row for the same object; the
	// de-duplicated token above is the one the surviving row stores.
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, 99)
	_, found, err := tx.FindGrainObjectRef("grain123", oid)
	require.NoError(t, err)
	require.True(t, found)
	_, err = tx.SaveSturdyRef(
		database.SturdyRefKey{Token: []byte("second-token"), OwnerType: "grain", Owner: "grain123"},
		database.SturdyRefValue{
			Expires:  time.Now().Add(time.Hour),
			GrainID:  "grain123",
			ObjectID: oid,
		},
	)
	require.Error(t, err, "the unique index must reject a second row for the same object")
}

func TestRestoreWrongGrainFails(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer db.Close()
	store := session.NewStore([][32]byte{{}})
	_, api, view := newSaveTestAPI(db, store, "grain123")
	defer api.Release()
	view.restoreFunc = func(capnp.Struct) (capnp.Client, error) {
		return capnp.Client(grain.AppPersistent_ServerToClient(&fakeAppPersistent{})), nil
	}

	persistClient := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 1})
	defer persistClient.Release()
	token := saveCap(t, api, persistClient)

	_, other, _ := newSaveTestAPI(db, store, "grain456")
	defer other.Release()
	fut, rel := other.Restore(context.Background(), func(p grain.SandstormApi_restore_Params) error {
		return p.SetToken(token)
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err, "a token from another grain must not restore")
}

func TestSaveSurvivesServerRestart(t *testing.T) {
	db, path := openTestDBFile(t)
	store := session.NewStore([][32]byte{{}})
	_, api, _ := newSaveTestAPI(db, store, "grain123")

	persistClient := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 55, label: "board"})
	defer persistClient.Release()
	token := saveCap(t, api, persistClient)
	api.Release()
	require.NoError(t, db.Close())

	// A new server process reopens the database and a new container provides
	// the app's MainView; the token alone must still restore.
	db2 := reopenTestDB(t, path)
	defer db2.Close()
	store2 := session.NewStore([][32]byte{{}})
	_, api2, view2 := newSaveTestAPI(db2, store2, "grain123")
	defer api2.Release()
	target := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 55})
	defer target.Release()
	restoredMarker := uint64(0)
	view2.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		restoredMarker = oid.Uint64(0)
		return capnp.Client(target.AddRef()), nil
	}

	got := restoreCap(t, api2, token)
	defer got.Release()
	assert.True(t, got.IsSame(capnp.Client(target)))
	assert.Equal(t, uint64(55), restoredMarker)
}
