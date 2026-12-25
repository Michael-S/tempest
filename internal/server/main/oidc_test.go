package servermain

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
)

// oidcProviderForButtons returns a configured generic OIDC provider whose
// endpoints are never contacted by the login/signup button tests.
func oidcProviderForButtons() auth.Provider {
	return auth.NewOIDCProvider(auth.OIDCConfig{
		ClientID:     "oidc-client",
		ClientSecret: "oidc-secret",
		RedirectURL:  "http://example.com/login/oidc/callback",
		IssuerURL:    "https://issuer.example",
		AuthURL:      "https://issuer.example/authorize",
		TokenURL:     "https://issuer.example/token",
		JWKSURL:      "https://issuer.example/jwks",
		DisplayName:  "Acme SSO",
	})
}

// TestLoginButtonsOIDC covers M17-01 R4: the shell bootstrap and the invite
// signup page show a button for the configured OIDC provider with its display
// name, and show no provider button when none is configured.
func TestLoginButtonsOIDC(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})

	// No provider configured: no button in the template or bootstrap.
	rec := withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "Continue with")

	boot := decodeBootstrap(t, serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555")))
	providers, ok := boot["providers"].([]any)
	require.True(t, ok, "bootstrap must carry a providers array: %v", boot["providers"])
	assert.Empty(t, providers, "no provider is configured, so none may be listed")

	// Configured OIDC provider: labelled button on both surfaces.
	srv.authRegistry.Register(oidcProviderForButtons())

	rec = withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Continue with Acme SSO")
	assert.Contains(t, body, `href="/login/oidc?invite=`+token+`"`)

	boot = decodeBootstrap(t, serveHTTP(t, srv, shellBootstrapRequest("192.0.2.11:5555")))
	providers, ok = boot["providers"].([]any)
	require.True(t, ok)
	require.Len(t, providers, 1)
	entry, ok := providers[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "oidc", entry["type"])
	assert.Equal(t, "Acme SSO", entry["label"])

	// The route is installed for the registered provider.
	rec = withCookie(t, srv, "GET", "/login/oidc", nil)
	require.Equal(t, http.StatusFound, rec.Code)
	assert.Contains(t, rec.Header().Get("Location"), "https://issuer.example/authorize")
}
