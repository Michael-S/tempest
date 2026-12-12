package servermain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// listedToken is a plain-Go copy of one external.SharingTokenInfo row.
type listedToken struct {
	ID          []byte
	Note        string
	Permissions []bool
	Created     uint64
}

// listedGrain is a plain-Go copy of one external.GrainSharingLinks group.
type listedGrain struct {
	ID     types.GrainID
	Title  string
	Tokens []listedToken
}

// callListSharingTokens drives UserSession.listSharingTokens through a real
// client, so the result is allocated the way the shell's call allocates it.
func callListSharingTokens(
	t *testing.T,
	srv *server,
	store session.Store,
	cred types.Credential,
) []listedGrain {
	t.Helper()
	c := external.UserSession_ServerToClient(testUserSession(srv, store, cred))
	defer c.Release()

	fut, rel := c.ListSharingTokens(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	groups, err := res.Grains()
	require.NoError(t, err)

	out := make([]listedGrain, groups.Len())
	for i := range out {
		item := groups.At(i)
		id, err := item.GrainId()
		require.NoError(t, err)
		title, err := item.GrainTitle()
		require.NoError(t, err)
		tokens, err := item.Tokens()
		require.NoError(t, err)
		out[i] = listedGrain{
			ID:     types.GrainID(id),
			Title:  title,
			Tokens: make([]listedToken, tokens.Len()),
		}
		for j := range out[i].Tokens {
			token := tokens.At(j)
			tokenID, err := token.Id()
			require.NoError(t, err)
			note, err := token.Note()
			require.NoError(t, err)
			permList, err := token.Permissions()
			require.NoError(t, err)
			perms := make([]bool, permList.Len())
			for k := range perms {
				perms[k] = permList.At(k)
			}
			out[i].Tokens[j] = listedToken{
				ID:          append([]byte(nil), tokenID...),
				Note:        note,
				Permissions: perms,
				Created:     token.Created(),
			}
		}
	}
	return out
}

// sharingLinksFixture seeds Alice owning two grains (Alpha project, Beta
// project) and returns her login credential. Everything is committed, so the
// capnp server's own transactions can see it.
func sharingLinksFixture(t *testing.T, db database.DB) types.Credential {
	t.Helper()
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123",
		PkgID:   "pkg123",
		OwnerID: "id_alice",
		Title:   "Alpha project",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain456",
		PkgID:   "pkg123",
		OwnerID: "id_alice",
		Title:   "Beta project",
	}))
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())
	return cred
}

// mintTestToken mints a sharing token for grainID as its owner and commits, so
// a subsequent call through a capability sees it.
func mintTestToken(
	t *testing.T,
	db database.DB,
	grainID types.GrainID,
	perms []bool,
	note string,
) string {
	t.Helper()
	tx := beginTestTx(t, db)
	token, err := makeSharingToken(tx, "id_alice", grainID, perms, note, 0)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return token
}

// revokeListedToken revokes the token whose hash is id through the per-grain
// controller, as the shell does.
func revokeListedToken(t *testing.T, db database.DB, cred types.Credential, grainID types.GrainID, id []byte) {
	t.Helper()
	ctrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: grainID,
		Session: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		DB:      db,
	})
	defer ctrl.Release()
	fut, rel := ctrl.RevokeSharingToken(context.Background(),
		func(p external.UiView_Controller_revokeSharingToken_Params) error {
			return p.SetId(id)
		})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
}

// restoreSharingToken drives ExternalApi.restore for a sharing token and
// returns its error; a nil error means the catch was redeemed.
func restoreSharingToken(
	t *testing.T,
	srv *server,
	store session.Store,
	cred types.Credential,
	token string,
) error {
	t.Helper()
	api := external.ExternalApi_ServerToClient(externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
		sessionStore: store,
	})
	defer api.Release()
	fut, rel := api.Restore(context.Background(), func(p external.ExternalApi_restore_Params) error {
		return p.SetSturdyRef([]byte(token))
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

// TestListSharingTokensCrossGrain is M2-02 R1/R6: two owned grains with three
// links come back grouped by grain (titles from the grain rows), and within a
// grain the newest link is first.
func TestListSharingTokensCrossGrain(t *testing.T) {
	db := openTestDB(t)
	cred := sharingLinksFixture(t, db)
	srv, store := newTestServer(t, db)

	mintTestToken(t, db, "grain123", []bool{true}, "older")
	// createdAt has one-second resolution, and equal timestamps keep their
	// insertion order, so a real gap is needed to exercise the sort.
	time.Sleep(1100 * time.Millisecond)
	mintTestToken(t, db, "grain123", []bool{true, false}, "newer")
	mintTestToken(t, db, "grain456", []bool{false, true}, "beta link")

	groups := callListSharingTokens(t, srv, store, cred)
	require.Len(t, groups, 2)
	assert.Equal(t, "Alpha project", groups[0].Title, "groups are ordered by grain title")
	assert.Equal(t, types.GrainID("grain123"), groups[0].ID)
	assert.Equal(t, "Beta project", groups[1].Title)
	assert.Equal(t, types.GrainID("grain456"), groups[1].ID)

	require.Len(t, groups[0].Tokens, 2)
	assert.Equal(t, "newer", groups[0].Tokens[0].Note, "newest link first")
	assert.Equal(t, []bool{true, false}, groups[0].Tokens[0].Permissions)
	assert.NotZero(t, groups[0].Tokens[0].Created)
	assert.Equal(t, "older", groups[0].Tokens[1].Note)

	require.Len(t, groups[1].Tokens, 1)
	assert.Equal(t, "beta link", groups[1].Tokens[0].Note)
	assert.Equal(t, []bool{false, true}, groups[1].Tokens[0].Permissions)
}

// TestListSharingTokensSkipsGrantsAndEmptyGrains is M2-02 R1's ownership rule:
// a grain the caller merely has a grant on is not listed, and a grain with no
// links contributes no empty group.
func TestListSharingTokensSkipsGrantsAndEmptyGrains(t *testing.T) {
	db := openTestDB(t)
	cred := sharingLinksFixture(t, db)
	srv, store := newTestServer(t, db)

	// A third grain owned by Bob, with a link; Alice has a grant on it.
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_bob")
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain789",
		PkgID:   "pkg123",
		OwnerID: "id_bob",
		Title:   "Carol's grain",
	}))
	require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain789", []bool{true}))
	require.NoError(t, tx.Commit())

	tx = beginTestTx(t, db)
	_, err := makeSharingToken(tx, "id_bob", "grain789", []bool{true}, "bob link", 0)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	mintTestToken(t, db, "grain123", []bool{true}, "mine")

	groups := callListSharingTokens(t, srv, store, cred)
	require.Len(t, groups, 1, "only owned grains with links are listed")
	assert.Equal(t, types.GrainID("grain123"), groups[0].ID)
}

// TestRevokeRemovesFromList is M2-02 R3: after a revoke the cross-grain listing
// no longer contains the link, and the grain's group disappears when its last
// link is gone.
func TestRevokeRemovesFromList(t *testing.T) {
	db := openTestDB(t)
	cred := sharingLinksFixture(t, db)
	srv, store := newTestServer(t, db)

	mintTestToken(t, db, "grain123", []bool{true}, "keep")
	dropNote := "drop"
	mintTestToken(t, db, "grain123", []bool{true}, dropNote)

	groups := callListSharingTokens(t, srv, store, cred)
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Tokens, 2)
	var dropID []byte
	for _, token := range groups[0].Tokens {
		if token.Note == dropNote {
			dropID = token.ID
		}
	}
	require.NotNil(t, dropID)

	revokeListedToken(t, db, cred, "grain123", dropID)

	groups = callListSharingTokens(t, srv, store, cred)
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Tokens, 1, "the revoked link disappeared from the list")
	assert.Equal(t, "keep", groups[0].Tokens[0].Note)

	// Revoking the last link drops the group entirely.
	revokeListedToken(t, db, cred, "grain123", groups[0].Tokens[0].ID)
	groups = callListSharingTokens(t, srv, store, cred)
	assert.Empty(t, groups)
}

// TestRevokedTokenCannotBeRedeemed is M2-02 R5: a recipient holding a revoked
// link is denied on its next attempt to redeem it, because the sturdyRef is
// gone.
func TestRevokedTokenCannotBeRedeemed(t *testing.T) {
	db := openTestDB(t)
	cred := sharingLinksFixture(t, db)
	srv, store := newTestServer(t, db)

	raw := mintTestToken(t, db, "grain123", []bool{true}, "to revoke")
	require.NoError(t, restoreSharingToken(t, srv, store, cred, raw),
		"a fresh link must redeem")

	// The listing is the only handle on the token: the shell revokes by
	// hash, not by URL.
	hash := sha256.Sum256([]byte(raw))
	groups := callListSharingTokens(t, srv, store, cred)
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Tokens, 1)
	assert.True(t, bytes.Equal(hash[:], groups[0].Tokens[0].ID),
		"listed id is sha256(token)")

	revokeListedToken(t, db, cred, "grain123", groups[0].Tokens[0].ID)
	assert.Error(t, restoreSharingToken(t, srv, store, cred, raw),
		"a revoked link must no longer redeem")
}

// TestRevokeDoesNotAffectOtherTokens is M2-02 R3/R5: revoking one link leaves
// the others on the grain intact and redeemable.
func TestRevokeDoesNotAffectOtherTokens(t *testing.T) {
	db := openTestDB(t)
	cred := sharingLinksFixture(t, db)
	srv, store := newTestServer(t, db)

	mintTestToken(t, db, "grain123", []bool{true}, "drop")
	other := mintTestToken(t, db, "grain123", []bool{true}, "keep")

	groups := callListSharingTokens(t, srv, store, cred)
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Tokens, 2)
	var dropID []byte
	for _, token := range groups[0].Tokens {
		if token.Note == "drop" {
			dropID = token.ID
		}
	}
	require.NotNil(t, dropID)
	revokeListedToken(t, db, cred, "grain123", dropID)

	require.NoError(t, restoreSharingToken(t, srv, store, cred, other),
		"the other link must still redeem")
}
