package servermain

import (
	"context"
	"errors"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

func claimSessionWithCaps(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	grainID types.GrainID,
	perms []bool,
	capPerms []bool,
	clock *time.Time,
) (grain.SessionContext, *sessionCtxImpl) {
	t.Helper()
	impl := sessionCtxImpl{
		perms:         perms,
		permissionCap: capPerms,
		accountID:     accountID,
		grainID:       grainID,
		sessionID:     "sid-bob",
		server:        srv,
		opened:        &openedViews{},
		subs:          newSessionWatch(srv, accountID, grainID, len(perms)),
		caps:          newAttenuatedCapRegistry(),
	}
	if clock != nil {
		impl.now = func() time.Time { return *clock }
	}
	client := grain.SessionContext_ServerToClient(impl)
	t.Cleanup(client.Release)
	return client, &impl
}

func registerClaimRequest(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	grainID types.GrainID,
	capClient capnp.Client,
	isUiView bool,
) string {
	t.Helper()
	token, err := srv.powerbox.addRequestKind(
		powerboxBindings{accountID: accountID, grainID: grainID, sessionID: "sid-bob"},
		nil,
		capClient,
		isUiView,
	)
	require.NoError(t, err)
	return token
}

func setBobGrant(t *testing.T, db database.DB, perms []bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID:     "grain123",
		GranteeID:   "id_bob",
		GrantorID:   "id_alice",
		Permissions: perms,
		CreatedAt:   time.Unix(1_700_000_000, 0),
	}))
	require.NoError(t, tx.Commit())
}

func viewInfoWithPermissions(t *testing.T, n int) grain.UiView_ViewInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	vi, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	_, err = vi.NewPermissions(int32(n))
	require.NoError(t, err)
	return vi
}

// TestClaimAttenuationCapsPermissionsAndRechecks covers R3/R4: a non-zero
// mask returns a UiView membrane whose newSession UserInfo.permissions is
// live ∩ mask ∩ sessionCap and is re-checked against the live grant on every
// call (narrowing and widening up to the mask), while empty/all-false masks
// keep the ordinary tied behavior and register no attenuated cap. Non-UiView
// request capabilities are gated by the tied hook instead.
func TestClaimAttenuationCapsPermissionsAndRechecks(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})
	srv, _ := newTestServer(t, db)
	clock := time.Unix(1_700_000_000, 0)
	client, impl := claimSessionWithCaps(t, srv, "id_bob", "grain123", []bool{true, false}, nil, &clock)

	view := &fakeMainView{permissionCount: 2}
	viewClient := grain.UiView_ServerToClient(view)
	defer viewClient.Release()
	token := registerClaimRequest(t, srv, "id_bob", "grain123", capnp.Client(viewClient.AddRef()), true)
	claimed, err := callClaimRequest(t, client, token, []bool{true, false})
	require.NoError(t, err)
	defer claimed.Release()

	require.NoError(t, callViewNewSession(t, grain.UiView(claimed), []bool{true, true}))
	assert.Equal(t, []bool{true, false}, view.gotPermissions, "live ∩ mask ∩ sessionCap")

	// Narrowing the live grant takes effect on the next call.
	setBobGrant(t, db, []bool{false, true})
	require.NoError(t, callViewNewSession(t, grain.UiView(claimed), []bool{true, true}))
	assert.Equal(t, []bool{false, false}, view.gotPermissions)

	// Widening the live grant later only reaches the mask, never past it.
	setBobGrant(t, db, []bool{true, true})
	require.NoError(t, callViewNewSession(t, grain.UiView(claimed), []bool{true, true}))
	assert.Equal(t, []bool{true, false}, view.gotPermissions)

	// Empty and all-false masks preserve current behavior and register no
	// attenuated capability.
	setBobGrant(t, db, []bool{true, true})
	before := len(impl.caps.entries)
	for _, mask := range [][]bool{{}, {false, false}} {
		passView := &fakeMainView{permissionCount: 2}
		passClient := grain.UiView_ServerToClient(passView)
		tok := registerClaimRequest(t, srv, "id_bob", "grain123", capnp.Client(passClient.AddRef()), true)
		passClaimed, err := callClaimRequest(t, client, tok, mask)
		require.NoError(t, err)
		require.NoError(t, callViewNewSession(t, grain.UiView(passClaimed), []bool{true, true}))
		assert.Equal(t, []bool{true, true}, passView.gotPermissions,
			"mask %v must not rewrite the session permissions", mask)
		passClaimed.Release()
		passClient.Release()
	}
	assert.Equal(t, before, len(impl.caps.entries), "empty/all-false masks must not register a membrane")

	// Non-UiView request capabilities get the tied gate with the mask
	// intersected into its cap.
	nonUIView := &fakeMainView{permissionCount: 2}
	nonUIClient := grain.UiView_ServerToClient(nonUIView)
	defer nonUIClient.Release()
	nonUIToken := registerClaimRequest(t, srv, "id_bob", "grain123", capnp.Client(nonUIClient.AddRef()), false)
	nonUIClaimed, err := callClaimRequest(t, client, nonUIToken, []bool{true, false})
	require.NoError(t, err)
	defer nonUIClaimed.Release()
	fut, rel := grain.UiView(nonUIClaimed).GetViewInfo(context.Background(), nil)
	_, err = fut.Struct()
	rel()
	require.NoError(t, err, "the non-UiView tie gate should allow the requested bits")

	// Losing the required bit refuses the next call (after the tied cache TTL).
	setBobGrant(t, db, []bool{false, true})
	clock = clock.Add(2 * tiedPermissionTTL)
	fut, rel = grain.UiView(nonUIClaimed).GetViewInfo(context.Background(), nil)
	_, err = fut.Struct()
	rel()
	assert.Error(t, err, "the tie gate must refuse once the live grant loses a required bit")
}

// TestClaimAttenuationRejectsOverBroadMask covers R3's claim-time refusals:
// a true bit outside the live grant or the API-token session cap, and a mask
// longer than the app's cached permission list, all refuse clearly and
// release the picked capability. An unknown cached ViewInfo does not reject a
// valid mask.
func TestClaimAttenuationRejectsOverBroadMask(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})
	srv, _ := newTestServer(t, db)
	client, _ := claimSessionWithCaps(t, srv, "id_bob", "grain123", []bool{true, false}, nil, nil)

	// A bit outside the live grant: the existing validation refuses.
	offered := capnp.ErrorClient(errors.New("offered"))
	token := registerClaimRequest(t, srv, "id_bob", "grain123", offered, true)
	_, err := callClaimRequest(t, client, token, []bool{true, true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer hold")
	assert.False(t, offered.IsValid(), "a refused claim must release the capability")
	_, err = callClaimRequest(t, client, token, []bool{false, false})
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid, "a refused claim still consumes the single-use token")

	// A bit outside the API token's fixed permission cap.
	capClient, _ := claimSessionWithCaps(t, srv, "id_bob", "grain123", []bool{true, true}, []bool{true, false}, nil)
	setBobGrant(t, db, []bool{true, true})
	offered2 := capnp.ErrorClient(errors.New("offered2"))
	token2 := registerClaimRequest(t, srv, "id_bob", "grain123", offered2, true)
	_, err = callClaimRequest(t, capClient, token2, []bool{true, true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "API token does not grant")
	assert.False(t, offered2.IsValid())

	// A mask longer than the app's cached ViewInfo.permissions list.
	db2 := openTestDB(t)
	seedGrain(t, db2, "id_alice", "id_bob")
	tieTestGrant(t, db2, []bool{true, true})
	tx, err := db2.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainViewInfo("grain123", viewInfoWithPermissions(t, 1)))
	require.NoError(t, tx.Commit())
	srv2, _ := newTestServer(t, db2)
	client2, _ := claimSessionWithCaps(t, srv2, "id_bob", "grain123", []bool{true, true}, nil, nil)
	offered3 := capnp.ErrorClient(errors.New("offered3"))
	token3 := registerClaimRequest(t, srv2, "id_bob", "grain123", offered3, true)
	_, err = callClaimRequest(t, client2, token3, []bool{true, true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broader than the app's permission list")
	assert.False(t, offered3.IsValid())

	// Unknown cached ViewInfo does not falsely reject a valid mask.
	db3 := openTestDB(t)
	seedGrain(t, db3, "id_alice", "id_bob")
	tieTestGrant(t, db3, []bool{true, false})
	srv3, _ := newTestServer(t, db3)
	client3, _ := claimSessionWithCaps(t, srv3, "id_bob", "grain123", []bool{true, false}, nil, nil)
	view := &fakeMainView{permissionCount: 2}
	viewClient := grain.UiView_ServerToClient(view)
	defer viewClient.Release()
	token4 := registerClaimRequest(t, srv3, "id_bob", "grain123", capnp.Client(viewClient.AddRef()), true)
	claimed, err := callClaimRequest(t, client3, token4, []bool{true, false})
	require.NoError(t, err)
	claimed.Release()
}
