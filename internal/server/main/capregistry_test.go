package servermain

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"capnproto.org/go/capnp/v3/rpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// openCapabilityConnection serves bootstrap on an in-process Cap'n Proto RPC
// connection and returns the client's bootstrap capability. It models an app
// that already holds a connection: the server side keeps its hook until the
// client releases the capability (or the connection closes). NewConn steals
// the bootstrap reference.
func openCapabilityConnection(t *testing.T, bootstrap capnp.Client) capnp.Client {
	t.Helper()
	serverSide, clientSide := net.Pipe()
	serverConn := rpc.NewConn(rpc.NewStreamTransport(serverSide), &rpc.Options{
		BootstrapClient: bootstrap,
	})
	clientConn := rpc.NewConn(rpc.NewStreamTransport(clientSide), nil)
	boot := clientConn.Bootstrap(context.Background())
	t.Cleanup(func() {
		boot.Release()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	return boot
}

// newTrackedTestSession builds a session context wired to srv the way
// getWebSession does, including its M17-16 lifecycle registration.
func newTrackedTestSession(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	grainID types.GrainID,
	sid string,
	perms []bool,
) (grain.SessionContext, *sessionCtxImpl) {
	t.Helper()
	impl := sessionCtxImpl{
		perms:     perms,
		accountID: accountID,
		grainID:   grainID,
		sessionID: sid,
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, accountID, grainID, len(perms)),
		caps:      newAttenuatedCapRegistry(),
		identity:  &identitySession{},
	}
	impl.lifecycle = srv.trackCapability(capKeys{
		grainID:   grainID,
		accountID: accountID,
		sessionID: sid,
	}, "session-context", impl.teardown)
	client := grain.SessionContext_ServerToClient(impl)
	t.Cleanup(client.Release)
	return client, &impl
}

// TestRevokeGrantInvalidatesOpenCapabilityNextCall exercises the full path on
// one already-open RPC connection: an app ties a capability, calls it, the
// owner removes the named grant, and the app's next call on the same
// connection fails immediately (no permission-cache TTL wait).
func TestRevokeGrantInvalidatesOpenCapabilityNextCall(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})

	tx, err := db.Begin()
	require.NoError(t, err)
	aliceCred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	ctxClient, _ := newTrackedTestSession(t, srv, "id_bob", "grain123", "sid-bob", []bool{true, false})

	// Hand the session context to the "app" over an open connection.
	appCtx := grain.SessionContext(openCapabilityConnection(t, capnp.Client(ctxClient)))
	inner := utilcpGetterClient([]bool{true, false})
	res, rel := tieCap(t, appCtx, inner, []bool{true})
	tied := res.TiedCap().AddRef()
	rel()
	defer tied.Release()

	require.NoError(t, callTiedGetter(t, tied), "the tied capability must work before the grant is removed")

	ctrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: aliceCred},
		DB:      db,
		Server:  srv,
	})
	defer ctrl.Release()
	futGrant, relGrant := ctrl.RemoveGrant(context.Background(), func(p external.UiView_Controller_removeGrant_Params) error {
		return p.SetGrantee("id_bob")
	})
	_, err = futGrant.Struct()
	relGrant()
	require.NoError(t, err)

	// Next call on the already-open connection fails at once: the cached
	// permission answer (which is still within its 5s TTL) must not be used.
	err = callTiedGetter(t, tied)
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "revoked")

	// The session context handed over the same connection is revoked too.
	futCtx, relCtx := appCtx.GetSharedPermissions(context.Background(), nil)
	_, err = futCtx.Struct()
	relCtx()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")
}

// TestSessionRevocationInvalidatesAllCapabilitiesForSession revokes one user
// session over HTTP and asserts that every capability that session handed to
// an app (session context, tied capability, identity) fails on its next call
// while another session's capabilities keep working; the revoked tied
// capability's inner reference is released.
func TestSessionRevocationInvalidatesAllCapabilitiesForSession(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	bobCred := addTestAccountWithCredential(t, tx, "id_bob", types.RoleUser)
	addTestGrain(t, tx, "grain123", "id_bob")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	loginReq := httptest.NewRequest("POST", "http://example.com/login/dev", nil)
	firstSess, _, err := srv.startSession(loginReq, bobCred)
	require.NoError(t, err)
	secondSess, _, err := srv.startSession(loginReq, bobCred)
	require.NoError(t, err)

	view := &fakeMainView{permissionCount: 2}
	installFakeContainer(srv, view)

	open := func(sess session.UserSession) (grain.SessionContext, identity.Identity) {
		ws, err := srv.getWebSession(
			context.Background(),
			webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
			session.GrainSession{GrainID: "grain123", SessionID: sess.SessionID, AccountID: "id_bob"},
		)
		require.NoError(t, err)
		ws.Release()
		return view.gotContext.AddRef(), view.gotIdentity.AddRef()
	}

	firstCtx, firstIdentity := open(firstSess)
	secondCtx, secondIdentity := open(secondSess)
	defer firstCtx.Release()
	defer firstIdentity.Release()
	defer secondCtx.Release()
	defer secondIdentity.Release()

	var shut atomic.Bool
	inner := capnp.Client(util.Getter_ServerToClient(tiedTestGetter{
		permsGetter: permsGetter{perms: []bool{true, false}},
		shutdown:    &shut,
	}))
	res, rel := tieCap(t, firstCtx, inner, []bool{true})
	tied := res.TiedCap().AddRef()
	rel()
	defer tied.Release()

	require.Equal(t, []bool{true, true}, readSharedPermissions(context.Background(), t, firstCtx))
	require.Equal(t, []bool{true, true}, readSharedPermissions(context.Background(), t, secondCtx))
	require.NoError(t, callTiedGetter(t, tied))

	// Revoke the first session from the second session's cookie.
	rec := httptest.NewRecorder()
	require.NoError(t, session.WriteCookie(store, rec, secondSess, false))
	cookie := rec.Result().Cookies()[0]
	httpRec := withCookie(t, srv, "POST",
		"/account/sessions/"+session.IDKey(firstSess.SessionID)+"/revoke", cookie)
	require.Equal(t, http.StatusOK, httpRec.Code)

	// Every capability issued for the revoked session now refuses.
	futCtx, relCtx := firstCtx.GetSharedPermissions(context.Background(), nil)
	_, err = futCtx.Struct()
	relCtx()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")

	err = callTiedGetter(t, tied)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission revoked")

	futID, relID := firstIdentity.GetProfile(context.Background(), nil)
	_, err = futID.Struct()
	relID()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer valid")

	// The inner capability the tied wrapper owned was released.
	require.Eventually(t, shut.Load, time.Second, 10*time.Millisecond,
		"revoking the session must release the tied capability's inner reference")

	// The other session for the same account is untouched.
	assert.Equal(t, []bool{true, true}, readSharedPermissions(context.Background(), t, secondCtx))
	futSecondID, relSecondID := secondIdentity.GetProfile(context.Background(), nil)
	_, err = futSecondID.Struct()
	relSecondID()
	require.NoError(t, err, "the other session's identity capability must stay valid")
}

// TestViewDropInvalidatesOnlyThatView restores two saved objects and drops one
// of them: the already-open capability for that view refuses its next call,
// while the other view's capability keeps working.
func TestViewDropInvalidatesOnlyThatView(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)

	fake := &fakeMainView{permissionCount: 1}
	mainView := &grainMainView{}
	mainView.set(grain.MainView_ServerToClient(fake))
	defer mainView.clear()

	targetOne := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 1, label: "one"})
	defer targetOne.Release()
	targetTwo := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 2, label: "two"})
	defer targetTwo.Release()
	fake.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		switch oid.Uint64(0) {
		case 1:
			return capnp.Client(targetOne.AddRef()), nil
		case 2:
			return capnp.Client(targetTwo.AddRef()), nil
		default:
			return capnp.Client{}, nil
		}
	}

	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{
		db:       db,
		sessions: store,
		grainID:  "grain123",
		view:     mainView,
		server:   srv,
		log:      testLogger(),
		registry: newAttenuatedCapRegistry(),
	})
	defer api.Release()

	persistOne := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 1, label: "one"})
	defer persistOne.Release()
	persistTwo := grain.AppPersistent_ServerToClient(&fakeAppPersistent{marker: 2, label: "two"})
	defer persistTwo.Release()
	tokenOne := saveCap(t, api, persistOne)
	tokenTwo := saveCap(t, api, persistTwo)

	restoredOne := restoreCap(t, api, tokenOne)
	defer restoredOne.Release()
	restoredTwo := restoreCap(t, api, tokenTwo)
	defer restoredTwo.Release()

	callPersist := func(c capnp.Client) error {
		fut, rel := grain.AppPersistent(c).Save(context.Background(), nil)
		defer rel()
		_, err := fut.Struct()
		return err
	}
	require.NoError(t, callPersist(restoredOne))
	require.NoError(t, callPersist(restoredTwo))

	// Drop the first saved view's token (the only reference to its object).
	fut, rel := api.Drop(context.Background(), func(p grain.SandstormApi_drop_Params) error {
		return p.SetToken(tokenOne)
	})
	_, err := fut.Struct()
	rel()
	require.NoError(t, err)

	err = callPersist(restoredOne)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")

	require.NoError(t, callPersist(restoredTwo), "an unrelated saved view must survive")
}

// TestTrashGrainDropsOpenCapabilities trashes a grain through the controller
// and asserts the session context and tied capability already handed to the
// app refuse their next call.
func TestTrashGrainDropsOpenCapabilities(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	aliceCred := addTestAccountWithCredential(t, tx, "id_alice", types.RoleUser)
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 2}
	installFakeContainer(srv, view)

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		session.GrainSession{GrainID: "grain123", SessionID: []byte("sid-trash"), AccountID: "id_alice"},
	)
	require.NoError(t, err)
	ws.Release()
	appCtx := view.gotContext.AddRef()
	defer appCtx.Release()
	appIdentity := view.gotIdentity.AddRef()
	defer appIdentity.Release()

	res, rel := tieCap(t, appCtx, utilcpGetterClient([]bool{true, true}), []bool{true})
	tied := res.TiedCap().AddRef()
	rel()
	defer tied.Release()
	require.NoError(t, callTiedGetter(t, tied))

	ctrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: aliceCred, SessionID: []byte("sid-trash")},
		DB:      db,
		Server:  srv,
	})
	defer ctrl.Release()
	trashFut, relTrash := ctrl.Trash(context.Background(), nil)
	_, err = trashFut.Struct()
	relTrash()
	require.NoError(t, err)

	futCtx, relCtx := appCtx.GetSharedPermissions(context.Background(), nil)
	_, err = futCtx.Struct()
	relCtx()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")

	err = callTiedGetter(t, tied)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission revoked")

	futID, relID := appIdentity.GetProfile(context.Background(), nil)
	_, err = futID.Struct()
	relID()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer valid")
}

// TestUnrelatedGrainCapabilitySurvivesRevoke removes bob's grant on grain123
// and asserts his capabilities on grain456 stay callable.
func TestUnrelatedGrainCapabilitySurvivesRevoke(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	aliceCred := addTestAccountWithCredential(t, tx, "id_alice", types.RoleUser)
	addTestAccount(t, tx, "id_bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	addTestGrain(t, tx, "grain456", "id_alice")
	for _, grainID := range []types.GrainID{"grain123", "grain456"} {
		require.NoError(t, tx.AddGrant(database.Grant{
			GrainID:     grainID,
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{true, false},
			CreatedAt:   time.Unix(1_700_000_000, 0),
		}))
	}
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	grainOneCtx, _ := newTrackedTestSession(t, srv, "id_bob", "grain123", "sid-bob", []bool{true, false})
	grainTwoCtx, _ := newTrackedTestSession(t, srv, "id_bob", "grain456", "sid-bob", []bool{true, false})

	resOne, relOne := tieCap(t, grainOneCtx, utilcpGetterClient([]bool{true, false}), []bool{true})
	tiedOne := resOne.TiedCap().AddRef()
	relOne()
	defer tiedOne.Release()
	resTwo, relTwo := tieCap(t, grainTwoCtx, utilcpGetterClient([]bool{true, false}), []bool{true})
	tiedTwo := resTwo.TiedCap().AddRef()
	relTwo()
	defer tiedTwo.Release()
	require.NoError(t, callTiedGetter(t, tiedOne))
	require.NoError(t, callTiedGetter(t, tiedTwo))

	ctrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: aliceCred},
		DB:      db,
		Server:  srv,
	})
	defer ctrl.Release()
	fut, rel := ctrl.RemoveGrant(context.Background(), func(p external.UiView_Controller_removeGrant_Params) error {
		return p.SetGrantee("id_bob")
	})
	_, err = fut.Struct()
	rel()
	require.NoError(t, err)

	require.Error(t, callTiedGetter(t, tiedOne))

	require.NoError(t, callTiedGetter(t, tiedTwo), "an unrelated grain's capability must survive")
	readSharedPermissions(context.Background(), t, grainTwoCtx)
}

// TestAdminDisableInvalidatesOpenCapabilities asserts the account
// disable/delete path revokes capabilities keyed by the target account.
func TestAdminDisableInvalidatesOpenCapabilities(t *testing.T) {
	db := openTestDB(t)
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	tx := beginTestTx(t, db)
	addTestGrain(t, tx, "grain123", "id_bob")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	bobCtx, _ := newTrackedTestSession(t, srv, "id_bob", "grain123", "sid-bob", []bool{true})
	res, rel := tieCap(t, bobCtx, utilcpGetterClient([]bool{true}), []bool{true})
	tied := res.TiedCap().AddRef()
	rel()
	defer tied.Release()
	require.NoError(t, callTiedGetter(t, tied))

	admin := adminClientFor(t, srv, devCred("root"))
	fut, relDisable := admin.Disable(context.Background(), func(p external.AdminSession_disable_Params) error {
		if err := p.SetAccountId("id_bob"); err != nil {
			return err
		}
		p.SetDisabled(true)
		return nil
	})
	_, err := fut.Struct()
	relDisable()
	require.NoError(t, err)

	err = callTiedGetter(t, tied)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission revoked")

	futCtx, relCtx := bobCtx.GetSharedPermissions(context.Background(), nil)
	_, err = futCtx.Struct()
	relCtx()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")
}

// TestCapabilityRegistryReleaseIdempotent checks double revocation, a
// concurrent revoke race, and that a revoked capnp hook can be shut down and
// released twice without panicking or releasing twice.
func TestCapabilityRegistryReleaseIdempotent(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	var releases atomic.Int32
	entry := srv.trackCapability(capKeys{grainID: "grain123", accountID: "id_bob"}, "test", func() {
		releases.Add(1)
	})
	assert.Equal(t, 1, srv.capabilityRegistry().len())
	assert.Equal(t, 1, srv.revokeCapabilities(capFilter{grainID: "grain123", accountID: "id_bob"}))
	entry.revoke()
	entry.revoke()
	assert.Equal(t, int32(1), releases.Load(), "release must run once")
	assert.Equal(t, 0, srv.capabilityRegistry().len())
	assert.Equal(t, 0, srv.revokeCapabilities(capFilter{grainID: "grain123"}), "a second revoke matches nothing")

	const n = 8
	var concurrentReleases atomic.Int32
	entries := make([]*capLifecycle, n)
	for i := range entries {
		entries[i] = srv.trackCapability(capKeys{grainID: "grain456"}, "test", func() {
			concurrentReleases.Add(1)
		})
	}
	var wg sync.WaitGroup
	for i := range entries {
		wg.Add(2)
		go func(l *capLifecycle) {
			defer wg.Done()
			l.revoke()
			l.revoke()
		}(entries[i])
		go func() {
			defer wg.Done()
			srv.revokeCapabilities(capFilter{grainID: "grain456"})
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(n), concurrentReleases.Load(), "each entry releases exactly once")
	assert.Equal(t, 0, srv.capabilityRegistry().len())

	// A revoked hook refuses calls and Shutdown/Release twice is safe.
	inner := grain.UiView_ServerToClient(&fakeMainView{permissionCount: 1})
	defer inner.Release()
	snap := capnp.Client(inner).Snapshot()
	hook := &revocableHook{inner: &snap}
	hook.lifecycle = srv.trackCapability(capKeys{grainID: "grain789"}, "saved-view", hook.teardown)
	wrapped := capnp.NewClient(hook)

	fut, rel := grain.UiView(wrapped).GetViewInfo(context.Background(), nil)
	_, err := fut.Struct()
	rel()
	require.NoError(t, err)

	srv.revokeCapabilities(capFilter{grainID: "grain789"})
	fut, rel = grain.UiView(wrapped).GetViewInfo(context.Background(), nil)
	_, err = fut.Struct()
	rel()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")

	wrapped.Release()
	wrapped.Release()
}

// utilcpGetterClient builds a local Util.Getter capability for tie tests.
func utilcpGetterClient(perms []bool) capnp.Client {
	return capnp.Client(util.Getter_ServerToClient(permsGetter{perms: perms}))
}
