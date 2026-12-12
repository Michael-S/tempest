package servermain

import (
	"context"
	"sync"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// messageSet keeps the messages backing test capnp structs alive for the
// duration of a test. A struct returned by NewRoot* points into its message;
// the arena must not be collected while the test still reads it.
type messageSet struct {
	msgs []*capnp.Message
}

func (s *messageSet) newViewInfo(t *testing.T) grain.UiView_ViewInfo {
	t.Helper()
	msg, seg := capnp.NewSingleSegmentMessage(nil)
	s.msgs = append(s.msgs, msg)
	viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	return viewInfo
}

// recordedViewInfo is what one keyring sync said about one grain's ViewInfo.
type recordedViewInfo struct {
	Known       bool
	Names       []string
	RolePhrases []string
}

// viewInfoRecorder is a collection.Pusher that records each UiView's ViewInfo.
type viewInfoRecorder struct {
	mu    sync.Mutex
	views []recordedViewInfo
}

func (r *viewInfoRecorder) Upsert(_ context.Context, p collection.Pusher_upsert) error {
	kv := p.Args()
	viewPtr, err := kv.Value()
	if err != nil {
		return err
	}
	view := external.UiView{}.DecodeFromPtr(viewPtr)
	viewInfo, err := view.ViewInfo()
	if err != nil {
		return err
	}
	perms, err := viewInfo.Permissions()
	if err != nil {
		return err
	}
	roles, err := viewInfo.Roles()
	if err != nil {
		return err
	}
	record := recordedViewInfo{
		Known:       view.ViewInfoKnown(),
		Names:       make([]string, perms.Len()),
		RolePhrases: make([]string, roles.Len()),
	}
	for i := 0; i < perms.Len(); i++ {
		record.Names[i], err = perms.At(i).Name()
		if err != nil {
			return err
		}
	}
	for i := 0; i < roles.Len(); i++ {
		verb, err := roles.At(i).VerbPhrase()
		if err != nil {
			return err
		}
		record.RolePhrases[i], err = verb.DefaultText()
		if err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.views = append(r.views, record)
	r.mu.Unlock()
	return nil
}

func (r *viewInfoRecorder) Remove(context.Context, collection.Pusher_remove) error { return nil }
func (r *viewInfoRecorder) Clear(context.Context, collection.Pusher_clear) error   { return nil }
func (r *viewInfoRecorder) Ready(context.Context, collection.Pusher_ready) error   { return nil }

// syncKeyring runs one keyring Sync for cred and returns what the shell saw.
func syncKeyring(t *testing.T, db database.DB, cred types.Credential) []recordedViewInfo {
	t.Helper()
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	rec := &viewInfoRecorder{}
	puller := collection.Puller_ServerToClient(viewsPuller{externalApiImpl: externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
		sessionStore: store,
	}})
	defer puller.Release()

	fut, rel := puller.Sync(context.Background(), func(p collection.Puller_sync_Params) error {
		return p.SetInto(collection.Pusher_ServerToClient(rec))
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.views
}

// TestSyncIncludesViewInfo is M2-01 R1: the keyring sync carries the app's
// permission and role metadata, so the share dialog can render a picker
// without starting a container.
func TestSyncIncludesViewInfo(t *testing.T) {
	db := openTestDB(t)
	cred := seedUpdateFixture(t, db, 0)

	msgs := &messageSet{}
	viewInfo := msgs.newViewInfo(t)
	perms, err := viewInfo.NewPermissions(2)
	require.NoError(t, err)
	require.NoError(t, perms.At(0).SetName("read"))
	require.NoError(t, perms.At(1).SetName("write"))
	readTitle, err := perms.At(0).NewTitle()
	require.NoError(t, err)
	require.NoError(t, readTitle.SetDefaultText("Can read"))
	roles, err := viewInfo.NewRoles(1)
	require.NoError(t, err)
	verb, err := roles.At(0).NewVerbPhrase()
	require.NoError(t, err)
	require.NoError(t, verb.SetDefaultText("can view"))
	bits, err := roles.At(0).NewPermissions(2)
	require.NoError(t, err)
	bits.Set(0, true)

	tx := beginTestTx(t, db)
	require.NoError(t, tx.SetGrainViewInfo("grain123", viewInfo))
	require.NoError(t, tx.Commit())

	views := syncKeyring(t, db, cred)
	require.Len(t, views, 1)
	assert.True(t, views[0].Known, "ViewInfoKnown must be set when a cache exists")
	assert.Equal(t, []string{"read", "write"}, views[0].Names)
	assert.Equal(t, []string{"can view"}, views[0].RolePhrases)
}

// TestSyncWithoutCachedViewInfoIsEmpty is M2-01 R1's other half: a grain that
// was never opened leaves the field empty, marks it unknown, and must not
// start a container (there is none in this test, so a spawn would fail).
func TestSyncWithoutCachedViewInfoIsEmpty(t *testing.T) {
	db := openTestDB(t)
	cred := seedUpdateFixture(t, db, 0)

	views := syncKeyring(t, db, cred)
	require.Len(t, views, 1)
	assert.False(t, views[0].Known, "no cache must be reported as unknown, not as \"no permissions\"")
	assert.Empty(t, views[0].Names)
	assert.Empty(t, views[0].RolePhrases)
}

// TestCreatePopulatesViewInfo is M2-01 R2: a brand-new grain already has a
// cached ViewInfo, so its owner can share it before opening it once.
func TestCreatePopulatesViewInfo(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)

	view := &fakeMainView{permissionNames: []string{"read", "write"}}
	fakeContainerFactories(t, srv, view)

	tx := beginTestTx(t, db)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkg_alice",
		AppID:    "app1",
		Owner:    "id_alice",
		Manifest: testManifest(t, 1),
	}))
	dbPkg, _, err := tx.PackageByID("pkg_alice")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	ctrl := external.Package_Controller_ServerToClient(pkgController{
		visitorSessionImpl: testUserSession(srv, store, cred).visitor,
		pkg:                dbPkg,
	})
	defer ctrl.Release()
	fut, rel := ctrl.Create(context.Background(),
		func(p external.Package_Controller_create_Params) error {
			p.SetActionIndex(0)
			return p.SetTitle("Shared grain")
		})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	grainID, err := res.Id()
	require.NoError(t, err)

	// The returned view already carries the permissions: the shell's
	// create flow builds its model from it.
	createdView, err := res.View()
	require.NoError(t, err)
	assert.True(t, createdView.ViewInfoKnown())
	createdInfo, err := createdView.ViewInfo()
	require.NoError(t, err)
	createdPerms, err := createdInfo.Permissions()
	require.NoError(t, err)
	require.Equal(t, 2, createdPerms.Len())
	name, err := createdPerms.At(1).Name()
	require.NoError(t, err)
	assert.Equal(t, "write", name)

	// And the cache is in the database, so a later sync carries it.
	tx = beginTestTx(t, db)
	cached, ok, err := tx.GrainViewInfo(types.GrainID(grainID))
	require.NoError(t, err)
	require.True(t, ok, "Create must populate grains.cachedViewInfo")
	cachedPerms, err := cached.Permissions()
	require.NoError(t, err)
	assert.Equal(t, 2, cachedPerms.Len())
}
