package servermain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// shellBootstrapRequest builds a GET /shell/api/bootstrap request from addr.
func shellBootstrapRequest(addr string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://example.com/shell/api/bootstrap", nil)
	req.Host = "example.com"
	if addr != "" {
		req.RemoteAddr = addr
	}
	return req
}

// decodeBootstrap reads the bootstrap JSON response body.
func decodeBootstrap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), "body: %s", rec.Body.String())
	return out
}

// testAccountCount returns how many accounts the database holds.
func testAccountCount(t *testing.T, db database.DB) int {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, total, err := tx.ListAccounts("", 0, 0)
	require.NoError(t, err)
	return total
}

// sessionCookieFrom returns the user-session Set-Cookie named name, if any.
func sessionCookieFrom(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// TestShellBootstrapGuestMintsSession covers R1/R4: a request without a cookie
// gets a guest identity (visitor role, anonymous credential), a CSRF token and
// a 30-day session cookie; replaying that cookie reuses the same guest without
// minting a second account.
func TestShellBootstrapGuestMintsSession(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555"))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	body := decodeBootstrap(t, rec)
	assert.Equal(t, true, body["isAnonymous"])
	assert.Equal(t, false, body["hasUser"])
	assert.Equal(t, false, body["isAdmin"])
	csrf, _ := body["csrf"].(string)
	assert.NotEmpty(t, csrf)

	guestCookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
	require.NotNil(t, guestCookie, "a guest identity must set the session cookie")
	assert.Equal(t, anonymousSessionMaxAge, guestCookie.MaxAge)
	assert.NotEmpty(t, guestCookie.Value)

	require.Equal(t, 1, testAccountCount(t, db))

	// The second request presents the guest cookie and must not mint again.
	second := shellBootstrapRequest("192.0.2.10:5555")
	second.AddCookie(guestCookie)
	rec2 := serveHTTP(t, srv, second)
	require.Equal(t, http.StatusOK, rec2.Code)
	assert.Empty(t, rec2.Result().Cookies(), "a live guest session must not mint or clear a cookie")
	body2 := decodeBootstrap(t, rec2)
	assert.Equal(t, true, body2["isAnonymous"])
	assert.Equal(t, false, body2["hasUser"])
	assert.Equal(t, csrf, body2["csrf"], "the per-session CSRF token is stable")
	assert.Equal(t, 1, testAccountCount(t, db), "reused guest must not create a second account")
}

// TestShellBootstrapLiveSession covers R1/R4: a logged-in session returns its
// role facts and writes no cookie; admin is reported separately from user.
func TestShellBootstrapLiveSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		role     types.Role
		wantUser bool
		wantAdm  bool
	}{
		{name: "user", role: types.RoleUser, wantUser: true, wantAdm: false},
		{name: "admin", role: types.RoleAdmin, wantUser: true, wantAdm: true},
		{name: "visitor", role: types.RoleVisitor, wantUser: false, wantAdm: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			addNamedAccount(t, db, "id_alice", tc.role, "Alice", "alice")
			srv, store := newTestServer(t, db)
			t.Cleanup(srv.Release)
			cookie := addLiveSession(t, srv, store, devCred("alice"))

			req := shellBootstrapRequest("192.0.2.10:5555")
			req.AddCookie(cookie)
			rec := serveHTTP(t, srv, req)
			require.Equal(t, http.StatusOK, rec.Code)

			body := decodeBootstrap(t, rec)
			assert.Equal(t, tc.wantUser, body["hasUser"])
			assert.Equal(t, tc.wantAdm, body["isAdmin"])
			assert.Equal(t, false, body["isAnonymous"])
			assert.NotEmpty(t, body["csrf"])
			assert.Empty(t, rec.Result().Cookies(), "a live login must not write or clear cookies")
		})
	}
}

// TestShellBootstrapRejectedCookieCleared covers R1/R4: a cookie whose session
// row is unknown is expired and the caller falls back to a fresh guest
// identity, mirroring /_capnp-api.
func TestShellBootstrapRejectedCookieCleared(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	stale := session.UserSession{
		SessionID:  session.GenSessionID(),
		Credential: devCred("ghost"),
	}
	token, err := stale.Seal(store)
	require.NoError(t, err)

	req := shellBootstrapRequest("192.0.2.10:5555")
	req.AddCookie(&http.Cookie{Name: stale.CookieName(), Value: token, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: true})
	rec := serveHTTP(t, srv, req)
	require.Equal(t, http.StatusOK, rec.Code)

	body := decodeBootstrap(t, rec)
	assert.Equal(t, true, body["isAnonymous"])
	assert.Equal(t, false, body["hasUser"])
	assert.NotEmpty(t, body["csrf"])

	var cleared, minted bool
	for _, c := range rec.Result().Cookies() {
		if c.Name != stale.CookieName() {
			continue
		}
		if c.Value == "" && c.MaxAge < 0 {
			cleared = true
		}
		if c.Value != "" && c.MaxAge == anonymousSessionMaxAge {
			minted = true
		}
	}
	assert.True(t, cleared, "a rejected cookie must be expired")
	assert.True(t, minted, "the caller must fall back to a minted guest session")
	assert.Equal(t, 1, testAccountCount(t, db))
}

// TestShellBootstrapRateLimited covers R1/R4: with the guest limiter exhausted
// for the test IP, bootstrap answers 429 JSON and creates no account.
func TestShellBootstrapRateLimited(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	now := time.Now()
	srv.anonLimiter.SetClock(func() time.Time { return now })

	for i := 0; i < anonymousAccountLimit; i++ {
		rec := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555"))
		require.NotEqual(t, http.StatusTooManyRequests, rec.Code)
	}
	require.Equal(t, anonymousAccountLimit, testAccountCount(t, db))

	rec := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555"))
	assertJSONError(t, rec, http.StatusTooManyRequests)
	assert.Empty(t, rec.Result().Cookies(), "a refused bootstrap must not set a cookie")
	assert.Equal(t, anonymousAccountLimit, testAccountCount(t, db),
		"a rate-limited bootstrap must not create an account")
}

// guardedShellTestEndpoint is a minimal bridge endpoint: session guard, then
// CSRF guard on mutations, then a JSON success body.
func guardedShellTestEndpoint(s *server) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		sess, _, ok := s.requireShellSession(w, req)
		if !ok {
			return
		}
		if !s.requireShellCSRF(w, req, sess) {
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// TestShellRequireSessionRejectsMissingSession covers R1/R4: a bridge
// endpoint with no cookie answers 401 JSON and never mints a guest; a rejected
// cookie is cleared and also answers 401.
func TestShellRequireSessionRejectsMissingSession(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	handler := guardedShellTestEndpoint(srv)

	req := httptest.NewRequest(http.MethodPost, "http://example.com/shell/api/test", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)
	assertJSONError(t, rec, http.StatusUnauthorized)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "authentication required", body["error"])
	assert.Equal(t, 0, testAccountCount(t, db), "a guarded endpoint must never mint a guest")

	// A cookie whose session row is unknown is rejected and cleared.
	stale := session.UserSession{
		SessionID:  session.GenSessionID(),
		Credential: devCred("ghost"),
	}
	token, err := stale.Seal(store)
	require.NoError(t, err)
	req = httptest.NewRequest(http.MethodPost, "http://example.com/shell/api/test", nil)
	req.AddCookie(&http.Cookie{Name: stale.CookieName(), Value: token, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: true})
	rec = httptest.NewRecorder()
	handler(rec, req)
	assertJSONError(t, rec, http.StatusUnauthorized)
	cookie := sessionCookieFrom(rec, stale.CookieName())
	require.NotNil(t, cookie, "a rejected cookie must be cleared")
	assert.Empty(t, cookie.Value)
	assert.Less(t, cookie.MaxAge, 0)
}

// TestShellMutationRequiresCSRF covers R1/R4: POST needs X-Tempest-CSRF equal
// to the bootstrap token; GET passes without it; a guest session is accepted
// as a live session.
func TestShellMutationRequiresCSRF(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	handler := guardedShellTestEndpoint(srv)

	cookie := addLiveSession(t, srv, store, devCred("alice"))
	boot := shellBootstrapRequest("192.0.2.10:5555")
	boot.AddCookie(cookie)
	bootRec := serveHTTP(t, srv, boot)
	require.Equal(t, http.StatusOK, bootRec.Code)
	csrf, _ := decodeBootstrap(t, bootRec)["csrf"].(string)
	require.NotEmpty(t, csrf)

	post := func(header string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://example.com/shell/api/test", nil)
		req.AddCookie(cookie)
		if header != "" {
			req.Header.Set("X-Tempest-CSRF", header)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	assertJSONError(t, post(""), http.StatusForbidden)
	assertJSONError(t, post("wrong-token"), http.StatusForbidden)

	okRec := post(csrf)
	require.Equal(t, http.StatusOK, okRec.Code)
	var okBody map[string]any
	require.NoError(t, json.Unmarshal(okRec.Body.Bytes(), &okBody))
	assert.Equal(t, true, okBody["ok"])

	// GET is read-only and needs no CSRF header.
	getReq := httptest.NewRequest(http.MethodGet, "http://example.com/shell/api/test", nil)
	getReq.AddCookie(cookie)
	getRec := httptest.NewRecorder()
	handler(getRec, getReq)
	assert.Equal(t, http.StatusOK, getRec.Code)

	// A guest session is a live session: it passes the guard with its token.
	guestBoot := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.11:5555"))
	require.Equal(t, http.StatusOK, guestBoot.Code)
	guestCookie := sessionCookieFrom(guestBoot, (session.UserSession{}).CookieName())
	require.NotNil(t, guestCookie)
	guestCSRF, _ := decodeBootstrap(t, guestBoot)["csrf"].(string)

	guestReq := httptest.NewRequest(http.MethodPost, "http://example.com/shell/api/test", nil)
	guestReq.AddCookie(guestCookie)
	guestReq.Header.Set("X-Tempest-CSRF", guestCSRF)
	guestRec := httptest.NewRecorder()
	handler(guestRec, guestReq)
	assert.Equal(t, http.StatusOK, guestRec.Code)
}

// TestShellBridgeErrorShape covers R4: every bridge failure is JSON with an
// "error" string, no-store, and no HTML.
func TestShellBridgeErrorShape(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	handler := guardedShellTestEndpoint(srv)

	// Unexpected Origin on bootstrap.
	badOrigin := shellBootstrapRequest("192.0.2.10:5555")
	badOrigin.Header.Set("Origin", "http://evil.example")
	assertJSONError(t, serveHTTP(t, srv, badOrigin), http.StatusForbidden)

	// Unauthenticated guarded endpoint.
	req := httptest.NewRequest(http.MethodPost, "http://example.com/shell/api/test", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)
	assertJSONError(t, rec, http.StatusUnauthorized)

	// Missing CSRF on a live session.
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	req = httptest.NewRequest(http.MethodPost, "http://example.com/shell/api/test", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	handler(rec, req)
	assertJSONError(t, rec, http.StatusForbidden)

	// Rate-limited bootstrap.
	now := time.Now()
	srv.anonLimiter.SetClock(func() time.Time { return now })
	for i := 0; i < anonymousAccountLimit; i++ {
		serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555"))
	}
	assertJSONError(t, serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555")),
		http.StatusTooManyRequests)
}

// TestShellBridgeRoutesGuarded walks every registered /shell/api/ route and
// checks the wrapper applies the shared guards: every route except bootstrap
// rejects an unauthenticated request with 401, and every mutating route
// rejects a live session without the CSRF header with 403.
func TestShellBridgeRoutesGuarded(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))

	r := mux.NewRouter()
	srv.registerShellBridge(r)
	repl := strings.NewReplacer("{locale}", "en", "{id}", "grain1", "{token}", "token1")

	routes := 0
	err := r.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tmpl, err := route.GetPathTemplate()
		if err != nil {
			return err
		}
		methods, err := route.GetMethods()
		require.NoError(t, err)
		require.Len(t, methods, 1)
		method := methods[0]
		path := repl.Replace(tmpl)
		routes++
		if path == "/shell/api/bootstrap" {
			return nil
		}

		req := httptest.NewRequest(method, "http://example.com"+path, nil)
		req.Host = "example.com"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		assertJSONError(t, rec, http.StatusUnauthorized)

		if method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
			req = httptest.NewRequest(method, "http://example.com"+path, strings.NewReader("{}"))
			req.Host = "example.com"
			req.AddCookie(cookie)
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			assertJSONError(t, rec, http.StatusForbidden)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Greater(t, routes, 30, "expected all shell bridge routes to be registered")
}

// TestShellBridgeDefaultBodyCap checks the wrapper's 64 KiB body limit stops
// an oversized JSON request before the handler parses it.
func TestShellBridgeDefaultBodyCap(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	csrf := csrfFor(t, srv, cookie)

	big := `{"address":"` + strings.Repeat("a", 64<<10) + `"}`
	req := httptest.NewRequest(http.MethodPost, "http://example.com/shell/api/login/email",
		strings.NewReader(big))
	req.Host = "example.com"
	req.Header.Set("X-Tempest-CSRF", csrf)
	req.AddCookie(cookie)
	rec := serveHTTP(t, srv, req)
	assertJSONError(t, rec, http.StatusBadRequest)
	assert.Contains(t, rec.Body.String(), "invalid request body")
}

// assertJSONError checks the bridge's error contract.
func assertJSONError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) {
	t.Helper()
	assert.Equal(t, wantStatus, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	raw := rec.Body.String()
	assert.False(t, strings.Contains(raw, "<html"), "error body must not be HTML: %s", raw)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "error body must be JSON: %s", raw)
	msg, ok := body["error"].(string)
	assert.True(t, ok && msg != "", "error body must carry an error string: %s", raw)
}
