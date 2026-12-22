package servermain

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/identity"
)

// rootOriginRequest sends a request to the root host through the full handler
// chain with the given headers (each value becomes its own header line, so
// tests can send multiple Origin headers).
func rootOriginRequest(
	t *testing.T,
	srv *server,
	method, path, body string,
	cookie *http.Cookie,
	headers [][2]string,
) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "http://example.com"+path, reader)
	req.Host = "example.com"
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for _, h := range headers {
		req.Header.Add(h[0], h[1])
	}
	return serveHTTP(t, srv, req)
}

func profileDisplayName(t *testing.T, srv *server, cookie *http.Cookie) string {
	t.Helper()
	rec := rootOriginRequest(t, srv, http.MethodGet, "/account/profile", "", cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return decodeProfile(t, rec.Body.Bytes()).DisplayName
}

// TestRootOriginGateRejectsForeignOrigin: a cross-site POST with the root
// session cookie is rejected before the handler runs, and the state stays
// unchanged.
func TestRootOriginGateRejectsForeignOrigin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	rec := rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
		`{"displayName":"Mallory"}`, cookie,
		[][2]string{{"Origin", "http://evil.example"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, "Alice", profileDisplayName(t, srv, cookie))
}

// TestRootOriginGateRejectsSiblingSubdomain: a grain app or published site is
// same-site with the root host, so SameSite=Strict still sends the cookie; the
// Origin gate must reject it.
func TestRootOriginGateRejectsSiblingSubdomain(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	rec := rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
		`{"displayName":"Mallory"}`, cookie,
		[][2]string{{"Origin", "http://ui-abc.example.com"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, "Alice", profileDisplayName(t, srv, cookie))
}

// TestRootOriginGateRejectsNullOrigin: "Origin: null" (sandboxed iframe, data
// URL) names no host and is rejected.
func TestRootOriginGateRejectsNullOrigin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	rec := rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
		`{"displayName":"Mallory"}`, cookie,
		[][2]string{{"Origin", "null"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestRootOriginGateRejectsAnyForeignOfMultipleOrigins: every Origin value
// must be allowed.
func TestRootOriginGateRejectsAnyForeignOfMultipleOrigins(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	rec := rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
		`{"displayName":"Mallory"}`, cookie,
		[][2]string{
			{"Origin", "http://example.com"},
			{"Origin", "http://ui-abc.example.com"},
		})
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestRootOriginGateAllowsRootOrigin: both http and https spellings of the
// root host pass and the handler runs.
func TestRootOriginGateAllowsRootOrigin(t *testing.T) {
	for _, origin := range []string{"http://example.com", "https://example.com"} {
		t.Run(origin, func(t *testing.T) {
			db := openTestDB(t)
			srv, _ := newTestServer(t, db)
			cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

			rec := rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
				`{"displayName":"Alice Smith"}`, cookie,
				[][2]string{{"Origin", origin}})
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, "Alice Smith", profileDisplayName(t, srv, cookie))
		})
	}
}

// TestRootOriginGateAllowsMissingOriginAndReferer: non-browser clients (curl,
// the CLI) and the test suite's httptest requests send neither header.
func TestRootOriginGateAllowsMissingOriginAndReferer(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	rec := rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
		`{"displayName":"Alice Smith"}`, cookie, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "Alice Smith", profileDisplayName(t, srv, cookie))
}

// TestRootOriginGateUsesRefererWhenOriginAbsent: a foreign Referer with no
// Origin is rejected; a root Referer passes.
func TestRootOriginGateUsesRefererWhenOriginAbsent(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	rec := rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
		`{"displayName":"Mallory"}`, cookie,
		[][2]string{{"Referer", "http://evil.example/page"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = rootOriginRequest(t, srv, http.MethodPost, "/account/profile",
		`{"displayName":"Alice Smith"}`, cookie,
		[][2]string{{"Referer", "http://example.com/account/profile"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "Alice Smith", profileDisplayName(t, srv, cookie))
}

// TestRootOriginGateIgnoresReadMethods: safe methods are never gated, even
// with a foreign Origin.
func TestRootOriginGateIgnoresReadMethods(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	rec := rootOriginRequest(t, srv, http.MethodGet, "/", "", nil,
		[][2]string{{"Origin", "http://evil.example"}})
	assert.Equal(t, http.StatusOK, rec.Code)
}
