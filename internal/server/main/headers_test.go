package servermain

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	websessioncp "zenhack.net/go/tempest/capnp/web-session"
)

func TestSecurityHeadersBaseline(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	req := httptest.NewRequest("GET", "http://example.com/login/dev", nil)
	req.Host = "example.com"
	rec := serveHTTP(t, srv, req)
	require.Equal(t, http.StatusOK, rec.Code)

	h := rec.Result().Header
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", h.Get("Referrer-Policy"))
	assert.Equal(t, "DENY", h.Get("X-Frame-Options"))
	assert.Empty(t, h.Get("Strict-Transport-Security"), "plain HTTP must not send HSTS")
}

func TestSecurityHeadersHSTSOnHTTPS(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServerWithHTTP(t, db, HTTPConfig{
		RootDomain: "example.com",
		TrustProxy: true,
	})

	proxied := httptest.NewRequest("GET", "http://example.com/login/dev", nil)
	proxied.Host = "127.0.0.1:8080"
	proxied.Header.Set("X-Forwarded-Host", "example.com")
	proxied.Header.Set("X-Forwarded-Proto", "https")
	rec := serveHTTP(t, srv, proxied)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t,
		"max-age=31536000; includeSubDomains",
		rec.Result().Header.Get("Strict-Transport-Security"))

	// The same server over plain HTTP sends no HSTS.
	plain := httptest.NewRequest("GET", "http://example.com/login/dev", nil)
	plain.Host = "example.com"
	rec = serveHTTP(t, srv, plain)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Result().Header.Get("Strict-Transport-Security"))

	// A direct TLS request is HTTPS too.
	direct := httptest.NewRequest("GET", "https://example.com/login/dev", nil)
	direct.Host = "example.com"
	direct.TLS = &tls.ConnectionState{}
	rec = serveHTTP(t, srv, direct)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotEmpty(t, rec.Result().Header.Get("Strict-Transport-Security"))

	// /health over HTTP gets no HSTS either.
	health := httptest.NewRequest("GET", "http://example.com/health", nil)
	health.Host = "example.com"
	rec = serveHTTP(t, srv, health)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Result().Header.Get("Strict-Transport-Security"))
}

func TestSecurityHeadersOnErrorResponses(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	// Foreign host: 403 from checkExternalHost. securityHeaders wraps outside
	// it, so the response still carries the baseline headers. The rejected
	// host is not the root host, so no X-Frame-Options is set.
	foreign := httptest.NewRequest("GET", "http://evil.example/", nil)
	foreign.Host = "evil.example"
	rec := serveHTTP(t, srv, foreign)
	require.Equal(t, http.StatusForbidden, rec.Code)
	h := rec.Result().Header
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", h.Get("Referrer-Policy"))
	assert.Empty(t, h.Get("X-Frame-Options"))

	// Unknown path on the root host: 404 still gets all three headers.
	notFound := httptest.NewRequest("GET", "http://example.com/no-such-page", nil)
	notFound.Host = "example.com"
	rec = serveHTTP(t, srv, notFound)
	require.Equal(t, http.StatusNotFound, rec.Code)
	h = rec.Result().Header
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", h.Get("Referrer-Policy"))
	assert.Equal(t, "DENY", h.Get("X-Frame-Options"))

	// A grain-host rejection (no cookie => 401) is not a root page, so no
	// X-Frame-Options, but the baseline headers are present.
	grain := httptest.NewRequest("GET", "http://ui-abc123.example.com/", nil)
	grain.Host = "ui-abc123.example.com"
	rec = serveHTTP(t, srv, grain)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	h = rec.Result().Header
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", h.Get("Referrer-Policy"))
	assert.Empty(t, h.Get("X-Frame-Options"))
}

func TestGrainHostDoesNotSetXFrameOptions(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	// Grain UI host: must stay frameable by the root shell. (No cookie gives
	// 401, but the headers are set by the middleware before routing.)
	grain := httptest.NewRequest("GET", "http://ui-abc123.example.com/", nil)
	grain.Host = "ui-abc123.example.com"
	rec := serveHTTP(t, srv, grain)
	assert.NotEqual(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Result().Header.Get("X-Frame-Options"))

	// Public-site and API-token hosts are single labels below the root, not
	// the root host: no X-Frame-Options from the middleware.
	for _, host := range []string{
		"abcdefghijklmnopqrstuv.example.com",  // public site
		"ABCDEFGHIJKLMNOPQRSTUVW.example.com", // API token host
	} {
		req := httptest.NewRequest("GET", "http://"+strings.ToLower(host)+"/", nil)
		req.Host = strings.ToLower(host)
		rec := serveHTTP(t, srv, req)
		assert.Empty(t, rec.Result().Header.Get("X-Frame-Options"), "host %q", host)
	}
}

func TestGrainCSPAllowsRootFrameAncestor(t *testing.T) {
	secure := uiContentSecurityPolicy(true, "example.com", "ui-abc123.example.com")
	assert.Contains(t, secure, "frame-ancestors 'self' https://example.com")
	assert.Contains(t, secure, "http://example.com")
	assert.Contains(t, secure, "default-src 'none'")
	assert.Contains(t, secure, "script-src 'self' http://ui-abc123.example.com https://ui-abc123.example.com 'unsafe-inline' 'unsafe-eval' data: blob:;")
	assert.Contains(t, secure, "style-src 'self' http://ui-abc123.example.com https://ui-abc123.example.com 'unsafe-inline' 'unsafe-eval' data: blob:;")
	assert.Contains(t, secure, "connect-src 'self' http://ui-abc123.example.com https://ui-abc123.example.com wss://example.com;")

	insecure := uiContentSecurityPolicy(false, "example.com", "ui-abc123.example.com")
	assert.Contains(t, insecure, "frame-ancestors 'self' http://example.com")
	assert.Contains(t, insecure, "https://example.com")
	assert.Contains(t, insecure, "style-src 'self' http://ui-abc123.example.com https://ui-abc123.example.com ")

	// Unknown app host: no malformed extra source tokens.
	noHost := uiContentSecurityPolicy(true, "example.com", "")
	assert.Contains(t, noHost, "style-src 'self' 'unsafe-inline' 'unsafe-eval' data: blob:;")
	assert.NotContains(t, noHost, "://  ")
}

func TestGrainCSPUsesRequestHost(t *testing.T) {
	grain := httptest.NewRequest("GET", "/", nil)
	grain.Host = "ui-abc123.example.com"
	rec := httptest.NewRecorder()
	ServeApp(
		websessioncp.WebSession_ServerToClient(&apiTokenTestWebSession{body: "ok"}),
		rec, grain, "example.com",
	)
	require.Equal(t, http.StatusOK, rec.Code)
	csp := rec.Result().Header.Get("Content-Security-Policy")
	assert.Contains(t, csp, "style-src 'self' http://ui-abc123.example.com https://ui-abc123.example.com ")
	assert.Contains(t, csp, "script-src 'self' http://ui-abc123.example.com https://ui-abc123.example.com ")
}
