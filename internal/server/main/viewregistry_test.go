package servermain

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// viewTestObjectID is the object id a fake app hands back from save() for a
// given marker; openView must find the same id in the database.
func viewTestObjectID(t *testing.T, marker uint64) capnp.Struct {
	t.Helper()
	_, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
	require.NoError(t, err)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, marker)
	return oid
}

// saveViewForGrain records the sturdyRef that SandstormApi.save would have
// written for a view the app saved (M4-03a), so openView can find it.
func saveViewForGrain(t *testing.T, db database.DB, grainID types.GrainID, marker uint64) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.SaveSturdyRef(
		database.SturdyRefKey{
			Token:     []byte(fmt.Sprintf("view-token-%d", marker)),
			OwnerType: "grain",
			Owner:     types.AccountID(grainID),
		},
		database.SturdyRefValue{
			Expires:  time.Now().Add(time.Hour),
			GrainID:  grainID,
			ObjectID: viewTestObjectID(t, marker),
			Label:    "doc",
		},
	)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
}

// viewTestView is the capability a test passes to openView. Only save() is
// ever called on it, so it is an AppPersistent handed in as a UiView.
func viewTestView(t *testing.T, marker uint64) grain.UiView {
	t.Helper()
	persist := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: marker, label: "doc"})
	t.Cleanup(func() { persist.Release() })
	return grain.UiView(capnp.Client(persist.AddRef()))
}

// newViewSession builds the session context a shell session would get for
// id_bob on grain123, with the view bookkeeping production code installs.
func newViewSession(t *testing.T, db database.DB, perms []bool) (grain.SessionContext, *server) {
	t.Helper()
	srv, _ := newTestServer(t, db)
	impl := sessionCtxImpl{
		perms:     perms,
		accountID: "id_bob",
		grainID:   "grain123",
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, "id_bob", "grain123", len(perms)),
	}
	client := grain.SessionContext_ServerToClient(impl)
	t.Cleanup(client.Release)
	return client, srv
}

func callOpenView(t *testing.T, client grain.SessionContext, view grain.UiView) error {
	t.Helper()
	fut, rel := client.OpenView(context.Background(), func(p grain.SessionContext_openView_Params) error {
		return p.SetView(view)
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

func callClose(t *testing.T, client grain.SessionContext) error {
	t.Helper()
	fut, rel := client.Close(context.Background(), nil)
	defer rel()
	_, err := fut.Struct()
	return err
}

func keyringViews(t *testing.T, db database.DB, account types.AccountID) []database.KeyringView {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	views, err := tx.AccountKeyring(account).Views()
	require.NoError(t, err)
	return views
}

func TestOpenViewAddsKeyringEntry(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true, false})
	saveViewForGrain(t, db, "grain123", 7)
	client, _ := newViewSession(t, db, []bool{true, false})

	require.NoError(t, callOpenView(t, client, viewTestView(t, 7)))

	views := keyringViews(t, db, "id_bob")
	require.Len(t, views, 1)
	assert.Equal(t, "grain123", string(views[0].GrainID))
	assert.Equal(t, []bool{true, false}, views[0].Permissions)
	assert.True(t, views[0].ObjectID.IsValid())
	assert.Equal(t, uint64(7), views[0].ObjectID.Uint64(0))
}

func TestOpenViewIsIdempotent(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true, false})
	saveViewForGrain(t, db, "grain123", 7)
	client, _ := newViewSession(t, db, []bool{true, false})

	// A grain may call openView on every render; the keyring must not grow.
	require.NoError(t, callOpenView(t, client, viewTestView(t, 7)))
	first := keyringViews(t, db, "id_bob")
	require.NoError(t, callOpenView(t, client, viewTestView(t, 7)))
	second := keyringViews(t, db, "id_bob")
	require.Len(t, second, 1)
	assert.Equal(t, first[0].ID, second[0].ID)
}

func TestOpenViewRequiresPersistableView(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true, false})
	client, _ := newViewSession(t, db, []bool{true, false})

	err := callOpenView(t, client, viewTestView(t, 99))
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "save",
		"the error must name the call the app forgot")
	assert.Empty(t, keyringViews(t, db, "id_bob"))
}

func TestOpenViewRefusedWithoutGrant(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	saveViewForGrain(t, db, "grain123", 7)
	// No grant for id_bob: a session that outlived its share must not be able
	// to add the view to a keyring it can no longer see.
	client, _ := newViewSession(t, db, []bool{true, false})

	err := callOpenView(t, client, viewTestView(t, 7))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer have access")
	assert.Empty(t, keyringViews(t, db, "id_bob"))
}

func TestOpenViewUsesCallerPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	// The link grants only the first permission; the app defines three.
	grantGrain(t, db, "id_bob", []bool{true, false, false})
	saveViewForGrain(t, db, "grain123", 7)
	client, _ := newViewSession(t, db, []bool{true, false, false})

	require.NoError(t, callOpenView(t, client, viewTestView(t, 7)))

	views := keyringViews(t, db, "id_bob")
	require.Len(t, views, 1)
	assert.Equal(t, []bool{true, false, false}, views[0].Permissions,
		"the entry carries the caller's grant, not the app's list of all-true")
}

func TestOpenViewNullViewIsNoop(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	client, _ := newViewSession(t, db, []bool{true})

	// "view is null" means "the current view", which is the grain's root and
	// already in the keyring.
	require.NoError(t, callOpenView(t, client, grain.UiView{}))
	assert.Empty(t, keyringViews(t, db, "id_bob"))
}

func TestCloseRefusesRootView(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	client, _ := newViewSession(t, db, []bool{true})

	err := callClose(t, client)
	require.Error(t, err, "close on a root-view session must be refused")
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "trash")

	// The grain is still in the keyring: close never detaches or deletes it.
	tx, txErr := db.Begin()
	require.NoError(t, txErr)
	defer tx.Rollback()
	views, err := tx.AccountKeyring("id_bob").AllUiViews()
	require.NoError(t, err)
	assert.Len(t, views, 1)
}

func TestCloseRemovesOpenedView(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	saveViewForGrain(t, db, "grain123", 7)
	client, _ := newViewSession(t, db, []bool{true})

	require.NoError(t, callOpenView(t, client, viewTestView(t, 7)))
	require.Len(t, keyringViews(t, db, "id_bob"), 1)

	require.NoError(t, callClose(t, client))
	assert.Empty(t, keyringViews(t, db, "id_bob"))

	// Idempotent: the second close has nothing left to remove.
	require.NoError(t, callClose(t, client))

	// The grain itself is untouched: only the opened view's entry went away.
	tx, txErr := db.Begin()
	require.NoError(t, txErr)
	defer tx.Rollback()
	views, err := tx.AccountKeyring("id_bob").AllUiViews()
	require.NoError(t, err)
	assert.Len(t, views, 1)
}

// fakePermSetter records every value an app is handed by subscribe().
type fakePermSetter struct {
	mu     sync.Mutex
	values [][]bool
	notify chan struct{}
}

func newFakePermSetter() *fakePermSetter {
	return &fakePermSetter{notify: make(chan struct{}, 8)}
}

func (f *fakePermSetter) Set(_ context.Context, p utilcp.Setter_set) error {
	ptr, err := p.Args().Value()
	if err != nil {
		return err
	}
	lst := capnp.BitList(ptr.List())
	v := make([]bool, lst.Len())
	for i := range v {
		v[i] = lst.At(i)
	}
	f.mu.Lock()
	f.values = append(f.values, v)
	f.mu.Unlock()
	select {
	case f.notify <- struct{}{}:
	default:
	}
	return nil
}

func (f *fakePermSetter) all() [][]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]bool(nil), f.values...)
}

func (f *fakePermSetter) last() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.values) == 0 {
		return nil
	}
	return f.values[len(f.values)-1]
}

// subscribePerms performs getSharedPermissions().subscribe(setter) and returns
// a handle the caller owns. The params/results messages are released before
// returning, so the caller's is the only reference to the handle.
func subscribePerms(t *testing.T, client grain.SessionContext, setter utilcp.Setter) utilcp.Handle {
	t.Helper()
	ctx := context.Background()

	permsFut, permsRel := client.GetSharedPermissions(ctx, nil)
	permsRes, err := permsFut.Struct()
	require.NoError(t, err)
	getter := permsRes.Var().AddRef()
	permsRel()
	defer getter.Release()

	handleFut, handleRel := getter.Subscribe(ctx, func(p utilcp.Getter_subscribe_Params) error {
		return p.SetSetter(setter)
	})
	handleRes, err := handleFut.Struct()
	require.NoError(t, err)
	handle := handleRes.Handle().AddRef()
	handleRel()
	return handle
}

func TestSubscribeSendsCurrentValue(t *testing.T) {
	// The poller queries the database from its own goroutine, so these tests
	// use an on-disk database: a ":memory:" database gives every pooled
	// connection its own empty schema.
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})
	client, _ := newViewSession(t, db, []bool{true, false})

	recorder := newFakePermSetter()
	handle := subscribePerms(t, client, utilcp.Setter_ServerToClient(recorder))
	defer handle.Release()

	require.Eventually(t, func() bool {
		return len(recorder.all()) > 0
	}, 5*time.Second, 20*time.Millisecond, "subscribe must deliver the current value")
	assert.Equal(t, []bool{true, false}, recorder.last())
}

// TestSubscribeSendsEmptySet covers the app that declares no permissions: the
// first value is the empty list, and it must still be delivered (a subscriber
// waiting for its first callback would otherwise hang).
func TestSubscribeSendsEmptySet(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	client, _ := newViewSession(t, db, []bool{})

	recorder := newFakePermSetter()
	handle := subscribePerms(t, client, utilcp.Setter_ServerToClient(recorder))
	defer handle.Release()

	require.Eventually(t, func() bool { return len(recorder.all()) > 0 },
		5*time.Second, 20*time.Millisecond)
	assert.Equal(t, []bool{}, recorder.last())
}

func TestSubscribeFiresOnPermissionChange(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})
	client, _ := newViewSession(t, db, []bool{true, false})

	recorder := newFakePermSetter()
	handle := subscribePerms(t, client, utilcp.Setter_ServerToClient(recorder))
	defer handle.Release()
	require.Eventually(t, func() bool { return len(recorder.all()) > 0 },
		5*time.Second, 20*time.Millisecond)

	// Revoking the grant must reach the app as the empty set, not as an
	// error: an observer that cannot fire is useless for auto-revocation.
	tieTestRevoke(t, db)
	require.Eventually(t, func() bool {
		last := recorder.last()
		return len(last) == 2 && !last[0] && !last[1]
	}, 5*time.Second, 20*time.Millisecond, "revocation must publish the empty set")

	// Regaining access publishes the new set.
	grantGrain(t, db, "id_bob", []bool{false, true})
	require.Eventually(t, func() bool {
		last := recorder.last()
		return len(last) == 2 && !last[0] && last[1]
	}, 5*time.Second, 20*time.Millisecond, "a new grant must be published")
}

// watchCount reports how many pollers the server is running.
func watchCount(srv *server) int {
	srv.watchMu.Lock()
	defer srv.watchMu.Unlock()
	if srv.watches == nil {
		return 0
	}
	srv.watches.mu.Lock()
	defer srv.watches.mu.Unlock()
	return len(srv.watches.m)
}

func TestSubscribeStopsAfterHandleRelease(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})
	client, srv := newViewSession(t, db, []bool{true, false})

	recorder := newFakePermSetter()
	handle := subscribePerms(t, client, utilcp.Setter_ServerToClient(recorder))
	require.Eventually(t, func() bool { return len(recorder.all()) > 0 },
		5*time.Second, 20*time.Millisecond)
	require.Equal(t, 1, watchCount(srv))

	handle.Release()
	require.Eventually(t, func() bool { return watchCount(srv) == 0 },
		5*time.Second, 20*time.Millisecond, "dropping the handle must stop the poller")

	before := len(recorder.all())
	tieTestGrant(t, db, []bool{true, true})
	tieTestRevoke(t, db)
	time.Sleep(1500 * time.Millisecond)
	assert.Equal(t, before, len(recorder.all()),
		"a released subscription must never be called again")
}

func TestSubscribeStopsOnSessionShutdown(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true})
	srv, _ := newTestServer(t, db)
	// Released explicitly below, so no cleanup registration: releasing twice
	// is not allowed.
	client := grain.SessionContext_ServerToClient(sessionCtxImpl{
		perms:     []bool{true},
		accountID: "id_bob",
		grainID:   "grain123",
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, "id_bob", "grain123", 1),
	})

	recorder := newFakePermSetter()
	// Leak the handle on purpose: the session must clean up after an app that
	// never drops it (M4-02b pitfall).
	handle := subscribePerms(t, client, utilcp.Setter_ServerToClient(recorder))
	defer handle.Release()
	require.Eventually(t, func() bool { return watchCount(srv) == 1 },
		5*time.Second, 20*time.Millisecond)

	client.Release()
	require.Eventually(t, func() bool { return watchCount(srv) == 0 },
		5*time.Second, 20*time.Millisecond,
		"ending the session must stop its pollers")

	before := len(recorder.all())
	tieTestRevoke(t, db)
	time.Sleep(1200 * time.Millisecond)
	assert.Equal(t, before, len(recorder.all()))
}

func TestSubscribeSharesWatchPerAccountGrain(t *testing.T) {
	db, _ := openTestDBFile(t)
	defer func() { _ = db.Close() }()
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})
	first, srv := newViewSession(t, db, []bool{true, false})
	impl := sessionCtxImpl{
		perms:     []bool{true, false},
		accountID: "id_bob",
		grainID:   "grain123",
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, "id_bob", "grain123", 2),
	}
	second := grain.SessionContext_ServerToClient(impl)
	defer second.Release()

	h1 := subscribePerms(t, first, utilcp.Setter_ServerToClient(newFakePermSetter()))
	defer h1.Release()
	h2 := subscribePerms(t, second, utilcp.Setter_ServerToClient(newFakePermSetter()))
	defer h2.Release()

	require.Eventually(t, func() bool { return watchCount(srv) == 1 },
		5*time.Second, 20*time.Millisecond,
		"two sessions on one grain share a single poller")
}

func TestSubscribeWithoutSessionWatchFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// A context built without the server's watcher registry (unit tests only)
	// must say so rather than handing back a handle that never fires.
	client := grain.SessionContext_ServerToClient(sessionCtxImpl{perms: []bool{true}})
	defer client.Release()

	permsFut, permsRel := client.GetSharedPermissions(ctx, nil)
	defer permsRel()
	permsRes, err := permsFut.Struct()
	require.NoError(t, err)
	getter := permsRes.Var()
	defer getter.Release()

	handleFut, handleRel := getter.Subscribe(ctx, func(p utilcp.Getter_subscribe_Params) error {
		return p.SetSetter(utilcp.Setter_ServerToClient(newFakePermSetter()))
	})
	defer handleRel()
	_, err = handleFut.Struct()
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
}
