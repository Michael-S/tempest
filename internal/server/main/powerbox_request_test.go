package servermain

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// newClaimSession builds the grain-side session context a requesting grain's
// app calls claimRequest on.
func newClaimSession(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	grainID types.GrainID,
	sid []byte,
	perms []bool,
) grain.SessionContext {
	t.Helper()
	impl := sessionCtxImpl{
		perms:     perms,
		accountID: accountID,
		grainID:   grainID,
		sessionID: session.IDKey(sid),
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, accountID, grainID, len(perms)),
	}
	client := grain.SessionContext_ServerToClient(impl)
	t.Cleanup(client.Release)
	return client
}

// registerTestRequest puts a picks registration in the server's registry with
// the bindings a shell call for requestingGrain would use, and hands the
// registry ownership of picked.
func registerTestRequest(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	requestingGrain types.GrainID,
	sid []byte,
	picked capnp.Client,
) string {
	t.Helper()
	token, err := srv.powerbox.addRequest(
		powerboxBindings{
			accountID: accountID,
			grainID:   requestingGrain,
			sessionID: session.IDKey(sid),
		},
		nil,
		picked,
	)
	require.NoError(t, err)
	return token
}

// callClaimRequest claims token on a grain session and returns the capability
// it hands back. The capability is a tied wrapper; callers assert on what it
// forwards to.
func callClaimRequest(
	t *testing.T,
	client grain.SessionContext,
	token string,
	perms []bool,
) (capnp.Client, error) {
	t.Helper()
	fut, rel := client.ClaimRequest(context.Background(), func(p grain.SessionContext_claimRequest_Params) error {
		if err := p.SetRequestToken(token); err != nil {
			return err
		}
		required, err := p.NewRequiredPermissions(int32(len(perms)))
		if err != nil {
			return err
		}
		for i, granted := range perms {
			required.Set(i, granted)
		}
		return nil
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return capnp.Client{}, err
	}
	return res.Cap().AddRef(), nil
}

// claimedSaveMarker asks the claimed capability for its object id through
// AppPersistent.save, which is how a test proves the capability is the picked
// view and not a placeholder. The marker is the first word of the object id the
// fake persistent view returns (viewTestView).
func claimedSaveMarker(t *testing.T, capClient capnp.Client) uint64 {
	t.Helper()
	persist := grain.AppPersistent(capClient.AddRef())
	defer persist.Release()
	fut, rel := persist.Save(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	oid, err := res.ObjectId()
	require.NoError(t, err)
	st := oid.Struct()
	require.True(t, st.IsValid())
	return st.Uint64(0)
}

// seedClaimWorld creates alice's two grains, grain123 (which will be picked)
// and grain456 (which requests), plus a credential for alice and bob.
func seedClaimWorld(t *testing.T, db database.DB) (alice, bob types.Credential) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	addTestGrain(t, tx, "grain456", "id_alice")
	alice = addTestCredential(t, tx, "id_alice")
	bob = addTestAccountWithCredential(t, tx, "id_bob", types.RoleUser)
	require.NoError(t, tx.Commit())
	return alice, bob
}

// TestClaimRequestSingleUse covers R5's single-use rule: the token the shell
// posted into the app works exactly once, and a replay is refused even though
// the first claim succeeded.
func TestClaimRequestSingleUse(t *testing.T) {
	db := openTestDB(t)
	_, _ = seedClaimWorld(t, db)
	sid := []byte("sid-alice")
	srv, _ := newTestServer(t, db)
	view := viewTestView(t, 7)
	token := registerTestRequest(t, srv, "id_alice", "grain456", sid, capnp.Client(view.AddRef()))

	ctx := newClaimSession(t, srv, "id_alice", "grain456", sid, []bool{true})
	claimed, err := callClaimRequest(t, ctx, token, []bool{true})
	require.NoError(t, err)
	defer claimed.Release()
	assert.Equal(t, uint64(7), claimedSaveMarker(t, claimed))

	_, err = callClaimRequest(t, ctx, token, []bool{true})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid,
		"a request token must not be exchangeable twice")
}

// TestClaimRequestWrongGrainRejected covers R8: a token minted for one grain's
// request is not claimable from another grain's session, even for the same
// account and browser session.
func TestClaimRequestWrongGrainRejected(t *testing.T) {
	db := openTestDB(t)
	_, _ = seedClaimWorld(t, db)
	sid := []byte("sid-alice")
	srv, _ := newTestServer(t, db)
	view := viewTestView(t, 7)
	token := registerTestRequest(t, srv, "id_alice", "grain456", sid, capnp.Client(view.AddRef()))

	wrong := newClaimSession(t, srv, "id_alice", "grain123", sid, []bool{true})
	_, err := callClaimRequest(t, wrong, token, []bool{true})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	// The rightful grain can still claim it: the refusal did not consume it.
	right := newClaimSession(t, srv, "id_alice", "grain456", sid, []bool{true})
	claimed, err := callClaimRequest(t, right, token, []bool{true})
	require.NoError(t, err)
	claimed.Release()
}

// TestClaimRequestWrongUserRejected covers R8's other half: another account, or
// the same account in another browser session, cannot spend the token.
func TestClaimRequestWrongUserRejected(t *testing.T) {
	db := openTestDB(t)
	_, bob := seedClaimWorld(t, db)
	sid := []byte("sid-alice")
	srv, _ := newTestServer(t, db)
	view := viewTestView(t, 7)
	token := registerTestRequest(t, srv, "id_alice", "grain456", sid, capnp.Client(view.AddRef()))

	// bob must have access to the grain for his session to exist at all; the
	// token bindings are what refuse him, not the permission gate.
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain456", []bool{true}))
	require.NoError(t, tx.Commit())

	otherUser := newClaimSession(t, srv, "id_bob", "grain456", sid, []bool{true})
	_, err = callClaimRequest(t, otherUser, token, []bool{true})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	otherSession := newClaimSession(t, srv, "id_alice", "grain456", []byte("sid-other-tab"), []bool{true})
	_, err = callClaimRequest(t, otherSession, token, []bool{true})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	// The rightful session can still claim it.
	owner := newClaimSession(t, srv, "id_alice", "grain456", sid, []bool{true})
	claimed, err := callClaimRequest(t, owner, token, []bool{true})
	require.NoError(t, err)
	claimed.Release()
	_ = bob
}

// TestClaimClampsPermissions covers R5's clamp against the *live* grant: the
// app must hold every permission it declares, and a permission the user lacks
// refuses the claim rather than handing over an over-broad capability.
func TestClaimClampsPermissions(t *testing.T) {
	db := openTestDB(t)
	_, _ = seedClaimWorld(t, db)
	sid := []byte("sid-bob")
	srv, _ := newTestServer(t, db)

	// bob holds read (bit 0) but not write (bit 1) on grain456.
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain456", []bool{true, false}))
	require.NoError(t, tx.Commit())

	view := viewTestView(t, 7)
	overbroad := registerTestRequest(t, srv, "id_bob", "grain456", sid, capnp.Client(view.AddRef()))
	ctx := newClaimSession(t, srv, "id_bob", "grain456", sid, []bool{true, false})

	_, err = callClaimRequest(t, ctx, overbroad, []bool{true, true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer hold a permission")

	// The registry consumed the token even though the claim failed: the app
	// must make a fresh request rather than retrying a stale one.
	_, err = callClaimRequest(t, ctx, overbroad, []bool{true, false})
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	// A request matching what bob holds is granted.
	allowed := registerTestRequest(t, srv, "id_bob", "grain456", sid, capnp.Client(view.AddRef()))
	claimed, err := callClaimRequest(t, ctx, allowed, []bool{true, false})
	require.NoError(t, err)
	defer claimed.Release()
	assert.Equal(t, uint64(7), claimedSaveMarker(t, claimed))
}

// TestClaimRequiresLiveAccess covers the gate behind R5's clamp: a claim from
// an account that holds no grant at all on the requesting grain is refused,
// whatever the token says. The returned capability's tie membrane is asserted
// separately, in TestClaimClampsPermissions.
func TestClaimRequiresLiveAccess(t *testing.T) {
	db := openTestDB(t)
	_, _ = seedClaimWorld(t, db)
	sid := []byte("sid-bob")
	srv, _ := newTestServer(t, db)

	// bob has no keyring entry on grain456.
	view := viewTestView(t, 7)
	token := registerTestRequest(t, srv, "id_bob", "grain456", sid, capnp.Client(view.AddRef()))
	ctx := newClaimSession(t, srv, "id_bob", "grain456", sid, nil)
	_, err := callClaimRequest(t, ctx, token, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer have access")
}

// TestClaimPersistsAndAttachesUiView covers R6's intent: the claimed
// capability is the picked grain's persistent root view, and the user still
// sees that grain in the keyring afterwards.
//
// Deviation (see M4-04c's Implementation notes): claimRequest does not mint a
// SturdyRef. App-side persistence is SandstormApi.save, which the app calls on
// the capability itself; restore is delegated to the *owning* grain's app
// (M4-03a), so a token minted here for another grain's object could never be
// restored. Attaching is an idempotent union because candidates come from the
// keyring in the first place.
func TestClaimPersistsAndAttachesUiView(t *testing.T) {
	db := openTestDB(t)
	_, _ = seedClaimWorld(t, db)
	sid := []byte("sid-bob")
	srv, _ := newTestServer(t, db)

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain456", []bool{true}))
	require.NoError(t, tx.Commit())

	view := viewTestView(t, 7)
	token := registerTestRequest(t, srv, "id_bob", "grain456", sid, capnp.Client(view.AddRef()))
	ctx := newClaimSession(t, srv, "id_bob", "grain456", sid, []bool{true})
	claimed, err := callClaimRequest(t, ctx, token, []bool{true})
	require.NoError(t, err)
	defer claimed.Release()

	// The capability is the picked grain's persistent view: it answers
	// AppPersistent.save, which is what makes SandstormApi.save work on it.
	assert.Equal(t, uint64(7), claimedSaveMarker(t, claimed))

	// The user still sees the requesting grain in the keyring; nothing was
	// detached by the claim. AllUiViews is the root-view listing (Views only
	// returns non-root entries).
	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	views, err := tx.AccountKeyring("id_bob").AllUiViews()
	require.NoError(t, err)
	require.Len(t, views, 1)
	assert.Equal(t, "grain456", string(views[0].Grain.ID))
}

// TestBeginPowerboxRequestMintsToken covers R4: the shell names the picked
// keyring entry by its controller, the server resolves the grain, and the
// token it mints binds the request to the requesting grain's session so that
// grain's claimRequest can spend it.
func TestBeginPowerboxRequestMintsToken(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedClaimWorld(t, db)
	sid := []byte("sid-alice")
	srv, store := newTestServer(t, db)
	installFakeContainer(srv, &fakeMainView{permissionCount: 1})

	shell := newOfferShellOn(t, srv, store, alice, sid)
	controller := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{SessionID: sid, Credential: alice},
		DB:      db,
		Server:  srv,
	})
	defer controller.Release()

	token := callBeginPowerboxRequest(t, shell.api, controller, "grain456")
	require.NotEmpty(t, token)

	ctx := newClaimSession(t, srv, "id_alice", "grain456", sid, []bool{true})
	claimed, err := callClaimRequest(t, ctx, token, []bool{true})
	require.NoError(t, err)
	defer claimed.Release()

	// The claimed capability is the picked grain's MainView (the fake
	// container installed above).
	viewInfoFut, rel := grain.UiView(claimed.AddRef()).GetViewInfo(context.Background(), nil)
	defer rel()
	viewInfo, err := viewInfoFut.Struct()
	require.NoError(t, err)
	perms, err := viewInfo.Permissions()
	require.NoError(t, err)
	assert.Equal(t, 1, perms.Len())
}

// TestBeginPowerboxRequestRejectsForeignCap covers the provenance check: the
// shell cannot name a capability this server does not recognize, and a grain
// the caller cannot see is refused.
func TestBeginPowerboxRequestRejectsForeignCap(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedClaimWorld(t, db)
	sid := []byte("sid-alice")
	srv, store := newTestServer(t, db)

	shell := newOfferShellOn(t, srv, store, alice, sid)
	foreign := capnp.ErrorClient(errors.New("someone else's capability"))
	_, err := beginPowerboxRequestErr(t, shell.api, foreign, "grain456")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not one of this server's grains")
}

func callBeginPowerboxRequest(
	t *testing.T,
	api external.ExternalApi,
	picked external.UiView_Controller,
	requestingGrain types.GrainID,
) string {
	t.Helper()
	token, err := beginPowerboxRequestErr(t, api, capnp.Client(picked), requestingGrain)
	require.NoError(t, err)
	return token
}

func beginPowerboxRequestErr(
	t *testing.T,
	api external.ExternalApi,
	picked capnp.Client,
	requestingGrain types.GrainID,
) (string, error) {
	t.Helper()
	descriptor := testRequestDescriptor(t)
	fut, rel := api.BeginPowerboxRequest(context.Background(), func(p external.ExternalApi_beginPowerboxRequest_Params) error {
		if err := p.SetCap(picked.AddRef()); err != nil {
			return err
		}
		if err := p.SetDescriptor(descriptor); err != nil {
			return err
		}
		return p.SetGrainId(string(requestingGrain))
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return "", err
	}
	return res.Token()
}

// testRequestDescriptor builds a query descriptor for the tests: one tag with
// no value.
func testRequestDescriptor(t *testing.T) pb.PowerboxDescriptor {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	d, err := pb.NewRootPowerboxDescriptor(seg)
	require.NoError(t, err)
	tags, err := pb.NewPowerboxDescriptor_Tag_List(seg, 1)
	require.NoError(t, err)
	tags.At(0).SetId(0x1234)
	require.NoError(t, d.SetTags(tags))
	return d
}

// TestRequestTokenNotLogged drives begin and claim through a server whose
// logger writes to a buffer, and asserts the token never appears. The token is
// a bearer secret (R8).
func TestRequestTokenNotLogged(t *testing.T) {
	var buf bytes.Buffer
	db := openTestDB(t)
	alice, _ := seedClaimWorld(t, db)
	sid := []byte("sid-alice")

	srv, store := newTestServerWithHTTP(t, db, HTTPConfig{RootDomain: "example.com"})
	srv.log = slog.New(slog.NewTextHandler(&buf, nil))
	shell := newOfferShellOn(t, srv, store, alice, sid)
	installFakeContainer(srv, &fakeMainView{permissionCount: 1})

	controller := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{SessionID: sid, Credential: alice},
		DB:      db,
		Server:  srv,
	})
	defer controller.Release()

	token := callBeginPowerboxRequest(t, shell.api, controller, "grain456")
	require.NotEmpty(t, token)
	ctx := newClaimSession(t, srv, "id_alice", "grain456", sid, []bool{true})
	claimed, err := callClaimRequest(t, ctx, token, []bool{true})
	require.NoError(t, err)
	claimed.Release()
	// A replay logs nothing either.
	_, _ = callClaimRequest(t, ctx, token, []bool{true})

	assert.NotContains(t, buf.String(), token)
	assert.Empty(t, buf.String(), "the request path must not log at all")
}
