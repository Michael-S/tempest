package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	oidcTestIssuer   = "https://issuer.example"
	oidcTestClientID = "oidc-client-1"
)

var (
	oidcTestKeyOnce  sync.Once
	oidcTestKey      *rsa.PrivateKey
	oidcOtherKeyOnce sync.Once
	oidcOtherKey     *rsa.PrivateKey
)

func oidcTestPrivateKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	oidcTestKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		oidcTestKey = key
	})
	return oidcTestKey
}

func oidcOtherPrivateKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	oidcOtherKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		oidcOtherKey = key
	})
	return oidcOtherKey
}

func signOIDCToken(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), kid),
	)
	require.NoError(t, err)
	object, err := signer.Sign(payload)
	require.NoError(t, err)
	raw, err := object.CompactSerialize()
	require.NoError(t, err)
	return raw
}

func oidcTestJWKS(t *testing.T) jose.JSONWebKeySet {
	t.Helper()
	priv := oidcTestPrivateKey(t)
	return jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key:       &priv.PublicKey,
		KeyID:     "test-key",
		Algorithm: string(jose.RS256),
		Use:       "sig",
	}}}
}

type oidcTestEnv struct {
	provider Provider
	server   *httptest.Server
	mu       sync.Mutex
	idToken  string
	jwks     jose.JSONWebKeySet
}

func (e *oidcTestEnv) setToken(token string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.idToken = token
}

func (e *oidcTestEnv) token() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.idToken
}

func newOIDCTestEnv(t *testing.T, idToken string) *oidcTestEnv {
	t.Helper()
	env := &oidcTestEnv{
		idToken: idToken,
		jwks:    oidcTestJWKS(t),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"id_token":     env.token(),
			"access_token": "provider-access-token",
			"token_type":   "Bearer",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(env.jwks)
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub":            "sub-123",
			"email":          "bob@example.com",
			"email_verified": true,
			"name":           "Bob Example",
		})
	})
	env.server = httptest.NewServer(mux)
	t.Cleanup(env.server.Close)
	env.provider = NewOIDCProvider(OIDCConfig{
		ClientID:     oidcTestClientID,
		ClientSecret: "client-secret-value",
		RedirectURL:  "https://tempest.example/login/oidc/callback",
		IssuerURL:    oidcTestIssuer,
		AuthURL:      env.server.URL + "/auth",
		TokenURL:     env.server.URL + "/token",
		UserinfoURL:  env.server.URL + "/userinfo",
		JWKSURL:      env.server.URL + "/jwks",
		DisplayName:  "Acme SSO",
		HTTPClient:   env.server.Client(),
	})
	return env
}

// providerWithoutUserinfo returns a provider pointed at the same endpoints but
// with no userinfo endpoint, so an unverified/missing ID-token email cannot be
// rescued by a profile fetch.
func (e *oidcTestEnv) providerWithoutUserinfo() Provider {
	return NewOIDCProvider(OIDCConfig{
		ClientID:     oidcTestClientID,
		ClientSecret: "client-secret-value",
		RedirectURL:  "https://tempest.example/login/oidc/callback",
		IssuerURL:    oidcTestIssuer,
		AuthURL:      e.server.URL + "/auth",
		TokenURL:     e.server.URL + "/token",
		JWKSURL:      e.server.URL + "/jwks",
		HTTPClient:   e.server.Client(),
	})
}

func validOIDCClaims(clientID string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":            oidcTestIssuer,
		"aud":            clientID,
		"exp":            now.Add(5 * time.Minute).Unix(),
		"nbf":            now.Add(-time.Minute).Unix(),
		"nonce":          oidcTestState.Nonce,
		"sub":            "sub-123",
		"email":          "Alice@Example.com",
		"email_verified": true,
		"name":           "Alice Example",
	}
}

// oidcSettings is a settings.Source for OIDC factory tests.
type oidcSettings struct {
	enabled bool
	text    map[string]string
}

func (s oidcSettings) GetString(name string) string { return s.text[name] }
func (s oidcSettings) GetUint16(name string) uint16 { return 0 }
func (s oidcSettings) GetBool(name string) bool     { return s.enabled && name == "OIDC_ENABLED" }
func (s oidcSettings) GetInt(name string) int       { return 0 }
func (s oidcSettings) Names() []string {
	names := make([]string, 0, len(s.text))
	for name := range s.text {
		names = append(names, name)
	}
	return names
}

var oidcTestState = State{
	Value:        "state-value",
	PKCEVerifier: "verifier-value",
	Nonce:        "nonce-value",
}

func oidcCallbackRequest(code string) *http.Request {
	return httptest.NewRequest(http.MethodGet, "/login/oidc/callback?code="+code, nil)
}

func TestOIDCProviderLoginURL(t *testing.T) {
	env := newOIDCTestEnv(t, "unused")
	raw, err := env.provider.LoginURL(oidcTestState)
	require.NoError(t, err)

	u, err := url.Parse(raw)
	require.NoError(t, err)
	q := u.Query()
	assert.Equal(t, "/auth", u.Path, "the provider's authorization endpoint is used")
	assert.Equal(t, oidcTestClientID, q.Get("client_id"))
	assert.Equal(t, "https://tempest.example/login/oidc/callback", q.Get("redirect_uri"))
	assert.Equal(t, "code", q.Get("response_type"))
	assert.Equal(t, "openid profile email", q.Get("scope"))
	assert.Equal(t, oidcTestState.Value, q.Get("state"))
	assert.Equal(t, oidcTestState.Nonce, q.Get("nonce"))
	assert.Equal(t, oidcTestState.PKCEChallenge(), q.Get("code_challenge"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
}

func TestOIDCCallbackVerifiesToken(t *testing.T) {
	priv := oidcTestPrivateKey(t)

	t.Run("valid", func(t *testing.T) {
		token := signOIDCToken(t, priv, "test-key", validOIDCClaims(oidcTestClientID))
		env := newOIDCTestEnv(t, token)
		res, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.NoError(t, err)
		assert.Equal(t, "oidc", string(res.Credential.Type))
		assert.Equal(t, oidcTestIssuer+"|sub-123", res.Credential.ScopedID,
			"the credential is issuer-scoped plus the subject")
		assert.Equal(t, "Alice Example", res.DisplayName)
		assert.Equal(t, "alice@example.com", res.Email)
	})

	t.Run("wrong issuer", func(t *testing.T) {
		claims := validOIDCClaims(oidcTestClientID)
		claims["iss"] = "https://evil.example"
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		_, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "issuer")
	})

	t.Run("wrong audience", func(t *testing.T) {
		claims := validOIDCClaims("someone-elses-client")
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		_, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "different application")
	})

	t.Run("expired", func(t *testing.T) {
		claims := validOIDCClaims(oidcTestClientID)
		claims["exp"] = time.Now().Add(-time.Minute).Unix()
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		_, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expired")
	})

	t.Run("not yet valid", func(t *testing.T) {
		claims := validOIDCClaims(oidcTestClientID)
		claims["nbf"] = time.Now().Add(time.Minute).Unix()
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		_, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not yet valid")
	})

	t.Run("bad signature", func(t *testing.T) {
		token := signOIDCToken(t, oidcOtherPrivateKey(t), "test-key", validOIDCClaims(oidcTestClientID))
		env := newOIDCTestEnv(t, token)
		_, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid signature")
	})

	t.Run("unsigned token", func(t *testing.T) {
		header := "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0"
		payload, err := json.Marshal(validOIDCClaims(oidcTestClientID))
		require.NoError(t, err)
		unsigned := header + "." +
			strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(string(payload), "+", "-"), "/", "_"), "=") + "."
		env := newOIDCTestEnv(t, unsigned)
		_, err = env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsigned")
	})

	t.Run("wrong nonce", func(t *testing.T) {
		claims := validOIDCClaims(oidcTestClientID)
		claims["nonce"] = "someone-elses-nonce"
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		_, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nonce")
	})

	t.Run("missing email claim falls back to userinfo", func(t *testing.T) {
		claims := validOIDCClaims(oidcTestClientID)
		delete(claims, "email")
		delete(claims, "email_verified")
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		res, err := env.provider.HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.NoError(t, err)
		assert.Equal(t, "bob@example.com", res.Email,
			"a verified userinfo email is accepted when the ID token has none")
	})

	t.Run("missing verified email", func(t *testing.T) {
		claims := validOIDCClaims(oidcTestClientID)
		claims["email_verified"] = false
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		_, err := env.providerWithoutUserinfo().HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "verified email")
	})

	t.Run("missing email claim", func(t *testing.T) {
		claims := validOIDCClaims(oidcTestClientID)
		delete(claims, "email")
		delete(claims, "email_verified")
		env := newOIDCTestEnv(t, signOIDCToken(t, priv, "test-key", claims))
		_, err := env.providerWithoutUserinfo().HandleCallback(oidcCallbackRequest("the-code"), oidcTestState)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "verified email")
	})
}

func TestOIDCConfigMissingDisablesProvider(t *testing.T) {
	logBuf := func() (*bytes.Buffer, *slog.Logger) {
		var buf bytes.Buffer
		return &buf, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}

	t.Run("disabled by default", func(t *testing.T) {
		buf, lg := logBuf()
		reg := NewRegistry()
		reg.Load(oidcSettings{}, lg, OIDCFactory())
		if _, ok := reg.Get("oidc"); ok {
			t.Fatal("a disabled OIDC provider must not be registered")
		}
		out := buf.String()
		if !strings.Contains(out, "oidc login disabled: OIDC_ENABLED is not enabled") {
			t.Fatalf("warning missing from log: %q", out)
		}
		if n := strings.Count(out, "level=WARN"); n != 1 {
			t.Fatalf("expected exactly one warning, got %d: %q", n, out)
		}
	})

	t.Run("enabled but missing client settings", func(t *testing.T) {
		buf, lg := logBuf()
		reg := NewRegistry()
		reg.Load(oidcSettings{enabled: true}, lg, OIDCFactory())
		if _, ok := reg.Get("oidc"); ok {
			t.Fatal("an incomplete OIDC provider must not be registered")
		}
		out := buf.String()
		if !strings.Contains(out, "oidc login disabled: OIDC_CLIENT_ID, OIDC_CLIENT_SECRET not set") {
			t.Fatalf("warning missing from log: %q", out)
		}
		if n := strings.Count(out, "level=WARN"); n != 1 {
			t.Fatalf("expected exactly one warning, got %d: %q", n, out)
		}
	})

	t.Run("enabled with non-http issuer", func(t *testing.T) {
		buf, lg := logBuf()
		reg := NewRegistry()
		reg.Load(oidcSettings{
			enabled: true,
			text: map[string]string{
				"OIDC_ISSUER_URL":     "file:///etc/passwd",
				"OIDC_CLIENT_ID":      "cid",
				"OIDC_CLIENT_SECRET":  "secret",
				"OAUTH_REDIRECT_BASE": "https://tempest.example",
			},
		}, lg, OIDCFactory())
		if _, ok := reg.Get("oidc"); ok {
			t.Fatal("an OIDC provider with a non-http issuer must not be registered")
		}
		if !strings.Contains(buf.String(), "OIDC_ISSUER_URL must be an http(s) URL") {
			t.Fatalf("warning missing from log: %q", buf.String())
		}
	})

	t.Run("complete settings registers provider", func(t *testing.T) {
		buf, lg := logBuf()
		reg := NewRegistry()
		reg.Load(oidcSettings{
			enabled: true,
			text: map[string]string{
				"OIDC_ISSUER_URL":     "https://issuer.example",
				"OIDC_CLIENT_ID":      "cid",
				"OIDC_CLIENT_SECRET":  "secret",
				"OIDC_DISPLAY_NAME":   "Acme SSO",
				"OAUTH_REDIRECT_BASE": "https://tempest.example",
			},
		}, lg, OIDCFactory())
		p, ok := reg.Get("oidc")
		if !ok {
			t.Fatalf("complete OIDC settings must register the provider; log: %q", buf.String())
		}
		if named, ok := p.(DisplayNamer); !ok || named.DisplayName() != "Acme SSO" {
			t.Fatalf("provider display name = %v", p)
		}
	})
}

func TestOIDCInviteCarryThrough(t *testing.T) {
	st, err := NewState("invite-token-123")
	require.NoError(t, err)
	env := newOIDCTestEnv(t, "unused")
	raw, err := env.provider.LoginURL(st)
	require.NoError(t, err)
	u, err := url.Parse(raw)
	require.NoError(t, err)
	assert.Equal(t, st.Value, u.Query().Get("state"))
	assert.Equal(t, st.Nonce, u.Query().Get("nonce"))
	assert.NotContains(t, raw, "invite-token-123",
		"the invite token rides only in the sealed state cookie, never the redirect URL")
	assert.Equal(t, "invite-token-123", st.InviteToken)
}

func TestOIDCProviderUsesDiscoveryDocument(t *testing.T) {
	priv := oidcTestPrivateKey(t)
	token := signOIDCToken(t, priv, "test-key", validOIDCClaims(oidcTestClientID))
	var discoveryHits int
	var mu sync.Mutex

	var serverURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		discoveryHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 serverURL,
			"authorization_endpoint": serverURL + "/auth",
			"token_endpoint":         serverURL + "/token",
			"userinfo_endpoint":      serverURL + "/userinfo",
			"jwks_uri":               serverURL + "/jwks",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": token})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(oidcTestJWKS(t))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	serverURL = srv.URL

	prov := NewOIDCProvider(OIDCConfig{
		ClientID:     oidcTestClientID,
		ClientSecret: "client-secret-value",
		RedirectURL:  "https://tempest.example/login/oidc/callback",
		IssuerURL:    srv.URL,
		HTTPClient:   srv.Client(),
	})

	state := State{
		Value:        "state-value",
		PKCEVerifier: "verifier-value",
		Nonce:        "nonce-value",
	}
	claims := validOIDCClaims(oidcTestClientID)
	claims["iss"] = srv.URL
	token = signOIDCToken(t, priv, "test-key", claims)

	raw, err := prov.LoginURL(state)
	require.NoError(t, err)
	u, err := url.Parse(raw)
	require.NoError(t, err)
	assert.Equal(t, srv.URL+"/auth", u.Scheme+"://"+u.Host+u.Path)

	res, err := prov.HandleCallback(oidcCallbackRequest("the-code"), state)
	require.NoError(t, err)
	assert.Equal(t, srv.URL+"|sub-123", res.Credential.ScopedID)

	// A second login within the cache TTL reuses the discovery document.
	_, err = prov.LoginURL(state)
	require.NoError(t, err)
	mu.Lock()
	hits := discoveryHits
	mu.Unlock()
	assert.Equal(t, 1, hits, "discovery must be cached between logins")
}
