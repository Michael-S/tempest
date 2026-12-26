package servermain

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// seedCrossGrainWorld creates alice (owner of grain123 and grainT) and bob
// (owner of grainB). Credentials are committed so the server's own
// transactions see them.
func seedCrossGrainWorld(t *testing.T, db database.DB) (alice, bob types.Credential) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	alice = addTestAccountWithCredential(t, tx, "id_alice", types.RoleUser)
	bob = addTestAccountWithCredential(t, tx, "id_bob", types.RoleUser)
	addTestGrain(t, tx, "grain123", "id_alice")
	addTestGrain(t, tx, "grainT", "id_alice")
	addTestGrain(t, tx, "grainB", "id_bob")
	require.NoError(t, tx.Commit())
	return alice, bob
}

// registerOfferInGrain puts an offer in the registry bound to (account,
// grainID, sid) and hands the registry ownership of offered.
func registerOfferInGrain(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	grainID types.GrainID,
	sid []byte,
	offered capnp.Client,
	perms []bool,
	title string,
	descriptor pb.PowerboxDescriptor,
) string {
	t.Helper()
	token, err := srv.powerbox.addOffer(
		powerboxBindings{accountID: accountID, grainID: grainID, sessionID: session.IDKey(sid)},
		perms,
		descriptor,
		testDisplay(t, title),
		offered,
	)
	require.NoError(t, err)
	return token
}

func callAcceptOfferInto(t *testing.T, api external.ExternalApi, token, action, targetGrainID string) ([]byte, error) {
	t.Helper()
	fut, rel := api.AcceptOfferInto(context.Background(), func(p external.ExternalApi_acceptOfferInto_Params) error {
		if err := p.SetToken(token); err != nil {
			return err
		}
		if err := p.SetAction(action); err != nil {
			return err
		}
		return p.SetTargetGrainId(targetGrainID)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return nil, err
	}
	id, err := res.ViewId()
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), id...), nil
}

func addAttachmentGrant(t *testing.T, db database.DB, perms []bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID:     "grainB",
		GranteeID:   "id_alice",
		GrantorID:   "id_bob",
		Permissions: perms,
		CreatedAt:   time.Unix(1_700_000_000, 0),
	}))
	require.NoError(t, tx.Commit())
}

func mustFindGrainRef(t *testing.T, db database.DB, owner, source types.GrainID, oid capnp.Struct) (database.SturdyRefValue, bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	ref, found, err := tx.FindGrainObjectRef(owner, source, oid)
	require.NoError(t, err)
	return ref, found
}

func mustAttachments(t *testing.T, db database.DB, grainID types.GrainID) []database.AttachedCapabilityRow {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.GrainAttachedCapabilities(grainID)
	require.NoError(t, err)
	return rows
}

// TestPowerboxOfferCrossGrainAcceptedIntoChosenGrain covers M17-13 R1/R2: an
// offer accepted into an owned target grain creates one grain-owned sturdyRef
// row owner=T, grainId=S and no keyring entry; add and save both work, a
// repeat acceptance keeps the same row/token and intersects the cap, and
// AcceptOfferInto @9 carries the target.
func TestPowerboxOfferCrossGrainAcceptedIntoChosenGrain(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedCrossGrainWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")

	shell := newOfferShell(t, db, alice, sid)
	desc := shellPowerboxDescriptor(t, grain.UiView_TypeID)
	oid := viewTestObjectID(t, 7)

	view := viewTestView(t, 7)
	offered1 := capnp.Client(view.AddRef())
	token := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		offered1, []bool{true, true}, "a document", desc)

	id, err := callAcceptOfferInto(t, shell.api, token, "add", "grainT")
	require.NoError(t, err)
	assert.Empty(t, id, "a target attachment is not navigated to")
	assert.Empty(t, keyringViews(t, db, "id_alice"),
		"cross-grain acceptance must not create an account keyring entry")

	ref, found := mustFindGrainRef(t, db, "grainT", "grain123", oid)
	require.True(t, found, "the target attachment row must exist")
	assert.Equal(t, types.GrainID("grain123"), ref.GrainID)
	assert.Equal(t, "a document", ref.Label)
	assert.Equal(t, "tt", ref.AttenuatedPermissions)
	assert.NotEmpty(t, ref.SealedToken)
	assert.Equal(t, time.Unix(math.MaxInt64, 0), ref.Expires)

	// The offer is consumed and its capability released.
	assert.Empty(t, callPendingOffers(t, shell.api))
	_, err = callAcceptOfferInto(t, shell.api, token, "add", "grainT")
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	// "save" into the same target/object reuses the row and token.
	view2 := viewTestView(t, 7)
	token2 := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		capnp.Client(view2.AddRef()), []bool{true, true}, "a document", desc)
	id, err = callAcceptOfferInto(t, shell.api, token2, "save", "grainT")
	require.NoError(t, err)
	assert.Empty(t, id)
	rows := mustAttachments(t, db, "grainT")
	require.Len(t, rows, 1, "a repeat acceptance must reuse the existing attachment row")
	ref2, found := mustFindGrainRef(t, db, "grainT", "grain123", oid)
	require.True(t, found)
	assert.Equal(t, ref.SealedToken, ref2.SealedToken, "the row token is kept")
	assert.Equal(t, "tt", ref2.AttenuatedPermissions)
}

// TestShellAcceptOfferIntoGrain drives the shell bridge accept route with a
// targetGrainId body, and checks open/dismiss with a target is refused without
// consuming the offer.
func TestShellAcceptOfferIntoGrain(t *testing.T) {
	f := newShellPowerboxFixture(t)
	saveViewForGrain(t, f.db, "grain123", 7)
	view := viewTestView(t, 7)

	token := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(view.AddRef()), []bool{true}, "a document", "", "", []uint64{grain.UiView_TypeID})

	// open/dismiss with a target are refused before consuming the offer.
	for _, action := range []string{"open", "dismiss"} {
		rec := serveHTTP(t, f.srv, shellPowerboxPost(
			"/shell/api/powerbox/offers/"+token+"/accept",
			`{"action":"`+action+`","targetGrainId":"grain456"}`,
			f.aliceCookie, f.aliceCSRF,
		))
		assert.Equal(t, http.StatusBadRequest, rec.Code, "action %s with target", action)
	}
	assert.Len(t, callPendingOffers(t, shellAPIForTest(t, f)), 1, "the refused offer stays pending")

	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+token+"/accept",
		`{"action":"add","targetGrainId":"grain456"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp shellAcceptOfferResponse
	require.NoError(t, jsonUnmarshal(rec.Body.Bytes(), &resp))
	assert.Empty(t, resp.ViewID)
	oid := viewTestObjectID(t, 7)
	_, found := mustFindGrainRef(t, f.db, "grain456", "grain123", oid)
	assert.True(t, found)
	assert.Empty(t, keyringViews(t, f.db, "id_alice"))
}

// TestPowerboxCrossAccountOfferRejected covers R1's ownership rule: a target
// owned by another account (even shared with the caller) is refused, wrong
// account/session bindings leave no rows and leave the offer intact, and an
// offering grain shared by another account is allowed when the caller holds a
// live grant.
func TestPowerboxCrossAccountOfferRejected(t *testing.T) {
	db := openTestDB(t)
	alice, bob := seedCrossGrainWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	saveViewForGrain(t, db, "grainB", 8)
	sid := []byte("sid-alice")
	desc := shellPowerboxDescriptor(t, grain.UiView_TypeID)
	addAttachmentGrant(t, db, []bool{true, false})

	shell := newOfferShell(t, db, alice, sid)
	oid := viewTestObjectID(t, 7)
	view := viewTestView(t, 7)
	offered := capnp.Client(view.AddRef())
	token := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		offered, []bool{true}, "a document", desc)

	// Target grainB belongs to bob (shared with alice through the grant).
	_, err := callAcceptOfferInto(t, shell.api, token, "add", "grainB")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be owned by you")
	assert.Empty(t, mustAttachments(t, db, "grainB"))
	assert.Empty(t, mustAttachments(t, db, "grainT"))
	_, found := mustFindGrainRef(t, db, "grainB", "grain123", oid)
	assert.False(t, found)
	assert.Empty(t, keyringViews(t, db, "id_alice"))

	// A wrong account and another session of the same account are refused;
	// the offer is left in place for its owner. The previous target-ownership
	// refusal consumed that first offer, so register a fresh one here.
	viewWrong := viewTestView(t, 7)
	tokenWrong := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		capnp.Client(viewWrong.AddRef()), []bool{true}, "a document", desc)
	otherAccount := newOfferShellOn(t, shell.srv, shell.store, bob, sid)
	_, err = callAcceptOfferInto(t, otherAccount.api, tokenWrong, "add", "grainT")
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
	otherSession := newOfferShellOn(t, shell.srv, shell.store, alice, []byte("sid-other-tab"))
	_, err = callAcceptOfferInto(t, otherSession.api, tokenWrong, "add", "grainT")
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
	assert.Len(t, callPendingOffers(t, shell.api), 1, "a wrong session must not consume the offer")
	assert.Empty(t, mustAttachments(t, db, "grainT"))

	// The rightful owner can still accept into the target.
	_, err = callAcceptOfferInto(t, shell.api, tokenWrong, "add", "grainT")
	require.NoError(t, err)

	// Shared offering grain owned by bob: alice holds a grant on grainB and
	// can attach its saved view into her own grainT.
	oidB := viewTestObjectID(t, 8)
	viewB := viewTestView(t, 8)
	tokenB := registerOfferInGrain(t, shell.srv, "id_alice", "grainB", sid,
		capnp.Client(viewB.AddRef()), []bool{true, true}, "shared doc", desc)
	id, err := callAcceptOfferInto(t, shell.api, tokenB, "add", "grainT")
	require.NoError(t, err)
	assert.Empty(t, id)
	refB, found := mustFindGrainRef(t, db, "grainT", "grainB", oidB)
	require.True(t, found)
	assert.Equal(t, "tf", refB.AttenuatedPermissions, "the cap is the caller's live grant on the shared source")
}

// TestPowerboxCrossGrainPersistsAndRevokes covers R2/R5: the attachment is
// persisted (survives a fresh DB handle), listAttachedCapabilities returns its
// token/label/source/permissions, restore goes through the source grain's
// MainView and wraps in the attenuation membrane, target revocation and drops
// remove the row and refuse the old capability, source deletion cascades and
// target purge deletes attachments.
func TestPowerboxCrossGrainPersistsAndRevokes(t *testing.T) {
	db, dbPath := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })
	alice, _ := seedCrossGrainWorld(t, db)
	saveViewForGrain(t, db, "grainB", 8)
	addAttachmentGrant(t, db, []bool{true, false})
	sid := []byte("sid-alice")
	desc := shellPowerboxDescriptor(t, grain.UiView_TypeID)

	shell := newOfferShell(t, db, alice, sid)

	// The source grain's MainView.restore returns a UiView fake whose
	// newSession records the permissions the membrane forwards.
	restoredView := &fakeMainView{permissionCount: 2}
	srcView := &fakeMainView{permissionCount: 2}
	srcView.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		require.Equal(t, uint64(8), oid.Uint64(0))
		return capnp.Client(grain.UiView_ServerToClient(restoredView)).AddRef(), nil
	}
	installFakeContainerFor(shell.srv, "grainB", srcView)

	view := viewTestView(t, 8)
	token := registerOfferInGrain(t, shell.srv, "id_alice", "grainB", sid,
		capnp.Client(view.AddRef()), []bool{true, true}, "shared doc", desc)
	_, err := callAcceptOfferInto(t, shell.api, token, "add", "grainT")
	require.NoError(t, err)

	// The attachment is visible to the target's own SandstormApi only.
	api := &sandstormApiImpl{
		db:       db,
		sessions: shell.store,
		grainID:  "grainT",
		view:     &grainMainView{},
		server:   shell.srv,
		registry: newAttenuatedCapRegistry(),
		log:      slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	}
	apiClient := grain.SandstormApi_ServerToClient(api)
	defer apiClient.Release()
	listFut, listRel := apiClient.ListAttachedCapabilities(context.Background(), nil)
	listRes, err := listFut.Struct()
	require.NoError(t, err)
	attList, err := listRes.Attachments()
	require.NoError(t, err)
	require.Equal(t, 1, attList.Len())
	att := attList.At(0)
	gotToken, err := att.Token()
	require.NoError(t, err)
	gotToken = append([]byte(nil), gotToken...)
	require.NotEmpty(t, gotToken)
	sourceID, err := att.SourceGrainId()
	require.NoError(t, err)
	assert.Equal(t, "grainB", sourceID)
	label, err := att.Label()
	require.NoError(t, err)
	labelText, err := label.DefaultText()
	require.NoError(t, err)
	assert.Equal(t, "shared doc", labelText)
	attPerms, err := att.Permissions()
	require.NoError(t, err)
	gotPerms := make([]bool, attPerms.Len())
	for i := range gotPerms {
		gotPerms[i] = attPerms.At(i)
	}
	assert.Equal(t, []bool{true, false}, gotPerms)
	listRel()

	// Restore through the source grain's MainView; the returned membrane
	// caps newSession's UserInfo.permissions to live ∩ mask.
	restored := restoreCap(t, apiClient, gotToken)
	defer restored.Release()
	require.NoError(t, callViewNewSession(t, grain.UiView(restored), []bool{true, true}))
	assert.Equal(t, []bool{true, false}, restoredView.gotPermissions)

	// Reopening the database still sees the row with owner=T and grainId=S.
	db2 := reopenTestDB(t, dbPath)
	defer func() { _ = db2.Close() }()
	ref, found := mustFindGrainRef(t, db2, "grainT", "grainB", viewTestObjectID(t, 8))
	require.True(t, found)
	assert.Equal(t, "tf", ref.AttenuatedPermissions)

	// Revoking the attachment through the target grain's controller deletes
	// the row and refuses the old capability on the next call.
	tx, err := db.Begin()
	require.NoError(t, err)
	caps, err := tx.GrainSavedCapabilities("grainT")
	require.NoError(t, err)
	require.Len(t, caps, 1)
	prefix := append([]byte(nil), caps[0].TokenHashPrefix...)
	tx.Rollback()
	ctrl := uiViewControllerImpl{
		GrainID: "grainT",
		Session: session.UserSession{Credential: alice},
		DB:      db,
		Server:  shell.srv,
	}
	res, err := ctrl.revokeCapability(context.Background(), prefix)
	require.NoError(t, err)
	require.True(t, res.Ok, "revoke failed: %s", res.Message)
	assert.Empty(t, mustAttachments(t, db, "grainT"))
	assert.Error(t, callViewNewSession(t, grain.UiView(restored), []bool{true, true}),
		"the membrane must refuse after its attachment was revoked")

	// Source grain deletion cascades to the attachment row.
	view2 := viewTestView(t, 8)
	token2 := registerOfferInGrain(t, shell.srv, "id_alice", "grainB", sid,
		capnp.Client(view2.AddRef()), []bool{true, true}, "shared doc", desc)
	_, err = callAcceptOfferInto(t, shell.api, token2, "add", "grainT")
	require.NoError(t, err)
	require.Len(t, mustAttachments(t, db, "grainT"), 1)
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.PermanentlyDeleteGrain("grainB"))
	require.NoError(t, tx.Commit())
	assert.Empty(t, mustAttachments(t, db, "grainT"), "deleting the source grain cascades to attachments")

	// Target purge deletes attachments too.
	saveViewForGrain(t, db, "grain123", 7)
	view3 := viewTestView(t, 7)
	token3 := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		capnp.Client(view3.AddRef()), []bool{true}, "doc", desc)
	_, err = callAcceptOfferInto(t, shell.api, token3, "add", "grainT")
	require.NoError(t, err)
	require.Len(t, mustAttachments(t, db, "grainT"), 1)
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.PermanentlyDeleteGrain("grainT"))
	require.NoError(t, tx.Commit())
	_, found = mustFindGrainRef(t, db, "grainT", "grain123", viewTestObjectID(t, 7))
	assert.False(t, found)
}

// TestCrossGrainAttachRejectsSameGrainAndNonUiView covers R1's other
// validations, and that a refused offer is still consumed and its capability
// released.
func TestCrossGrainAttachRejectsSameGrainAndNonUiView(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedCrossGrainWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")
	shell := newOfferShell(t, db, alice, sid)
	desc := shellPowerboxDescriptor(t, grain.UiView_TypeID)

	view := viewTestView(t, 7)
	offered := capnp.Client(view.AddRef())
	token := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		offered, []bool{true}, "a document", desc)
	_, err := callAcceptOfferInto(t, shell.api, token, "add", "grain123")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "different from the offering grain")
	assert.False(t, offered.IsValid(), "a refused acceptance must still release the offer capability")
	assert.Empty(t, mustAttachments(t, db, "grain123"))

	nonUI := shellPowerboxDescriptor(t, 0x1234)
	view2 := viewTestView(t, 7)
	offered2 := capnp.Client(view2.AddRef())
	token2 := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		offered2, []bool{true}, "a document", nonUI)
	_, err = callAcceptOfferInto(t, shell.api, token2, "add", "grainT")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only a UiView")
	assert.False(t, offered2.IsValid())
	assert.Empty(t, mustAttachments(t, db, "grainT"))
}

// TestCrossGrainTargetMustBeOwnedAndLive covers the trashed-target refusal.
func TestCrossGrainTargetMustBeOwnedAndLive(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedCrossGrainWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.TrashGrain("grainT", time.Now()))
	require.NoError(t, tx.Commit())

	sid := []byte("sid-alice")
	shell := newOfferShell(t, db, alice, sid)
	desc := shellPowerboxDescriptor(t, grain.UiView_TypeID)
	view := viewTestView(t, 7)
	offered := capnp.Client(view.AddRef())
	token := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		offered, []bool{true}, "a document", desc)
	_, err = callAcceptOfferInto(t, shell.api, token, "add", "grainT")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trash")
	assert.Empty(t, mustAttachments(t, db, "grainT"))
	assert.False(t, offered.IsValid())
}

// TestCrossGrainCancelExpireReleasesCapability covers R4/R5's release rules:
// an invalid action/target is refused without consuming the offer, a valid
// dismiss releases the capability, the expiry sweep releases an abandoned
// offer, and session shutdown/close revokes registered attenuated caps and
// releases their inner references.
func TestCrossGrainCancelExpireReleasesCapability(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedCrossGrainWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")
	shell := newOfferShell(t, db, alice, sid)
	desc := shellPowerboxDescriptor(t, grain.UiView_TypeID)

	// A target with open/dismiss is refused before the offer is consumed.
	for _, action := range []string{"open", "dismiss"} {
		offered := capnp.ErrorClient(assert.AnError)
		token := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
			offered, []bool{true}, "a document", desc)
		_, err := callAcceptOfferInto(t, shell.api, token, action, "grainT")
		require.Error(t, err)
		assert.True(t, offered.IsValid(), "action %s with target must not consume the offer", action)
		assert.Len(t, callPendingOffers(t, shell.api), 1)
		// Dismissing without a target still consumes and releases it.
		_, err = callAcceptOfferInto(t, shell.api, token, "dismiss", "")
		require.NoError(t, err)
		assert.False(t, offered.IsValid())
	}
	assert.Empty(t, mustAttachments(t, db, "grainT"))
	assert.Empty(t, keyringViews(t, db, "id_alice"))

	// Expiry sweep releases an abandoned offer's capability.
	offered := capnp.ErrorClient(assert.AnError)
	registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		offered, []bool{true}, "expiring", desc)
	shell.srv.powerbox.now = func() time.Time { return time.Now().Add(powerboxTokenTTL + time.Minute) }
	shell.srv.powerbox.sweep()
	assert.False(t, offered.IsValid())
	assert.Empty(t, mustAttachments(t, db, "grainT"))

	// Shutdown revokes a registered attenuated claim and releases the inner ref.
	claimDB := openTestDB(t)
	seedGrain(t, claimDB, "id_alice", "id_bob")
	tieTestGrant(t, claimDB, []bool{true, true})
	srv, _ := newTestServer(t, claimDB)
	view := &fakeMainView{permissionCount: 2}
	inner := capnp.Client(grain.UiView_ServerToClient(view))
	reg := newAttenuatedCapRegistry()
	impl := sessionCtxImpl{
		perms:     []bool{true, true},
		accountID: "id_bob",
		grainID:   "grain123",
		sessionID: "sid-bob",
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, "id_bob", "grain123", 2),
		caps:      reg,
	}
	client := grain.SessionContext_ServerToClient(impl)
	t.Cleanup(client.Release)
	token2, err := srv.powerbox.addRequestKind(
		powerboxBindings{accountID: "id_bob", grainID: "grain123", sessionID: "sid-bob"},
		nil, inner, true,
	)
	require.NoError(t, err)
	claimed, err := callClaimRequest(t, client, token2, []bool{true, false})
	require.NoError(t, err)
	require.True(t, inner.IsValid())
	impl.Shutdown()
	assert.False(t, inner.IsValid(), "shutdown must release the inner capability reference")
	assert.Error(t, callViewNewSession(t, grain.UiView(claimed), []bool{true, true}))

	// Close revokes registered attenuated caps too.
	view2 := &fakeMainView{permissionCount: 2}
	inner2 := capnp.Client(grain.UiView_ServerToClient(view2))
	impl2 := sessionCtxImpl{
		perms:     []bool{true, true},
		accountID: "id_bob",
		grainID:   "grain123",
		sessionID: "sid-bob",
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, "id_bob", "grain123", 2),
		caps:      newAttenuatedCapRegistry(),
	}
	impl2.opened.add(types.ViewID("view-1"))
	client2 := grain.SessionContext_ServerToClient(impl2)
	t.Cleanup(client2.Release)
	token3, err := srv.powerbox.addRequestKind(
		powerboxBindings{accountID: "id_bob", grainID: "grain123", sessionID: "sid-bob"},
		nil, inner2, true,
	)
	require.NoError(t, err)
	claimed2, err := callClaimRequest(t, client2, token3, []bool{true, false})
	require.NoError(t, err)
	defer claimed2.Release()
	closeFut, closeRel := client2.Close(context.Background(), nil)
	_, err = closeFut.Struct()
	closeRel()
	require.NoError(t, err)
	assert.False(t, inner2.IsValid(), "close must release the inner capability reference")
	assert.Error(t, callViewNewSession(t, grain.UiView(claimed2), []bool{true, true}))
}

// TestCrossGrainDroppedAttachmentReleasesCapability covers SandstormApi.drop on
// a target attachment: it removes only the target's row (the source's own
// saved reference survives thanks to the owner-scoped unique index), and the
// already-restored membrane refuses on the next call.
func TestCrossGrainDroppedAttachmentReleasesCapability(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedCrossGrainWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")
	desc := shellPowerboxDescriptor(t, grain.UiView_TypeID)
	shell := newOfferShell(t, db, alice, sid)

	restoredView := &fakeMainView{permissionCount: 2}
	srcView := &fakeMainView{permissionCount: 2}
	srcView.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		return capnp.Client(grain.UiView_ServerToClient(restoredView)).AddRef(), nil
	}
	installFakeContainerFor(shell.srv, "grain123", srcView)

	view := viewTestView(t, 7)
	token := registerOfferInGrain(t, shell.srv, "id_alice", "grain123", sid,
		capnp.Client(view.AddRef()), []bool{true}, "a document", desc)
	_, err := callAcceptOfferInto(t, shell.api, token, "add", "grainT")
	require.NoError(t, err)

	api := &sandstormApiImpl{
		db:       db,
		sessions: shell.store,
		grainID:  "grainT",
		view:     &grainMainView{},
		server:   shell.srv,
		registry: newAttenuatedCapRegistry(),
		log:      slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	}
	apiClient := grain.SandstormApi_ServerToClient(api)
	defer apiClient.Release()
	listFut, listRel := apiClient.ListAttachedCapabilities(context.Background(), nil)
	listRes, err := listFut.Struct()
	require.NoError(t, err)
	attachments, err := listRes.Attachments()
	require.NoError(t, err)
	require.Equal(t, 1, attachments.Len())
	attToken, err := attachments.At(0).Token()
	require.NoError(t, err)
	attToken = append([]byte(nil), attToken...)
	listRel()
	restored := restoreCap(t, apiClient, attToken)
	defer restored.Release()

	dropFut, dropRel := apiClient.Drop(context.Background(), func(p grain.SandstormApi_drop_Params) error {
		return p.SetToken(attToken)
	})
	_, err = dropFut.Struct()
	dropRel()
	require.NoError(t, err)

	// Only the target's attachment row went away.
	assert.Empty(t, mustAttachments(t, db, "grainT"))
	_, found := mustFindGrainRef(t, db, "grain123", "grain123", viewTestObjectID(t, 7))
	assert.True(t, found, "the source grain's own saved row must survive a target drop")
	assert.Error(t, callViewNewSession(t, grain.UiView(restored), []bool{true, true}),
		"the membrane must refuse after its attachment was dropped")
}

// TestSandstormApiListAttachedCapabilitiesReturnsNoForeignToken verifies the
// target listing is scoped to the calling grain: another grain's attachment
// token never appears.
func TestSandstormApiListAttachedCapabilitiesReturnsNoForeignToken(t *testing.T) {
	db := openTestDB(t)
	store := session.NewStore([][32]byte{{}})
	alice, _ := seedCrossGrainWorld(t, db)
	_ = alice
	tx, err := db.Begin()
	require.NoError(t, err)
	targetKey1 := []byte("token-target-1")
	sealed1, err := store.SealToken(targetKey1)
	require.NoError(t, err)
	_, err = tx.SaveSturdyRef(
		database.SturdyRefKey{Token: []byte("row-1"), OwnerType: "grain", Owner: "grainT"},
		database.SturdyRefValue{
			Expires:               time.Unix(math.MaxInt64, 0),
			GrainID:               "grainB",
			ObjectID:              viewTestObjectID(t, 21),
			Label:                 "mine",
			SealedToken:           sealed1,
			AttenuatedPermissions: "t",
		},
	)
	require.NoError(t, err)
	targetKey2 := []byte("token-target-2")
	sealed2, err := store.SealToken(targetKey2)
	require.NoError(t, err)
	_, err = tx.SaveSturdyRef(
		database.SturdyRefKey{Token: []byte("row-2"), OwnerType: "grain", Owner: "grainU"},
		database.SturdyRefValue{
			Expires:               time.Unix(math.MaxInt64, 0),
			GrainID:               "grainB",
			ObjectID:              viewTestObjectID(t, 22),
			Label:                 "other",
			SealedToken:           sealed2,
			AttenuatedPermissions: "t",
		},
	)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{
		db:       db,
		sessions: store,
		grainID:  "grainT",
		log:      slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})
	defer api.Release()
	fut, rel := api.ListAttachedCapabilities(context.Background(), nil)
	res, err := fut.Struct()
	require.NoError(t, err)
	list, err := res.Attachments()
	require.NoError(t, err)
	require.Equal(t, 1, list.Len())
	tok, err := list.At(0).Token()
	require.NoError(t, err)
	assert.Equal(t, targetKey1, tok)
	label, err := list.At(0).Label()
	require.NoError(t, err)
	text, err := label.DefaultText()
	require.NoError(t, err)
	assert.Equal(t, "mine", text)
	rel()
}

// helpers used above -------------------------------------------------------

func callViewNewSession(t *testing.T, view grain.UiView, perms []bool) error {
	t.Helper()
	fut, rel := view.NewSession(context.Background(), func(p grain.UiView_newSession_Params) error {
		ui, err := p.NewUserInfo()
		if err != nil {
			return err
		}
		pl, err := ui.NewPermissions(int32(len(perms)))
		if err != nil {
			return err
		}
		for i, bit := range perms {
			pl.Set(i, bit)
		}
		p.SetSessionType(websession.WebSession_TypeID)
		return p.SetTabId([]byte("tab-1"))
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

func jsonUnmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// shellAPIForTest is a small adapter for tests that only need a shell's
// pending-offer count; it reads the server's registry directly through a
// throwaway connection.
func shellAPIForTest(t *testing.T, f *shellPowerboxFixture) external.ExternalApi {
	t.Helper()
	sess := shellPowerboxSessionFor(t, f.store, f.aliceCookie)
	api := externalApiImpl{
		server:       f.srv,
		userSession:  sess,
		sessionStore: f.store,
		subs:         newConnSubs(f.srv, sess),
	}
	t.Cleanup(api.subs.close)
	client := external.ExternalApi_ServerToClient(api)
	t.Cleanup(client.Release)
	return client
}
