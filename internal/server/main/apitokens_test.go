package servermain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// apiTokenFixture seeds Alice owning grain123 with three app permissions
// cached in its ViewInfo, a credential and a live session.
type apiTokenFixture struct {
	srv    *server
	db     database.DB
	store  session.Store
	cookie *http.Cookie
}

func newAPITokenFixture(t *testing.T) *apiTokenFixture {
	t.Helper()
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	cookie := addLiveSession(t, srv, store, cred)
	cacheAPITokenViewInfo(t, db, "grain123", "read", "write", "admin")
	return &apiTokenFixture{srv: srv, db: db, store: store, cookie: cookie}
}

// cacheAPITokenViewInfo stores the app's permission list on the grain, the
// cache getWebSession/SessionContext uses to size permission sets (M0-02).
func cacheAPITokenViewInfo(t *testing.T, db database.DB, grainID types.GrainID, names ...string) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	perms, err := viewInfo.NewPermissions(int32(len(names)))
	require.NoError(t, err)
	for i, name := range names {
		require.NoError(t, perms.At(i).SetName(name))
	}
	require.NoError(t, tx.SetGrainViewInfo(string(grainID), viewInfo))
	require.NoError(t, tx.Commit())
}

// addAPITokenSession creates an account with the given role and, when grant
// is non-nil, a keyring grant on grain123, then returns a live session cookie.
func addAPITokenSession(
	t *testing.T,
	f *apiTokenFixture,
	id types.AccountID,
	role types.Role,
	grant []bool,
) *http.Cookie {
	t.Helper()
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      id,
		Role:    role,
		Profile: testProfile(t),
	}))
	cred := addTestCredential(t, tx, id)
	if grant != nil {
		require.NoError(t, tx.AccountKeyring(id).AttachGrain("grain123", grant))
	}
	require.NoError(t, tx.Commit())
	return addLiveSession(t, f.srv, f.store, cred)
}

// apiTokenRequest sends a same-origin request against the server, encoding
// body as JSON when non-nil.
func apiTokenRequest(
	t *testing.T,
	srv *server,
	method, path string,
	cookie *http.Cookie,
	body any,
) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "http://example.com"+path, reader)
	req.Host = "example.com"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func createAPIToken(
	t *testing.T,
	f *apiTokenFixture,
	cookie *http.Cookie,
	body map[string]any,
) apiTokenCreateResponse {
	t.Helper()
	rec := apiTokenRequest(t, f.srv, http.MethodPost, "/account/api-tokens", cookie, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var created apiTokenCreateResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	return created
}

func apiTokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func apiTokenRow(t *testing.T, db database.DB, hash []byte) database.APIToken {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	tok, err := tx.APITokenByHash(hash)
	require.NoError(t, err)
	return tok
}

func listAPITokens(t *testing.T, f *apiTokenFixture, cookie *http.Cookie) ([]apiTokenJSON, string) {
	t.Helper()
	rec := apiTokenRequest(t, f.srv, http.MethodGet, "/account/api-tokens", cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var payload struct {
		Tokens []apiTokenJSON `json:"tokens"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	return payload.Tokens, rec.Body.String()
}

// TestCreateTokenShowsOnceAndStoresHash covers R3: the create response is the
// only place the plaintext token appears, and the database stores only its
// sha256.
func TestCreateTokenShowsOnceAndStoresHash(t *testing.T) {
	f := newAPITokenFixture(t)
	created := createAPIToken(t, f, f.cookie, map[string]any{
		"label":       "ci deploy",
		"grainId":     "grain123",
		"permissions": []bool{true, false, true},
		"delivery":    "host",
	})

	require.NotEmpty(t, created.Token)
	assert.Len(t, created.Token, 43, "a 32-byte base64url token")
	assert.Equal(t, created.Token, strings.Map(func(r rune) rune {
		if r == '+' || r == '/' || r == '=' || r == ' ' || r == '\n' {
			return -1
		}
		return r
	}, created.Token), "token must be URL-safe base64")

	sum := sha256.Sum256([]byte(created.Token))
	assert.Equal(t, hex.EncodeToString(sum[:]), created.ID)
	assert.Equal(t, hex.EncodeToString(sum[:])[:12], created.HashPrefix)
	assert.Equal(t, "ci deploy", created.Label)
	assert.Equal(t, "grain123", created.GrainID)
	assert.Equal(t, "Test grain", created.GrainTitle)
	assert.False(t, created.AccountWide)
	assert.Equal(t, "host", created.Delivery)
	assert.Equal(t, []bool{true, false, true}, created.Permissions)
	assert.NotNil(t, created.CreatedAt)

	tok := apiTokenRow(t, f.db, sum[:])
	assert.Equal(t, sum[:], tok.TokenHash, "the stored key is the raw sha256")
	assert.NotEqual(t, created.Token, string(tok.TokenHash), "the plaintext token is never stored")
	assert.Equal(t, types.AccountID("id_alice"), tok.AccountID)
	assert.Equal(t, types.GrainID("grain123"), tok.GrainID)
	assert.Equal(t, "ci deploy", tok.Label)
	assert.Equal(t, []bool{true, false, true}, tok.Permissions)
	assert.Equal(t, "host", tok.Delivery)
	assert.False(t, tok.Revoked())
	assert.False(t, tok.Expired(time.Now()))
	assert.Nil(t, tok.ExpiresAt)
	assert.Nil(t, tok.LastUsedAt)

	// Listed on the page, but never with the token itself.
	tokens, raw := listAPITokens(t, f, f.cookie)
	require.Len(t, tokens, 1)
	assert.Equal(t, created.ID, tokens[0].ID)
	assert.Equal(t, created.HashPrefix, tokens[0].HashPrefix)
	assert.NotContains(t, raw, created.Token, "the plaintext token must never be listed")
	assert.NotContains(t, raw, `"token"`, "the list response has no token field")
}

// TestCreateTokenClampsPermissions covers M6-03a R6: the stored set is the
// intersection of the requested set with the creator's live permissions, and
// truncated to the app's current permission list.
func TestCreateTokenClampsPermissions(t *testing.T) {
	f := newAPITokenFixture(t)
	bobCookie := addAPITokenSession(t, f, "id_bob", types.RoleUser, []bool{true, false, false})

	// Bob holds only read; asking for everything stores only what he holds.
	bobToken := createAPIToken(t, f, bobCookie, map[string]any{
		"label":       "bob token",
		"grainId":     "grain123",
		"permissions": []bool{true, true, true},
		"delivery":    "host",
	})
	bobRow := apiTokenRow(t, f.db, apiTokenHash(bobToken.Token))
	assert.Equal(t, []bool{true, false, false}, bobRow.Permissions)
	assert.Equal(t, types.AccountID("id_bob"), bobRow.AccountID)

	// The owner holds every permission, but a request wider than the app's
	// permission list is clamped to that list's width.
	aliceToken := createAPIToken(t, f, f.cookie, map[string]any{
		"label":       "alice token",
		"grainId":     "grain123",
		"permissions": []bool{true, true, true, true, true},
		"delivery":    "host",
	})
	aliceRow := apiTokenRow(t, f.db, apiTokenHash(aliceToken.Token))
	assert.Equal(t, []bool{true, true, true}, aliceRow.Permissions)

	// A request that omits trailing permissions leaves them false.
	shortToken := createAPIToken(t, f, f.cookie, map[string]any{
		"label":       "short",
		"grainId":     "grain123",
		"permissions": []bool{true},
		"delivery":    "host",
	})
	shortRow := apiTokenRow(t, f.db, apiTokenHash(shortToken.Token))
	assert.Equal(t, []bool{true, false, false}, shortRow.Permissions)
}

// TestRevokeToken covers revocation: only the owner may revoke, revocation is
// one-way and idempotent, and a revoked token disappears from the list.
func TestRevokeToken(t *testing.T) {
	f := newAPITokenFixture(t)
	created := createAPIToken(t, f, f.cookie, map[string]any{
		"label":       "revoke me",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	bobCookie := addAPITokenSession(t, f, "id_bob", types.RoleUser, nil)
	otherRec := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/"+created.ID+"/revoke", bobCookie, nil)
	assert.Equal(t, http.StatusNotFound, otherRec.Code, "another account's token is 404")
	assert.False(t, apiTokenRow(t, f.db, apiTokenHash(created.Token)).Revoked())

	rec := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/"+created.ID+"/revoke", f.cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	row := apiTokenRow(t, f.db, apiTokenHash(created.Token))
	assert.True(t, row.Revoked())
	require.NotNil(t, row.RevokedAt)

	tokens, _ := listAPITokens(t, f, f.cookie)
	assert.Empty(t, tokens, "a revoked token is no longer listed")

	again := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/"+created.ID+"/revoke", f.cookie, nil)
	assert.Equal(t, http.StatusNotFound, again.Code, "a second revoke is 404")

	bad := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/not-a-hash/revoke", f.cookie, nil)
	assert.Equal(t, http.StatusBadRequest, bad.Code)
	unknown := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/"+strings.Repeat("00", 32)+"/revoke", f.cookie, nil)
	assert.Equal(t, http.StatusNotFound, unknown.Code)
}

// TestListTokensOmitsToken covers R2's list shape: hash prefix, label, grain,
// last used, delivery, expiry; never the token itself.
func TestListTokensOmitsToken(t *testing.T) {
	f := newAPITokenFixture(t)
	grainTok := createAPIToken(t, f, f.cookie, map[string]any{
		"label":         "grain token",
		"grainId":       "grain123",
		"permissions":   []bool{true, true, false},
		"delivery":      "host",
		"expiresInDays": 30,
	})
	wideTok := createAPIToken(t, f, f.cookie, map[string]any{
		"label":    "account token",
		"delivery": "bearer",
	})

	tokens, raw := listAPITokens(t, f, f.cookie)
	require.Len(t, tokens, 2)
	assert.NotContains(t, raw, grainTok.Token)
	assert.NotContains(t, raw, wideTok.Token)
	assert.NotContains(t, raw, `"token"`)
	for _, field := range []string{`"hashPrefix"`, `"label"`, `"grainId"`, `"lastUsedAt"`} {
		assert.Contains(t, raw, field)
	}

	byLabel := map[string]apiTokenJSON{}
	for _, tok := range tokens {
		byLabel[tok.Label] = tok
		assert.Len(t, tok.HashPrefix, 12)
		assert.Equal(t, tok.HashPrefix, tok.ID[:12])
		assert.Nil(t, tok.LastUsedAt, "a new token has never been used")
	}
	gt := byLabel["grain token"]
	assert.Equal(t, "grain123", gt.GrainID)
	assert.Equal(t, "Test grain", gt.GrainTitle)
	assert.False(t, gt.AccountWide)
	assert.Equal(t, "host", gt.Delivery)
	assert.NotNil(t, gt.ExpiresAt)
	assert.Equal(t, []bool{true, true, false}, gt.Permissions)

	wt := byLabel["account token"]
	assert.Equal(t, "", wt.GrainID)
	assert.Equal(t, "", wt.GrainTitle)
	assert.True(t, wt.AccountWide)
	assert.Equal(t, "bearer", wt.Delivery)
	assert.Nil(t, wt.ExpiresAt)
	assert.Empty(t, wt.Permissions)
}

// TestTokenCreationAudited covers R5: create and revoke each write one audit
// row, and the row never carries the plaintext token.
func TestTokenCreationAudited(t *testing.T) {
	f := newAPITokenFixture(t)
	created := createAPIToken(t, f, f.cookie, map[string]any{
		"label":         "audit me",
		"grainId":       "grain123",
		"permissions":   []bool{true, false, true},
		"delivery":      "bearer",
		"expiresInDays": 7,
	})

	auditRows := func() []database.AuditEntry {
		tx, err := f.db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		rows, err := tx.ListAudit(10)
		require.NoError(t, err)
		return rows
	}

	rows := auditRows()
	require.NotEmpty(t, rows)
	row := rows[0]
	assert.Equal(t, auditActionAPITokenCreate, row.Action)
	assert.Equal(t, types.AccountID("id_alice"), row.Actor)
	assert.Equal(t, created.ID, row.Target)
	assert.Contains(t, row.Detail, "label=audit me")
	assert.Contains(t, row.Detail, "delivery=bearer")
	assert.Contains(t, row.Detail, "scope=grain:grain123")
	assert.Contains(t, row.Detail, "expires=7d")
	assert.NotContains(t, row.Detail, created.Token)
	assert.NotEqual(t, created.Token, row.Target)

	rec := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/"+created.ID+"/revoke", f.cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rows = auditRows()
	require.NotEmpty(t, rows)
	revokeRow := rows[0]
	assert.Equal(t, auditActionAPITokenRevoke, revokeRow.Action)
	assert.Equal(t, created.ID, revokeRow.Target)
	assert.Equal(t, types.AccountID("id_alice"), revokeRow.Actor)
}

// TestAccountWideVsGrainScoped covers the two scopes: a grain token stores
// the grain and its permission set, while an account-wide token stores NULL
// grain and an empty permission set (live permissions are re-checked per
// grain in M6-03b).
func TestAccountWideVsGrainScoped(t *testing.T) {
	f := newAPITokenFixture(t)

	wide := createAPIToken(t, f, f.cookie, map[string]any{
		"label":    "wide",
		"delivery": "bearer",
	})
	assert.True(t, wide.AccountWide)
	assert.Equal(t, "", wide.GrainID)
	assert.Empty(t, wide.Permissions)
	wideRow := apiTokenRow(t, f.db, apiTokenHash(wide.Token))
	assert.Equal(t, types.GrainID(""), wideRow.GrainID)
	assert.Empty(t, wideRow.Permissions)

	// A fixed permission selection on an account-wide token is refused.
	rec := apiTokenRequest(t, f.srv, http.MethodPost, "/account/api-tokens", f.cookie, map[string]any{
		"label":       "wide with perms",
		"permissions": []bool{true},
	})
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	narrow := createAPIToken(t, f, f.cookie, map[string]any{
		"label":       "narrow",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	assert.False(t, narrow.AccountWide)
	assert.Equal(t, "grain123", narrow.GrainID)
	narrowRow := apiTokenRow(t, f.db, apiTokenHash(narrow.Token))
	assert.Equal(t, types.GrainID("grain123"), narrowRow.GrainID)
	assert.Equal(t, []bool{true, false, false}, narrowRow.Permissions)

	tokens, _ := listAPITokens(t, f, f.cookie)
	require.Len(t, tokens, 2)
	scopes := map[string]bool{}
	for _, tok := range tokens {
		scopes[tok.Label] = tok.AccountWide
	}
	assert.True(t, scopes["wide"])
	assert.False(t, scopes["narrow"])
}

// TestAPITokenCreateRequiresUserRole covers the role gate: a visitor account
// cannot mint a bearer credential (same rule as sharing links, M2-05 R6).
func TestAPITokenCreateRequiresUserRole(t *testing.T) {
	f := newAPITokenFixture(t)
	visitorCookie := addAPITokenSession(t, f, "id_visitor", types.RoleVisitor, []bool{true, true, true})

	rec := apiTokenRequest(t, f.srv, http.MethodPost, "/account/api-tokens", visitorCookie, map[string]any{
		"label":    "visitor token",
		"grainId":  "grain123",
		"delivery": "host",
	})
	assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "visitor")

	// Listing own tokens and logging out still require a live session.
	noSession := apiTokenRequest(t, f.srv, http.MethodPost, "/account/api-tokens", nil, map[string]any{
		"label": "anonymous",
	})
	assert.Equal(t, http.StatusUnauthorized, noSession.Code)
	noList := apiTokenRequest(t, f.srv, http.MethodGet, "/account/api-tokens", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, noList.Code)
}

// TestAPITokenCreateValidation covers the refusals: bad input, a missing or
// trashed grain, a grain whose permission list is not known yet, and an
// account with no access to the grain.
func TestAPITokenCreateValidation(t *testing.T) {
	f := newAPITokenFixture(t)

	// Add a second grain with no cached ViewInfo and a second account with
	// no access to grain123.
	tx, err := f.db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain456", "id_alice")
	require.NoError(t, tx.Commit())
	noAccessCookie := addAPITokenSession(t, f, "id_bob", types.RoleUser, nil)

	cases := []struct {
		name   string
		cookie *http.Cookie
		body   map[string]any
		status int
		msg    string
	}{
		{"missing label", f.cookie, map[string]any{"grainId": "grain123"}, http.StatusBadRequest, "label is required"},
		{"long label", f.cookie, map[string]any{"label": strings.Repeat("x", 81)}, http.StatusBadRequest, "label is too long"},
		{"bad delivery", f.cookie, map[string]any{"label": "x", "delivery": "both"}, http.StatusBadRequest, "delivery must be"},
		{"negative expiry", f.cookie, map[string]any{"label": "x", "expiresInDays": -1}, http.StatusBadRequest, "expiresInDays"},
		{"huge expiry", f.cookie, map[string]any{"label": "x", "expiresInDays": 3651}, http.StatusBadRequest, "expiresInDays"},
		{"missing grain", f.cookie, map[string]any{"label": "x", "grainId": "grain404"}, http.StatusNotFound, "no such grain"},
		{"unknown permissions", f.cookie, map[string]any{"label": "x", "grainId": "grain456"}, http.StatusConflict, "open the grain once"},
		{"no access", noAccessCookie, map[string]any{"label": "x", "grainId": "grain123"}, http.StatusForbidden, "do not have access"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := apiTokenRequest(t, f.srv, http.MethodPost, "/account/api-tokens", tc.cookie, tc.body)
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tc.msg)
		})
	}

	// A trashed grain cannot get a new token.
	tx, err = f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())
	rec := apiTokenRequest(t, f.srv, http.MethodPost, "/account/api-tokens", f.cookie, map[string]any{
		"label":   "trashed",
		"grainId": "grain123",
	})
	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}
