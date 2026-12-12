package servermain

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// redeemFixture seeds Alice owning grain123 and Bob as a separate user with a
// dev credential, so Bob can redeem a link Alice minted. Everything is
// committed: the RPC's own transactions must see it.
func redeemFixture(t *testing.T, db database.DB) types.Credential {
	t.Helper()
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	addTestCredential(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	bob := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.Commit())
	return bob
}

// TestRedeemAddsGrainToKeyring is M2-03 R1: redeeming a link gives the
// recipient a keyring entry carrying the token's permissions, so the grain is
// in their list and getWebSession will not 403 (that is M0-02's ErrNoGrant).
func TestRedeemAddsGrainToKeyring(t *testing.T) {
	db := openTestDB(t)
	bob := redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	raw := mintTestToken(t, db, "grain123", []bool{true, false}, "read only")
	require.NoError(t, restoreSharingToken(t, srv, store, bob, raw))

	tx := beginTestTx(t, db)
	views, err := tx.AccountKeyring("id_bob").AllUiViews()
	require.NoError(t, err)
	require.Len(t, views, 1, "the redeemed grain must appear in the recipient's list")
	assert.Equal(t, types.GrainID("grain123"), views[0].Grain.ID)
	assert.Equal(t, "Test grain", views[0].Grain.Title)
	assert.Equal(t, []bool{true, false}, views[0].Permissions)
}

// TestRedeemTwiceUnionsPermissions is M2-03 R5: two links grant the union of
// their bits, and the recipient still has exactly one list entry (the keyring
// is keyed by grain id, so the pills dedupe rather than duplicate).
func TestRedeemTwiceUnionsPermissions(t *testing.T) {
	db := openTestDB(t)
	bob := redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	read := mintTestToken(t, db, "grain123", []bool{true, false}, "read")
	write := mintTestToken(t, db, "grain123", []bool{false, true}, "write")
	require.NoError(t, restoreSharingToken(t, srv, store, bob, read))
	require.NoError(t, restoreSharingToken(t, srv, store, bob, write))

	tx := beginTestTx(t, db)
	perms, err := resolvePermissions(tx, "id_bob", "grain123", 2)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true}, perms)

	views, err := tx.AccountKeyring("id_bob").AllUiViews()
	require.NoError(t, err)
	require.Len(t, views, 1, "two links still mean one grain in the list")
	assert.Equal(t, []bool{true, true}, views[0].Permissions)
}

// TestRedeemThenSessionHasTokenPermissions is M2-03 R4/R7's end-to-end path:
// after redemption the grant is in the keyring, and getWebSession hands the app
// exactly the token's permissions - no second code path, no client-supplied
// bits.
func TestRedeemThenSessionHasTokenPermissions(t *testing.T) {
	db := openTestDB(t)
	bob := redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	raw := mintTestToken(t, db, "grain123", []bool{true, false}, "read only")
	require.NoError(t, restoreSharingToken(t, srv, store, bob, raw))

	view := &fakeMainView{permissionCount: 2}
	installFakeContainer(srv, view)

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com"},
		session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_bob",
		},
	)
	require.NoError(t, err)
	ws.Release()

	assert.Equal(t, []bool{true, false}, view.gotPermissions)
}

// TestRedeemDoesNotGrantMoreThanToken is M2-03 R4's clamping half: the token
// defines two bits, the app now declares three; the session gets the token's
// bits and false for the rest.
func TestRedeemDoesNotGrantMoreThanToken(t *testing.T) {
	db := openTestDB(t)
	bob := redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	raw := mintTestToken(t, db, "grain123", []bool{true, false}, "one bit")
	require.NoError(t, restoreSharingToken(t, srv, store, bob, raw))

	view := &fakeMainView{permissionCount: 3}
	installFakeContainer(srv, view)

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com"},
		session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_bob",
		},
	)
	require.NoError(t, err)
	ws.Release()

	assert.Equal(t, []bool{true, false, false}, view.gotPermissions,
		"a third permission defined after the link was minted must stay ungranted")
}

// TestRedeemExpiredLinkRejected is M2-03 R2: an expired link reports the same
// "expired or been revoked" outcome as a deleted one, and attaches nothing.
func TestRedeemExpiredLinkRejected(t *testing.T) {
	db := openTestDB(t)
	bob := redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	tx := beginTestTx(t, db)
	raw, err := tx.NewSharingToken(
		"grain123", []bool{true}, "expired", time.Now().Add(-time.Minute),
	)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	err = restoreSharingToken(t, srv, store, bob, raw)
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrSharingLinkInvalid.Error())

	tx = beginTestTx(t, db)
	views, err := tx.AccountKeyring("id_bob").AllUiViews()
	require.NoError(t, err)
	assert.Empty(t, views, "a refused redemption must not attach a grant")
}

// TestTamperedTokenRejected is M2-03 R7: the permissions live in the sealed
// sturdyRef, and the token string is only the database key (sha256(token)), so
// editing a character cannot widen the grant - it can only fail to restore.
func TestTamperedTokenRejected(t *testing.T) {
	db := openTestDB(t)
	bob := redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	raw := mintTestToken(t, db, "grain123", []bool{true, false}, "read only")
	tampered := []byte(raw)
	last := len(tampered) - 1
	if tampered[last] == 'A' {
		tampered[last] = 'B'
	} else {
		tampered[last] = 'A'
	}

	err := restoreSharingToken(t, srv, store, bob, string(tampered))
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrSharingLinkInvalid.Error())

	tx := beginTestTx(t, db)
	views, err := tx.AccountKeyring("id_bob").AllUiViews()
	require.NoError(t, err)
	assert.Empty(t, views, "a tampered token must not attach a grant")
}

// TestAnonymousCannotRedeem is M2-03's deferral to M2-05: redemption attaches
// a grant, so an anonymous caller is refused rather than having CredentialAccount
// invent a visitor account for the empty credential.
func TestAnonymousCannotRedeem(t *testing.T) {
	db := openTestDB(t)
	redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	raw := mintTestToken(t, db, "grain123", []bool{true}, "read only")
	err := restoreSharingToken(t, srv, store, types.Credential{}, raw)
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrNotLoggedIn.Error())

	tx := beginTestTx(t, db)
	accountID, err := tx.CredentialAccountID(types.Credential{})
	require.NoError(t, err)
	assert.Empty(t, accountID, "redemption must never create an account")
}

// TestRedeemLogsAtInfo is M2-03 R8: the redemption is recorded with the grain,
// the recipient and the permission count.
func TestRedeemLogsAtInfo(t *testing.T) {
	db := openTestDB(t)
	bob := redeemFixture(t, db)

	var buf bytes.Buffer
	store := session.NewStore([][32]byte{{}})
	srv := newServer(
		Config{HTTP: HTTPConfig{RootDomain: "example.com"}},
		slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})),
		db,
		store,
	)
	t.Cleanup(srv.Release)

	raw := mintTestToken(t, db, "grain123", []bool{true, false}, "logged")
	require.NoError(t, restoreSharingToken(t, srv, store, bob, raw))

	logged := buf.String()
	assert.Contains(t, logged, "share link redeemed")
	assert.Contains(t, logged, "grain=grain123")
	assert.Contains(t, logged, "account=id_bob")
	assert.Contains(t, logged, "permissions=2")
}
