package servermain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// shellSharingFixture seeds an owner (alice) with two grains, a plain user
// (bob) who holds a keyring grant on grain123 but owns nothing, a user with a
// profile email (carol) and an admin (id_root). Each account has a live
// session cookie and CSRF token.
type shellSharingFixture struct {
	db          database.DB
	srv         *server
	aliceCookie *http.Cookie
	bobCookie   *http.Cookie
	carolCookie *http.Cookie
	adminCookie *http.Cookie
	aliceCSRF   string
	bobCSRF     string
	carolCSRF   string
	adminCSRF   string
}

func addShellSharingAccount(
	t *testing.T,
	tx database.Tx,
	id types.AccountID,
	role types.Role,
	displayName, handle, email string,
) types.Credential {
	t.Helper()
	profile := testProfile(t)
	if displayName != "" {
		dn, err := profile.NewDisplayName()
		require.NoError(t, err)
		require.NoError(t, dn.SetDefaultText(displayName))
	}
	if handle != "" {
		require.NoError(t, profile.SetPreferredHandle(handle))
	}
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      id,
		Role:    role,
		Profile: profile,
	}))
	cred := types.Credential{Type: types.DevCredential, ScopedID: string(id)}
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  id,
		Login:      true,
		Credential: cred,
	}))
	if email != "" {
		require.NoError(t, tx.AddCredential(database.NewCredential{
			AccountID: id,
			Login:     true,
			Credential: types.Credential{
				Type:     types.EmailCredential,
				ScopedID: email,
			},
		}))
	}
	return cred
}

// shellSharingViewInfo builds a cached ViewInfo with one permission per name.
func shellSharingViewInfo(t *testing.T, names ...string) grain.UiView_ViewInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	vi, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	perms, err := vi.NewPermissions(int32(len(names)))
	require.NoError(t, err)
	for i, name := range names {
		require.NoError(t, perms.At(i).SetName(name))
		title, err := perms.At(i).NewTitle()
		require.NoError(t, err)
		require.NoError(t, title.SetDefaultText(name))
		desc, err := perms.At(i).NewDescription()
		require.NoError(t, err)
		require.NoError(t, desc.SetDefaultText(name))
	}
	return vi
}

func newShellSharingFixture(t *testing.T) *shellSharingFixture {
	t.Helper()
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })

	tx := beginTestTx(t, db)
	aliceCred := addShellSharingAccount(t, tx, "id_alice", types.RoleUser, "Alice", "alice", "alice@example.com")
	bobCred := addShellSharingAccount(t, tx, "id_bob", types.RoleUser, "Bob", "bob", "bob@example.com")
	carolCred := addShellSharingAccount(t, tx, "id_carol", types.RoleUser, "Carol", "carol", "carol@example.com")
	adminCred := addShellSharingAccount(t, tx, "id_root", types.RoleAdmin, "Admin", "admin", "admin@example.com")
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123", PkgID: "pkg123", OwnerID: "id_alice", Title: "Alpha project",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain456", PkgID: "pkg123", OwnerID: "id_alice", Title: "Beta project",
	}))
	require.NoError(t, tx.SetGrainViewInfo("grain123", shellSharingViewInfo(t, "read", "write")))
	require.NoError(t, tx.SetGrainViewInfo("grain456", shellSharingViewInfo(t, "read", "write")))
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true, false}))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	aliceCookie := addLiveSession(t, srv, store, aliceCred)
	bobCookie := addLiveSession(t, srv, store, bobCred)
	carolCookie := addLiveSession(t, srv, store, carolCred)
	adminCookie := addLiveSession(t, srv, store, adminCred)
	return &shellSharingFixture{
		db:          db,
		srv:         srv,
		aliceCookie: aliceCookie,
		bobCookie:   bobCookie,
		carolCookie: carolCookie,
		adminCookie: adminCookie,
		aliceCSRF:   csrfFor(t, srv, aliceCookie),
		bobCSRF:     csrfFor(t, srv, bobCookie),
		carolCSRF:   csrfFor(t, srv, carolCookie),
		adminCSRF:   csrfFor(t, srv, adminCookie),
	}
}

func shellSnapshotFor(t *testing.T, srv *server, cookie *http.Cookie) shellGrainsResponse {
	t.Helper()
	rec := serveHTTP(t, srv, shellPanelGet("/shell/api/grains", cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellGrainsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	return body
}

func snapshotHasGrain(body shellGrainsResponse, id string) bool {
	for _, g := range body.Grains {
		if g.ID == id {
			return true
		}
	}
	return false
}

// TestShellSharingTokens covers M12-11 R1/R3: the owner mints a link, lists it
// with a base64url sha256 id, rejects empty permission requests and a bad id,
// revokes it, and a non-owner is refused list/revoke.
func TestShellSharingTokens(t *testing.T) {
	f := newShellSharingFixture(t)

	rec := serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain123/sharing-tokens",
		`{"permissions":[true,false],"note":"read link","expiresInSeconds":0}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var made shellMakeSharingTokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &made))
	require.NotEmpty(t, made.Token)

	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/sharing-tokens", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed shellSharingTokensResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	require.Len(t, listed.Tokens, 1)
	tok := listed.Tokens[0]
	assert.Equal(t, "read link", tok.Note)
	assert.Equal(t, []bool{true, false}, tok.Permissions)
	assert.NotZero(t, tok.Created)
	rawID, err := base64.RawURLEncoding.DecodeString(tok.ID)
	require.NoError(t, err)
	assert.Len(t, rawID, sha256.Size)
	assert.Equal(t, base64.RawURLEncoding.EncodeToString(rawID), tok.ID,
		"the id must be unpadded base64url")

	// Non-owner list and revoke are refused.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/sharing-tokens", f.bobCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())

	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain123/sharing-tokens/revoke",
		fmt.Sprintf(`{"id":%q}`, tok.ID), f.bobCookie, f.bobCSRF,
	))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())

	// An empty permission request from a caller holding permissions is refused.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain123/sharing-tokens",
		`{"permissions":[],"note":"empty"}`, f.aliceCookie, f.aliceCSRF,
	))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), ErrEmptySharingTokenPermissions.Error())

	// A wrong-length or malformed id is a 400, not a 500.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain123/sharing-tokens/revoke",
		`{"id":"abc"}`, f.aliceCookie, f.aliceCSRF,
	))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())

	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain123/sharing-tokens/revoke",
		fmt.Sprintf(`{"id":%q}`, tok.ID), f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/sharing-tokens", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"tokens":[]`, "an empty listing must be an array")
}

// TestShellSharedLinks covers M12-11 R1/R3: the grouped cross-grain listing,
// its ordering (groups by title, tokens newest first), the omission of grains
// the caller only holds a grant on, and the user-role gate.
func TestShellSharedLinks(t *testing.T) {
	f := newShellSharingFixture(t)

	mintTestToken(t, f.db, "grain123", []bool{true}, "older")
	// createdAt has one-second resolution and equal timestamps keep insertion
	// order, so a real gap is needed to exercise the newest-first sort.
	time.Sleep(1100 * time.Millisecond)
	mintTestToken(t, f.db, "grain123", []bool{false, true}, "newer")
	mintTestToken(t, f.db, "grain456", []bool{true}, "beta link")

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/sharing-links", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellSharingLinksResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Grains, 2)
	assert.Equal(t, "grain123", body.Grains[0].GrainID)
	assert.Equal(t, "Alpha project", body.Grains[0].GrainTitle)
	require.Len(t, body.Grains[0].Tokens, 2)
	assert.Equal(t, "newer", body.Grains[0].Tokens[0].Note, "newest link first")
	assert.Equal(t, []bool{false, true}, body.Grains[0].Tokens[0].Permissions)
	assert.NotZero(t, body.Grains[0].Tokens[0].Created)
	rawID, err := base64.RawURLEncoding.DecodeString(body.Grains[0].Tokens[0].ID)
	require.NoError(t, err)
	assert.Len(t, rawID, sha256.Size)
	assert.Equal(t, "older", body.Grains[0].Tokens[1].Note)
	assert.Equal(t, "grain456", body.Grains[1].GrainID)
	assert.Equal(t, "Beta project", body.Grains[1].GrainTitle)
	require.Len(t, body.Grains[1].Tokens, 1)
	assert.Equal(t, "beta link", body.Grains[1].Tokens[0].Note)

	// Bob is only a grantee on grain123, which has links; his list omits it.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/sharing-links", f.bobCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var bobBody shellSharingLinksResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bobBody))
	assert.Empty(t, bobBody.Grains)

	// A visitor is refused the listing.
	_, guestCookie := guestIdentity(t, f.srv)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/sharing-links", guestCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
}

// TestShellGrants covers M12-11 R1/R3: add/list/remove, grantee visibility,
// per-grantor removal, the permission resolution clamp and the owner/admin
// authorization rules.
func TestShellGrants(t *testing.T) {
	f := newShellSharingFixture(t)

	rec := serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants",
		`{"grantee":"id_carol","permissions":[true,false],"note":"editor"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain456/grants", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellGrantsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Grants, 1)
	grant := body.Grants[0]
	assert.Equal(t, "id_carol", grant.AccountID)
	assert.Equal(t, "Carol", grant.DisplayName)
	assert.Equal(t, "carol", grant.Handle)
	assert.Equal(t, []bool{true, false}, grant.Permissions)
	assert.Equal(t, "editor", grant.Note)
	assert.NotZero(t, grant.Created)
	assert.Equal(t, "id_alice", grant.GrantorID)

	// The grantee now sees the grain in their snapshot.
	assert.True(t, snapshotHasGrain(shellSnapshotFor(t, f.srv, f.carolCookie), "grain456"))

	// A non-owner non-admin is refused list, add and remove.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain456/grants", f.bobCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants",
		`{"grantee":"id_carol","permissions":[true]}`,
		f.bobCookie, f.bobCSRF,
	))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants/remove",
		`{"grantee":"id_carol"}`, f.bobCookie, f.bobCSRF,
	))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())

	// An unknown grantee is 404 and stores nothing.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants",
		`{"grantee":"id_ghost","permissions":[true]}`,
		f.aliceCookie, f.aliceCSRF,
	))
	assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "no such account")

	// Permission clamping happens at resolution: AddGrant stores the requested
	// bits exactly (M2-04 decision 4) and resolvePermissions clamps them to
	// the app's current permission count.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants",
		`{"grantee":"id_bob","permissions":[true,true,true],"note":"wide"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants",
		`{"grantee":"id_bob","permissions":[true,false],"note":"admin grant"}`,
		f.adminCookie, f.adminCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	tx, err := f.db.Begin()
	require.NoError(t, err)
	resolved, err := resolvePermissions(tx, "id_bob", "grain456", 2)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true}, resolved, "resolution clamps to the app's permission count")
	_ = tx.Rollback()

	// Removing a grant deletes only the caller's own row: Alice removing Bob
	// leaves the admin's grant in place.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants/remove",
		`{"grantee":"id_bob"}`, f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	tx, err = f.db.Begin()
	require.NoError(t, err)
	perms, err := tx.AccountGrainPermissions("id_bob", "grain456")
	require.NoError(t, err)
	assert.Equal(t, []bool{true, false}, perms, "the admin's grant must survive Alice's removal")
	require.NoError(t, tx.Commit())

	// Alice's repeated removal is idempotent and still leaves the admin row.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants/remove",
		`{"grantee":"id_bob"}`, f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain456/grants", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body = shellGrantsResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Grants, 2, "the admin's grant to Bob remains plus Carol's")
	var bobGrant *shellGrantDTO
	for i := range body.Grants {
		if body.Grants[i].AccountID == "id_bob" {
			bobGrant = &body.Grants[i]
		}
	}
	require.NotNil(t, bobGrant)
	assert.Equal(t, "id_root", bobGrant.GrantorID)

	// The admin removes their own grant: Bob now has no grant at all.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/grains/grain456/grants/remove",
		`{"grantee":"id_bob"}`, f.adminCookie, f.adminCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	tx, err = f.db.Begin()
	require.NoError(t, err)
	_, err = tx.AccountGrainPermissions("id_bob", "grain456")
	assert.ErrorIs(t, err, database.ErrNoGrant)
	_ = tx.Rollback()
}

// TestShellAccountsLookup covers M12-11 R1/R3: exact email reveals it, a
// prefix hides it for a non-admin, an admin sees it, the result cap is
// findAccountsLimit, an empty query returns [], and visitors are refused.
func TestShellAccountsLookup(t *testing.T) {
	f := newShellSharingFixture(t)

	get := func(cookie *http.Cookie, query string) *shellAccountsResponse {
		t.Helper()
		path := "/shell/api/accounts"
		if query != "" {
			path += "?query=" + url.QueryEscape(query)
		}
		rec := serveHTTP(t, f.srv, shellPanelGet(path, cookie))
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var body shellAccountsResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		return &body
	}

	// Non-admin prefix search: Carol matches, email is hidden.
	body := get(f.aliceCookie, "car")
	require.Len(t, body.Accounts, 1)
	assert.Equal(t, "id_carol", body.Accounts[0].ID)
	assert.Equal(t, "Carol", body.Accounts[0].DisplayName)
	assert.Equal(t, "carol", body.Accounts[0].Handle)
	assert.Empty(t, body.Accounts[0].Email)

	// Exact email search reveals it even to a non-admin.
	body = get(f.aliceCookie, "carol@example.com")
	require.Len(t, body.Accounts, 1)
	assert.Equal(t, "carol@example.com", body.Accounts[0].Email)

	// An admin prefix search reveals addresses.
	body = get(f.adminCookie, "car")
	require.Len(t, body.Accounts, 1)
	assert.Equal(t, "carol@example.com", body.Accounts[0].Email)

	// The cap is findAccountsLimit even when more accounts match.
	tx := beginTestTx(t, f.db)
	for i := 0; i < findAccountsLimit+2; i++ {
		addShellSharingAccount(
			t, tx,
			types.AccountID(fmt.Sprintf("id_zed%02d", i)),
			types.RoleUser,
			fmt.Sprintf("Zed %02d", i),
			fmt.Sprintf("zed%02d", i),
			"",
		)
	}
	require.NoError(t, tx.Commit())
	body = get(f.adminCookie, "zed")
	assert.Len(t, body.Accounts, findAccountsLimit)

	// Empty query returns an empty array without a lookup.
	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/accounts?query=%20", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"accounts":[]`)

	// Visitors are refused.
	_, guestCookie := guestIdentity(t, f.srv)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/accounts?query=car", guestCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
}

// TestShellRedeemShareLink covers M12-11 R1/R3: a valid link returns the grain
// DTO and attaches the keyring grant before returning, unknown/expired/revoked
// links answer 404 with the generic message, a guest may redeem, and the
// outside-collaboration policy answers 403 with log-in guidance for a guest.
func TestShellRedeemShareLink(t *testing.T) {
	f := newShellSharingFixture(t)

	token := mintTestToken(t, f.db, "grain456", []bool{true, false}, "read only")
	rec := serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/share-links/redeem",
		fmt.Sprintf(`{"sturdyRef":%q}`, token),
		f.bobCookie, f.bobCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var redeemed shellRedeemShareLinkResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &redeemed))
	assert.Equal(t, "grain456", redeemed.Grain.ID)
	assert.Equal(t, "Beta project", redeemed.Grain.Title)
	assert.Equal(t, "grain456", redeemed.Grain.Subdomain)
	assert.NotEmpty(t, redeemed.Grain.SessionToken)
	assert.True(t, redeemed.Grain.ViewInfoKnown)
	require.Len(t, redeemed.Grain.ViewInfo.Permissions, 2)
	assert.Equal(t, "read", redeemed.Grain.ViewInfo.Permissions[0].Name)

	// The keyring grant was attached and committed before the response.
	tx, err := f.db.Begin()
	require.NoError(t, err)
	perms, err := tx.AccountGrainPermissions("id_bob", "grain456")
	require.NoError(t, err)
	assert.Equal(t, []bool{true, false}, perms)
	_ = tx.Rollback()
	assert.True(t, snapshotHasGrain(shellSnapshotFor(t, f.srv, f.bobCookie), "grain456"),
		"the next grain snapshot must include the redeemed grain")

	// Unknown token: 404 with the generic message.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/share-links/redeem",
		`{"sturdyRef":"no-such-token"}`, f.bobCookie, f.bobCSRF,
	))
	assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), ErrSharingLinkInvalid.Error())

	// Empty sturdyRef is a validation error.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/share-links/redeem", `{"sturdyRef":""}`, f.bobCookie, f.bobCSRF,
	))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())

	// Expired link.
	tx, err = f.db.Begin()
	require.NoError(t, err)
	expired, err := tx.NewSharingToken(
		"grain456", []bool{true}, "expired", time.Now().Add(-time.Minute),
	)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/share-links/redeem",
		fmt.Sprintf(`{"sturdyRef":%q}`, expired), f.bobCookie, f.bobCSRF,
	))
	assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), ErrSharingLinkInvalid.Error())

	// Revoked link.
	revoked := mintTestToken(t, f.db, "grain456", []bool{true}, "to revoke")
	sum := sha256.Sum256([]byte(revoked))
	tx, err = f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.RevokeSharingToken(sum[:]))
	require.NoError(t, tx.Commit())
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/share-links/redeem",
		fmt.Sprintf(`{"sturdyRef":%q}`, revoked), f.bobCookie, f.bobCSRF,
	))
	assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), ErrSharingLinkInvalid.Error())

	// A guest identity may redeem a link.
	guestToken := mintTestToken(t, f.db, "grain456", []bool{true}, "guest link")
	_, guestCookie := guestIdentity(t, f.srv)
	guestCSRF := csrfFor(t, f.srv, guestCookie)
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/share-links/redeem",
		fmt.Sprintf(`{"sturdyRef":%q}`, guestToken),
		guestCookie, guestCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	redeemed = shellRedeemShareLinkResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &redeemed))
	assert.Equal(t, "grain456", redeemed.Grain.ID)
	assert.True(t, snapshotHasGrain(shellSnapshotFor(t, f.srv, guestCookie), "grain456"))

	// Outside-collaboration policy: an owner in an org that disallows sharing
	// outside blocks redemption. A guest gets the "log in to continue" message.
	tokenBeforePolicy := mintTestToken(t, f.db, "grain456", []bool{true}, "before policy")
	withTx(t, f.db, func(tx database.Tx) {
		require.NoError(t, tx.CreateOrg(database.Org{
			ID:        "org1",
			Name:      "Example Inc",
			Domain:    "example.com",
			CreatedAt: time.Now(),
		}))
		_, err := tx.SyncOrgMembership("id_alice", "alice@example.com", time.Now())
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	})
	setPolicy(t, f.db, "org1", true)
	_, guestEOFPolicy := guestIdentity(t, f.srv)
	guestPolicyCSRF := csrfFor(t, f.srv, guestEOFPolicy)
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/share-links/redeem",
		fmt.Sprintf(`{"sturdyRef":%q}`, tokenBeforePolicy),
		guestEOFPolicy, guestPolicyCSRF,
	))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "does not allow sharing outside Example Inc")
	assert.Contains(t, rec.Body.String(), "log in to continue")
}
