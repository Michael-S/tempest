package servermain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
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
	view.set(grain.MainView_ServerToClient(fake))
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

func saveCap(t *testing.T, api grain.SandstormApi, persist grain.AppPersistent) []byte {
	t.Helper()
	fut, rel := api.Save(context.Background(), func(p grain.SandstormApi_save_Params) error {
		return p.SetCap(capnp.Client(persist.AddRef()))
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
	defer func() { _ = db.Close() }()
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
	defer func() { _ = db.Close() }()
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
	ref, found, err := tx.FindGrainObjectRef("grain123", "grain123", oid)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "board", ref.Label)
}

func TestSaveConcurrent(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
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
	_, found, err := tx.FindGrainObjectRef("grain123", "grain123", oid)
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

// TestStoreSavedObjectConcurrentSavesReturnSameToken drives the write path
// directly (without the capnp server) to cover the RetryWrite conversion:
// every concurrent saver of one object must return the same token and none may
// fail with a SQLITE_BUSY error.
func TestStoreSavedObjectConcurrentSavesReturnSameToken(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	store := session.NewStore([][32]byte{{}})
	api, _, _ := newSaveTestAPI(db, store, "grain123")

	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, 1234)

	const n = 10
	tokens := make([][]byte, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tokens[i], errs[i] = api.storeSavedObject(context.Background(), oid, "board")
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		require.NoError(t, errs[i])
		assert.Equal(t, tokens[0], tokens[i],
			"every concurrent save of one object must return the same token")
	}
}

func TestRestoreWrongGrainFails(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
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
	defer func() { _ = db2.Close() }()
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

// ---- M4-03b: drop, deleted, revocation -------------------------------------

func objectIDPtr(t *testing.T, marker uint64) capnp.Ptr {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, marker)
	return oid.ToPtr()
}

func dropCap(t *testing.T, api grain.SandstormApi, token []byte) {
	t.Helper()
	fut, rel := api.Drop(context.Background(), func(p grain.SandstormApi_drop_Params) error {
		return p.SetToken(token)
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
}

func deletedObject(t *testing.T, api grain.SandstormApi, marker uint64) {
	t.Helper()
	fut, rel := api.Deleted(context.Background(), func(p grain.SandstormApi_deleted_Params) error {
		return p.SetRef(objectIDPtr(t, marker))
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
}

// addKeyringView attaches an object to an account's keyring the way
// SessionContext.openView does (M4-02b). It is the second kind of persistent
// reference to a grain object: not the grain's to delete, but still a use of
// the object.
func addKeyringView(t *testing.T, db database.DB, account, grainID string, marker uint64) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, marker)
	_, err = tx.AccountKeyring(types.AccountID(account)).AddView(
		types.GrainID(grainID), oid, []bool{true})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
}

// countRefs is CountRefsToObject by object marker, closing its own transaction
// so the server code under test can open one.
func countRefs(t *testing.T, db database.DB, grainID string, marker uint64) int {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, marker)
	n, err := tx.CountRefsToObject(types.GrainID(grainID), oid)
	require.NoError(t, err)
	return n
}

func TestDropIsIdempotent(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	store := session.NewStore([][32]byte{{}})
	_, api, view := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	persistClient := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 21, label: "doc"})
	defer persistClient.Release()
	token := saveCap(t, api, persistClient)

	dropCap(t, api, token)
	dropCap(t, api, token)
	dropCap(t, api, []byte("a token that was never saved"))

	assert.Equal(t, 0, countRefs(t, db, "grain123", 21))
	assert.Equal(t, []uint64{21}, view.droppedIDs(),
		"MainView.drop runs once, for the drop that removed the last reference")

	fut, rel := api.Restore(context.Background(), func(p grain.SandstormApi_restore_Params) error {
		return p.SetToken(token)
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err, "a dropped token must not restore")
}

func TestDropCallsMainViewDropOnlyWhenLastRef(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	store := session.NewStore([][32]byte{{}})
	_, api, view := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	// Object 31: the grain saved it, and a user has it open in their keyring.
	// Dropping the grain's token must not tell the app to free the object.
	sharedPersist := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 31, label: "shared"})
	defer sharedPersist.Release()
	sharedToken := saveCap(t, api, sharedPersist)
	addKeyringView(t, db, "id_alice", "grain123", 31)

	// Object 32: only the grain's token refers to it.
	ownPersist := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 32, label: "own"})
	defer ownPersist.Release()
	ownToken := saveCap(t, api, ownPersist)

	// The step's "two tokens for one object" case cannot exist: save() dedupes
	// by object id and the sturdyrefs_grain_object unique index forbids a
	// second grain-held row (M4-03a). A keyring view is the other reference
	// kind, so last-ref is exercised with one.
	dropCap(t, api, sharedToken)
	assert.Empty(t, view.droppedIDs(),
		"a user's keyring view still refers to object 31")
	assert.Equal(t, 1, countRefs(t, db, "grain123", 31))

	dropCap(t, api, ownToken)
	assert.Equal(t, []uint64{32}, view.droppedIDs(),
		"dropping the only reference to object 32 tells the app once")
	assert.Equal(t, 0, countRefs(t, db, "grain123", 32))
}

func TestDeletedRemovesAllRefs(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	store := session.NewStore([][32]byte{{}})
	_, api, view := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	firstPersist := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 41})
	defer firstPersist.Release()
	firstToken := saveCap(t, api, firstPersist)

	secondPersist := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 42})
	defer secondPersist.Release()
	saveCap(t, api, secondPersist)

	openPersist := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 43})
	defer openPersist.Release()
	saveCap(t, api, openPersist)
	addKeyringView(t, db, "id_bob", "grain123", 43)

	deletedObject(t, api, 41)

	assert.Equal(t, 0, countRefs(t, db, "grain123", 41),
		"deleted() removes the grain's reference to the object")
	assert.Equal(t, 1, countRefs(t, db, "grain123", 42),
		"deleted() must not touch another object")
	assert.Equal(t, []uint64{41}, view.droppedIDs())

	// Object 43: the grain's own row goes, but a user still has it open, so the
	// app is not told to free it and the keyring row survives.
	deletedObject(t, api, 43)
	assert.Equal(t, 1, countRefs(t, db, "grain123", 43),
		"a user's keyring view is not the grain's to delete")
	assert.Equal(t, []uint64{41}, view.droppedIDs())

	fut, rel := api.Restore(context.Background(), func(p grain.SandstormApi_restore_Params) error {
		return p.SetToken(firstToken)
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err, "a deleted object's token must not restore")
}

func TestDeletedIsIdempotent(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	store := session.NewStore([][32]byte{{}})
	_, api, view := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	persistClient := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 51})
	defer persistClient.Release()
	saveCap(t, api, persistClient)

	deletedObject(t, api, 51)
	deletedObject(t, api, 51) // already gone: no row, no second MainView.drop
	deletedObject(t, api, 77) // an object this grain never saved: no-op

	assert.Equal(t, []uint64{51}, view.droppedIDs(),
		"MainView.drop must not fire again for an object with no refs")
	assert.Equal(t, 0, countRefs(t, db, "grain123", 51))
}

func TestDropDoesNotDeleteOtherObjects(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	store := session.NewStore([][32]byte{{}})
	_, api, view := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	dropped := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 61})
	defer dropped.Release()
	droppedToken := saveCap(t, api, dropped)

	kept := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 62})
	defer kept.Release()
	keptToken := saveCap(t, api, kept)

	target := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 62})
	defer target.Release()
	view.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		require.Equal(t, uint64(62), oid.Uint64(0))
		return capnp.Client(target.AddRef()), nil
	}

	dropCap(t, api, droppedToken)

	assert.Equal(t, 0, countRefs(t, db, "grain123", 61))
	assert.Equal(t, 1, countRefs(t, db, "grain123", 62))
	assert.Equal(t, []uint64{61}, view.droppedIDs(),
		"the app is only told about the object that lost its last reference")

	got := restoreCap(t, api, keptToken)
	defer got.Release()
	assert.True(t, got.IsSame(capnp.Client(target)),
		"the other object still restores after a sibling is dropped")
}

func TestGrainSavedCapabilitiesOmitsToken(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	store := session.NewStore([][32]byte{{}})
	_, api, _ := newSaveTestAPI(db, store, "grain123")
	defer api.Release()

	persistClient := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 71, label: "address book"})
	defer persistClient.Release()
	token := saveCap(t, api, persistClient)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	caps, err := tx.GrainSavedCapabilities("grain123")
	require.NoError(t, err)
	require.Len(t, caps, 1)

	entry := caps[0]
	assert.Equal(t, "address book", entry.Label)
	require.True(t, entry.ObjectID.IsValid())
	assert.Equal(t, uint64(71), entry.ObjectID.Uint64(0))
	want := sha256.Sum256(token)
	assert.Equal(t, want[:8], entry.TokenHashPrefix,
		"the owner listing carries a hash prefix, not the token")
	assert.False(t, bytes.Contains(entry.TokenHashPrefix, token),
		"no form of the bearer token may appear in the listing")
}
