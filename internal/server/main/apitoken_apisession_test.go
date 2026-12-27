package servermain

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apisession "zenhack.net/go/tempest/capnp/api-session"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// tokenHostRequestFrom is tokenHostRequest with control over the peer address
// and the exact request target (including a query string).
func tokenHostRequestFrom(
	t *testing.T,
	srv *server,
	method, token, target, remoteAddr string,
	headers map[string]string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Host = apiTokenHostFor(token)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
		req.Header.Set("Content-Length", "0")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func basicAuthHeader(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func apiTokenDeniedRows(t *testing.T, db database.DB) []database.AuditEntry {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.ListAudit(1000)
	require.NoError(t, err)
	var out []database.AuditEntry
	for _, row := range rows {
		if row.Action == auditActionAPITokenDenied {
			out = append(out, row)
		}
	}
	return out
}

// TestAPITokenOpensApiSessionType covers Q1=A: an API token request asks the
// app for the ApiSession session type with an ApiSession.Params struct.
func TestAPITokenOpensApiSessionType(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "api session",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "hello from app", rec.Body.String())
	assert.Equal(t, uint64(apisession.ApiSession_TypeID), f.view.gotSessionType)
	assert.Empty(t, f.view.gotRemoteAddr, "no address is passed without opt-in")
}

// TestAPITokenPassesRemoteAddressWhenRequested covers the address passthrough
// form: X-Sandstorm-Passthrough: address passes the real peer address in
// ApiSession.Params.remoteAddress, never a client-supplied header.
func TestAPITokenPassesRemoteAddressWhenRequested(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "api session address",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequestFrom(t, f.srv, http.MethodGet, created.Token, "/hello",
		"203.0.113.9:4321", map[string]string{
			"X-Sandstorm-Passthrough": "address",
			"X-Forwarded-For":         "198.51.100.7",
		})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "203.0.113.9", f.view.gotRemoteAddr,
		"the peer address must be passed, never X-Forwarded-For")

	// Without the opt-in header no address is passed (and the session cache
	// key differs, so this opens a separate session).
	rec = tokenHostRequestFrom(t, f.srv, http.MethodGet, created.Token, "/hello",
		"203.0.113.9:4321", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Empty(t, f.view.gotRemoteAddr)

	// IPv6 peers round-trip through the schema's big-endian layout.
	rec = tokenHostRequestFrom(t, f.srv, http.MethodGet, created.Token, "/hello",
		"[2001:db8::1]:443", map[string]string{"X-Sandstorm-Passthrough": "address"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "2001:db8::1", f.view.gotRemoteAddr)
}

// TestApiSessionFallsBackToWebSession covers an app that does not implement
// the ApiSession session type: the server retries once with WebSession and
// Sandstorm's fake base path.
func TestApiSessionFallsBackToWebSession(t *testing.T) {
	f := newAPITokenServeFixture(t)
	f.view.apiSessionErr = capnp.Unimplemented("unsupported session type")
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "api session fallback",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "hello from app", rec.Body.String())
	assert.Equal(t, 2, f.view.newSessionCalls,
		"one ApiSession attempt plus one WebSession retry")
	assert.Equal(t, uint64(websession.WebSession_TypeID), f.view.gotSessionType)
	assert.Equal(t, "https://sandbox", f.view.gotBasePath)
}

// TestApiSessionFallsBackOnAppRefusal covers a real sandstorm-http-bridge
// without apiPath: it refuses the ApiSession session type with a plain
// failure, and the server still retries WebSession like Sandstorm's gateway.
func TestApiSessionFallsBackOnAppRefusal(t *testing.T) {
	f := newAPITokenServeFixture(t)
	f.view.apiSessionErr = errors.New("Unsupported session type.")
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "api session refusal",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "hello from app", rec.Body.String())
	assert.Equal(t, 2, f.view.newSessionCalls)
	assert.Equal(t, uint64(websession.WebSession_TypeID), f.view.gotSessionType)
	assert.Equal(t, "https://sandbox", f.view.gotBasePath)
}

// TestAPITokenLegacyAuthDisabledByDefault covers R4: legacy WebKey delivery
// forms are refused unless API_TOKEN_LEGACY_AUTH is on.
func TestAPITokenLegacyAuthDisabledByDefault(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "legacy off",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello",
		map[string]string{"Authorization": basicAuthHeader("user", created.Token)})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = tokenHostRequest(t, f.srv, http.MethodGet, created.Token,
		"/.sandstorm-token/"+created.Token+"/hello", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, 0, f.view.newSessionCalls, "no app session may be opened")
}

// TestLegacyBasicTokenAuth covers HTTP Basic with the token as the password.
func TestLegacyBasicTokenAuth(t *testing.T) {
	t.Setenv("API_TOKEN_LEGACY_AUTH", "true")
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "legacy basic",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello",
		map[string]string{"Authorization": basicAuthHeader("alice", created.Token)})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "hello from app", rec.Body.String())
	assert.Equal(t, []bool{true, false, false}, f.view.gotPermissions)

	rec = tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello",
		map[string]string{"Authorization": basicAuthHeader("alice", "wrong-token")})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello",
		map[string]string{"Authorization": "Basic !!!not-base64!!!"})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// An empty password is refused (the bare 403 replaces upstream's 401).
	rec = tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello",
		map[string]string{"Authorization": basicAuthHeader("alice", "")})
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestLegacyPathTokenAuth covers the /.sandstorm-token/<token>/<path> prefix:
// the prefix is stripped before the app sees the request and the query string
// is preserved. The token must match the host label.
func TestLegacyPathTokenAuth(t *testing.T) {
	t.Setenv("API_TOKEN_LEGACY_AUTH", "true")
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "legacy path",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	other := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "other legacy path",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequestFrom(t, f.srv, http.MethodGet, created.Token,
		"/.sandstorm-token/"+created.Token+"/hello?x=1", "", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	f.ws.mu.Lock()
	gotPath := f.ws.gotPath
	f.ws.mu.Unlock()
	assert.Equal(t, "hello?x=1", gotPath)

	// A path token that does not match the host label is refused, even when
	// it names another valid token of the same account.
	rec = tokenHostRequestFrom(t, f.srv, http.MethodGet, created.Token,
		"/.sandstorm-token/"+other.Token+"/hello", "", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// The capnp websocket stays unreachable after the prefix is stripped.
	rec = tokenHostRequestFrom(t, f.srv, http.MethodGet, created.Token,
		"/.sandstorm-token/"+created.Token+"/_capnp-api", "", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestAPITokenIgnoresBrowserCookie covers the rule that a browser cookie never
// widens or replaces a token-scoped request.
func TestAPITokenIgnoresBrowserCookie(t *testing.T) {
	f := newAPITokenServeFixture(t)
	bearerTok := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "cookie isolation",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "bearer",
	})

	req := httptest.NewRequest(http.MethodGet, "/hello", nil)
	req.Host = "example.com"
	req.Header.Set("Authorization", "Bearer "+bearerTok.Token)
	req.AddCookie(f.cookie)
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "hello from app", rec.Body.String())
	assert.Equal(t, []bool{true, false, false}, f.view.gotPermissions,
		"the login cookie must not widen the token's permission set")
	f.ws.mu.Lock()
	cookies := append([]string(nil), f.ws.gotCookies...)
	f.ws.mu.Unlock()
	assert.Empty(t, cookies, "the app must not see the browser's cookies")
}

// TestAPITokenDeniedAudit covers R4's audit requirement: denied calls are
// audited as apitoken.denied with the token's hash when it resolves and never
// the raw token.
func TestAPITokenDeniedAudit(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "denied audit",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	unknown := "not-a-real-token-" + strings.Repeat("x", 24)
	rec := tokenHostRequest(t, f.srv, http.MethodGet, unknown, "/x", nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	rows := apiTokenDeniedRows(t, f.db)
	require.Len(t, rows, 1)
	assert.Empty(t, rows[0].Target, "an unknown token has no resolved hash")
	assert.Contains(t, rows[0].Detail, "unknown-token")
	assert.Contains(t, rows[0].Detail, "GET /x")
	assert.NotContains(t, rows[0].Detail, unknown)

	// Revoke the created token through the shell route, then use it.
	revoke := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/"+created.ID+"/revoke", f.cookie, nil)
	require.Equal(t, http.StatusOK, revoke.Code, revoke.Body.String())
	rec = tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/x", nil)
	require.Equal(t, http.StatusForbidden, rec.Code)

	rows = apiTokenDeniedRows(t, f.db)
	require.Len(t, rows, 2)
	// Newest first: the revoked-token row is rows[0], the unknown one rows[1].
	assert.Equal(t, created.ID, rows[0].Target, "a resolved token records its hash")
	assert.Equal(t, types.AccountID("id_alice"), rows[0].Actor)
	assert.Contains(t, rows[0].Detail, "revoked-token")
	assert.NotContains(t, rows[0].Detail, created.Token)
	assert.Empty(t, rows[1].Target)
}

// TestAPITokenSessionReleasedOnClose covers cleanup: dropping the grain's
// runtime releases the cached token WebSession and shuts the app session
// capability down.
func TestAPITokenSessionReleasedOnClose(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "session release",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	f.srv.dropGrainRuntime("grain123")
	assert.Eventually(t, func() bool { return f.ws.shutdown.Load() },
		2*time.Second, 10*time.Millisecond,
		"releasing the grain runtime must release the cached WebSession")
}
