package servermain

import (
	"context"
	"errors"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	cpserver "capnproto.org/go/capnp/v3/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// seedIdentityAccount creates an account whose stored profile names it, for
// the M17-15 identity handoff tests.
func seedIdentityAccount(t *testing.T, tx database.Tx, id types.AccountID, name, handle string) {
	t.Helper()
	profile, err := buildProfile(name, handle, identity.Profile_Pronouns_neutral)
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      id,
		Role:    types.RoleUser,
		Profile: profile,
	}))
}

// openIdentityTestSession opens a web session for accountID on grain123 using
// the fake container's view, returning the WebSession client.
func openIdentityTestSession(t *testing.T, srv *server, accountID types.AccountID) capnp.Client {
	t.Helper()
	ws, err := srv.getWebSession(
		t.Context(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		grainSessionForTest(accountID),
	)
	require.NoError(t, err)
	return capnp.Client(ws)
}

// identityProfileName reads the display name out of an Identity capability.
func identityProfileName(t *testing.T, id identity.Identity) (string, string) {
	t.Helper()
	fut, rel := id.GetProfile(t.Context(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	profile, err := res.Profile()
	require.NoError(t, err)
	dn, err := profile.DisplayName()
	require.NoError(t, err)
	name, err := dn.DefaultText()
	require.NoError(t, err)
	handle, err := profile.PreferredHandle()
	require.NoError(t, err)
	return name, handle
}

// TestInboundEmailSessionReceivesIdentityCapability asserts the other session
// creation path (M17-05's HackEmailSession) also hands the owner's Identity
// capability to the app.
func TestInboundEmailSessionReceivesIdentityCapability(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	seedIdentityAccount(t, tx, "id_alice", "Alice", "alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	client, err := srv.ensureHackEmailSession(t.Context(), "grain123")
	require.NoError(t, err)
	defer client.Release()
	defer srv.releaseInboundMailSession("grain123")

	require.True(t, view.gotIdentity.IsValid(),
		"the inbound email session must receive the owner's Identity capability")
	defer view.gotIdentity.Release()
	name, handle := identityProfileName(t, view.gotIdentity)
	assert.Equal(t, "Alice", name)
	assert.Equal(t, "alice", handle)
}

// TestAttenuatedSessionKeepsIdentityCapability asserts that the claim
// attenuation membrane (M17-13) forwards UserInfo.identity unchanged, so an
// attenuated session still gets the acting user's Identity capability.
func TestAttenuatedSessionKeepsIdentityCapability(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true, false})
	srv, _ := newTestServer(t, db)

	profile, err := buildProfile("Bob", "bob", identity.Profile_Pronouns_neutral)
	require.NoError(t, err)
	bobID := srv.identityForProfile("id_bob", profile, nil)
	defer bobID.Release()

	view := &fakeMainView{permissionCount: 2}
	inner := grain.UiView_ServerToClient(view)
	defer inner.Release()
	att := &attenuatedUIView{
		inner:       capnp.Client(inner.AddRef()),
		db:          db,
		accountID:   "id_bob",
		sourceGrain: "grain123",
		mask:        []bool{true, false},
		server:      srv,
		log:         srv.log,
	}
	claimed := grain.UiView_ServerToClient(att)
	defer claimed.Release()

	fut, rel := claimed.NewSession(t.Context(), func(p grain.UiView_newSession_Params) error {
		ui, err := p.NewUserInfo()
		if err != nil {
			return err
		}
		pl, err := ui.NewPermissions(2)
		if err != nil {
			return err
		}
		pl.Set(0, true)
		if err := ui.SetIdentity(bobID.AddRef()); err != nil {
			return err
		}
		p.SetSessionType(websession.WebSession_TypeID)
		return p.SetTabId([]byte("tab-1"))
	})
	defer rel()
	_, err = fut.Struct()
	require.NoError(t, err)

	require.True(t, view.gotIdentity.IsValid(),
		"an attenuated session must keep the Identity capability")
	acct, ok := accountIDForIdentity(view.gotIdentity)
	require.True(t, ok)
	assert.Equal(t, types.AccountID("id_bob"), acct)
}

// TestSessionReceivesIdentityCapabilityForActingUser asserts R1/R2: the
// UserInfo handed to a new app session carries an Identity capability for the
// acting user, it exposes that user's profile, and it agrees with
// UserInfo.identityId through SandstormApi.getIdentityId.
func TestSessionReceivesIdentityCapabilityForActingUser(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	seedIdentityAccount(t, tx, "id_alice", "Alice", "alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ws := openIdentityTestSession(t, srv, "id_alice")
	defer ws.Release()

	require.True(t, view.gotIdentity.IsValid(),
		"the session must receive the acting user's Identity capability")
	defer view.gotIdentity.Release()

	name, handle := identityProfileName(t, view.gotIdentity)
	assert.Equal(t, "Alice", name)
	assert.Equal(t, "alice", handle)

	// The capability and UserInfo.identityId must agree: apps compare the two.
	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{})
	defer api.Release()
	fut, rel := api.GetIdentityId(t.Context(), func(p grain.SandstormApi_getIdentityId_Params) error {
		return p.SetIdentity(view.gotIdentity.AddRef())
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	got, err := res.Id()
	require.NoError(t, err)
	assert.Equal(t, view.gotIdentityID, got)
	assert.Equal(t, identityIDForAccount("id_alice"), got)
}

// TestDisabledAccountGetsNoIdentityCapability asserts R4's second half: a
// disabled account gets no Identity capability on a new session.
func TestDisabledAccountGetsNoIdentityCapability(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	seedIdentityAccount(t, tx, "id_alice", "Alice", "alice")
	seedIdentityAccount(t, tx, "id_bob", "Bob", "bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.SetAccountDisabled("id_bob", true, time.Now()))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ws := openIdentityTestSession(t, srv, "id_bob")
	defer ws.Release()

	assert.False(t, view.gotIdentity.IsValid(),
		"a disabled account must not receive an Identity capability")
}

// TestIdentityCapabilityProfileCannotEnumerateOthers asserts R2: the
// capability is scoped to the acting account and exposes only that account's
// profile.
func TestIdentityCapabilityProfileCannotEnumerateOthers(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	seedIdentityAccount(t, tx, "id_alice", "Alice", "alice")
	seedIdentityAccount(t, tx, "id_bob", "Bob", "bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ws := openIdentityTestSession(t, srv, "id_alice")
	defer ws.Release()
	require.True(t, view.gotIdentity.IsValid())
	defer view.gotIdentity.Release()

	name, handle := identityProfileName(t, view.gotIdentity)
	assert.Equal(t, "Alice", name)
	assert.Equal(t, "alice", handle)
	assert.NotEqual(t, "Bob", name, "the capability must not expose another account's profile")

	// The capability is branded as this server's identityImpl for the acting
	// account only; there is no account lookup behind it.
	snapshot := capnp.Client(view.gotIdentity).Snapshot()
	defer snapshot.Release()
	brand, ok := cpserver.IsServer(snapshot.Brand())
	require.True(t, ok)
	impl, ok := brand.(identityImpl)
	require.True(t, ok)
	assert.Equal(t, types.AccountID("id_alice"), impl.accountID)

	// A separately minted identity for bob resolves to bob, not alice.
	bob := identityForTest(t, srv, "id_bob")
	defer bob.Release()
	acct, ok := accountIDForIdentity(bob)
	require.True(t, ok)
	assert.Equal(t, types.AccountID("id_bob"), acct)
}

// TestActivityMentionResolvesIdentityAndDelivers asserts R3 end to end: an
// app session mentions a user through the Identity capability this server
// minted, and the mention reaches that user's feed and email digest.
func TestActivityMentionResolvesIdentityAndDelivers(t *testing.T) {
	configureSMTP(t)
	db := openNotifyTestDB(t)
	tx := beginTestTx(t, db)
	seedIdentityAccount(t, tx, "id_alice", "Alice", "alice")
	seedIdentityAccount(t, tx, "id_bob", "Bob", "bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	addEmailCredential(t, tx, "id_bob", "bob@example.com")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	// Bob's session hands out his Identity capability. Keep his session
	// context alive: opening alice's session drops the fake view's reference,
	// which would otherwise shut bob's session down and revoke the identity.
	bobWS := openIdentityTestSession(t, srv, "id_bob")
	defer bobWS.Release()
	require.True(t, view.gotIdentity.IsValid())
	bobIdentity := view.gotIdentity.AddRef()
	defer bobIdentity.Release()
	bobCtx := view.gotContext.AddRef()
	defer bobCtx.Release()

	aliceWS := openIdentityTestSession(t, srv, "id_alice")
	defer aliceWS.Release()
	require.True(t, view.gotIdentity.IsValid())
	aliceIdentity := view.gotIdentity.AddRef()
	defer aliceIdentity.Release()
	aliceCtx := view.gotContext.AddRef()
	defer aliceCtx.Release()

	// The acting user's own identity resolves too.
	acct, ok := accountIDForIdentity(aliceIdentity)
	require.True(t, ok)
	assert.Equal(t, types.AccountID("id_alice"), acct)

	mailer := newFakeMailer()
	n := newTestNotifier(srv, mailer)

	fut, rel := aliceCtx.Activity(t.Context(), func(p grain.SessionContext_activity_Params) error {
		ev, err := p.NewEvent()
		if err != nil {
			return err
		}
		if err := ev.SetPath("notes/1"); err != nil {
			return err
		}
		mentionUser(t, ev, bobIdentity, true, false)
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)

	rows := activityRows(t, db, "id_bob")
	require.Len(t, rows, 1, "the mention must reach bob's feed")
	assert.Equal(t, "notes/1", rows[0].Path)

	n.flush(time.Now())
	sends := mailer.sends()
	require.Len(t, sends, 1, "the mention must reach bob's digest")
	assert.Equal(t, []string{"bob@example.com"}, sends[0].to)
	assert.Contains(t, sends[0].body, "Alice")
	assert.Contains(t, sends[0].body, "Test grain")
}

// TestSessionReleaseDropsIdentityCapability asserts R4: ending the session
// revokes the Identity capability the app was handed.
func TestSessionReleaseDropsIdentityCapability(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	seedIdentityAccount(t, tx, "id_alice", "Alice", "alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ws := openIdentityTestSession(t, srv, "id_alice")
	defer ws.Release()
	require.True(t, view.gotIdentity.IsValid())
	id := view.gotIdentity.AddRef()
	defer id.Release()

	name, _ := identityProfileName(t, id)
	assert.Equal(t, "Alice", name)

	// Drop the app session's reference to the SessionContext. Its Shutdown
	// revokes the identity capability.
	view.gotContext.Release()
	view.gotContext = grain.SessionContext{}

	require.Eventually(t, func() bool {
		fut, rel := id.GetProfile(t.Context(), nil)
		defer rel()
		_, err := fut.Struct()
		return err != nil
	}, 5*time.Second, 20*time.Millisecond,
		"ending the session must revoke the Identity capability")

	_, ok := accountIDForIdentity(id)
	assert.False(t, ok, "a revoked identity must not resolve to an account")

	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{})
	defer api.Release()
	fut, rel := api.GetIdentityId(t.Context(), func(p grain.SandstormApi_getIdentityId_Params) error {
		return p.SetIdentity(id.AddRef())
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err, "getIdentityId must refuse a revoked identity")
}

// foreignIdentity is an Identity implementation that was not minted by this
// server (another server, a proxy, or a hostile app-supplied capability).
type foreignIdentity struct{}

func (foreignIdentity) GetProfile(context.Context, identity.Identity_getProfile) error {
	return errors.New("foreign identity")
}

// TestForeignIdentityRejectedByActivity asserts R3's rejection half: a foreign
// or malformed Identity capability in an activity event is skipped cleanly,
// and a revoked server-minted identity no longer resolves.
func TestForeignIdentityRejectedByActivity(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	srv, _ := newTestServer(t, db)

	foreign := identity.Identity_ServerToClient(foreignIdentity{})
	defer foreign.Release()
	_, ok := accountIDForIdentity(foreign)
	assert.False(t, ok, "a foreign identity must not resolve to an account")

	profile, err := buildProfile("Bob", "bob", identity.Profile_Pronouns_neutral)
	require.NoError(t, err)
	sess := &identitySession{}
	sess.revoke()
	revoked := srv.identityForProfile("id_bob", profile, sess)
	defer revoked.Release()
	_, ok = accountIDForIdentity(revoked)
	assert.False(t, ok, "a revoked identity must not resolve to an account")

	postActivity(t, srv, "grain123", "id_alice", func(ev activity.ActivityEvent) error {
		mentionUser(t, ev, foreign, true, false)
		mentionUser(t, ev, revoked, true, false)
		// A null/malformed capability is skipped as well.
		mentionUser(t, ev, identity.Identity{}, true, false)
		return nil
	})

	assert.Empty(t, activityRows(t, db, "id_bob"),
		"foreign, revoked and malformed identities must not notify anyone")
	assert.Empty(t, activityRows(t, db, "id_alice"))
}
