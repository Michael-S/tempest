package auth

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testIDToken builds a syntactically valid JWT with the given claims. The
// signature is a placeholder: providers never check it (see
// parseGoogleIDToken's comment), they only decode the payload.
func testIDToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	body, err := json.Marshal(claims)
	require.NoError(t, err)
	return header + "." + base64.RawURLEncoding.EncodeToString(body) + ".not-a-real-signature"
}

// validGoogleClaims is a claim set that passes every check for clientID.
func validGoogleClaims(clientID string) map[string]any {
	return map[string]any{
		"iss":            "https://accounts.google.com",
		"aud":            clientID,
		"exp":            time.Now().Add(5 * time.Minute).Unix(),
		"sub":            "sub-123",
		"email":          "Alice@Example.com",
		"email_verified": true,
		"name":           "Alice Example",
	}
}

// googleProviderForTest returns a provider whose token endpoint is an
// httptest server replying with idToken. lastForm receives the token-exchange
// form so tests can assert PKCE and the client secret reached the provider.
func googleProviderForTest(
	t *testing.T,
	clientID, idToken string,
	lastForm *map[string][]string,
) Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		if lastForm != nil {
			*lastForm = r.PostForm
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": idToken})
	}))
	t.Cleanup(srv.Close)
	return NewGoogleProvider(GoogleConfig{
		ClientID:     clientID,
		ClientSecret: "client-secret-value",
		RedirectURL:  "https://tempest.example/login/google/callback",
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
		HTTPClient:   srv.Client(),
	})
}

func googleCallbackRequest(code string) *http.Request {
	return httptest.NewRequest(http.MethodGet, "/login/google/callback?code="+code, nil)
}

var testState = State{Value: "state-value", PKCEVerifier: "verifier-value"}

func TestGoogleLoginURLContainsPKCEAndState(t *testing.T) {
	p := googleProviderForTest(t, "client-1", "unused", nil)
	raw, err := p.LoginURL(testState)
	require.NoError(t, err)

	u := parseURL(t, raw)
	q := u.Query()
	assert.Equal(t, "/auth", u.Path, "the provider's auth URL is used as configured")
	assert.Equal(t, "client-1", q.Get("client_id"))
	assert.Equal(t, "https://tempest.example/login/google/callback", q.Get("redirect_uri"))
	assert.Equal(t, "code", q.Get("response_type"))
	assert.Equal(t, "openid email profile", q.Get("scope"))
	assert.Equal(t, "state-value", q.Get("state"))
	assert.Equal(t, testState.PKCEChallenge(), q.Get("code_challenge"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.Equal(t, "select_account", q.Get("prompt"))
	assert.Equal(t, "online", q.Get("access_type"), "no refresh token may be requested (R8)")
	assert.Empty(t, q.Get("offline"))
}

func TestGoogleCallbackRejectsBadIssuer(t *testing.T) {
	claims := validGoogleClaims("client-1")
	claims["iss"] = "https://evil.example"
	p := googleProviderForTest(t, "client-1", testIDToken(t, claims), nil)

	_, err := p.HandleCallback(googleCallbackRequest("code"), testState)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "issuer")
}

func TestGoogleCallbackRejectsBadAudience(t *testing.T) {
	claims := validGoogleClaims("someone-elses-client")
	p := googleProviderForTest(t, "client-1", testIDToken(t, claims), nil)

	_, err := p.HandleCallback(googleCallbackRequest("code"), testState)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "different application")
}

func TestGoogleCallbackRejectsUnverifiedEmail(t *testing.T) {
	claims := validGoogleClaims("client-1")
	claims["email_verified"] = false
	p := googleProviderForTest(t, "client-1", testIDToken(t, claims), nil)

	_, err := p.HandleCallback(googleCallbackRequest("code"), testState)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "verified email")
}

func TestGoogleCallbackRejectsExpiredToken(t *testing.T) {
	claims := validGoogleClaims("client-1")
	claims["exp"] = time.Now().Add(-time.Minute).Unix()
	p := googleProviderForTest(t, "client-1", testIDToken(t, claims), nil)

	_, err := p.HandleCallback(googleCallbackRequest("code"), testState)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expired")
}

// TestGoogleCallbackReturnsStableSubjectAndVerifiedEmail covers R2/R4/R5: the
// scoped id is the `sub` claim (not the email), the email is returned only
// because it is verified, and the display name comes from the profile scope.
func TestGoogleCallbackReturnsStableSubjectAndVerifiedEmail(t *testing.T) {
	var form map[string][]string
	p := googleProviderForTest(t, "client-1", testIDToken(t, validGoogleClaims("client-1")), &form)

	res, err := p.HandleCallback(googleCallbackRequest("the-code"), testState)
	require.NoError(t, err)

	assert.Equal(t, "google", string(res.Credential.Type))
	assert.Equal(t, "sub-123", res.Credential.ScopedID, "scoped id must be the stable subject")
	assert.Equal(t, "alice@example.com", res.Email)
	assert.Equal(t, "Alice Example", res.DisplayName)

	// The exchange carried the PKCE verifier and the redirect URI, which
	// providers compare byte for byte.
	assert.Equal(t, []string{"the-code"}, form["code"])
	assert.Equal(t, []string{"verifier-value"}, form["code_verifier"])
	assert.Equal(t, []string{"authorization_code"}, form["grant_type"])
	assert.Equal(t, []string{"https://tempest.example/login/google/callback"}, form["redirect_uri"])
}

func TestGoogleCallbackAccessDenied(t *testing.T) {
	p := googleProviderForTest(t, "client-1", "unused", nil)
	req := httptest.NewRequest(http.MethodGet,
		"/login/google/callback?error=access_denied&error_description=user+said+no", nil)

	_, err := p.HandleCallback(req, testState)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cancelled")
	assert.NotContains(t, err.Error(), "user said no",
		"the provider's description must not reach the user-facing page")
}

// TestGoogleFactoryRequiresBothSettings covers R1's "absent settings disable
// the provider" and the default/override rules for the redirect base.
func TestGoogleFactoryRequiresBothSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  fakeSettings
		want string
	}{
		{"nothing set", fakeSettings{}, "GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET not set"},
		{"secret missing", fakeSettings{"GOOGLE_CLIENT_ID": "id"}, "GOOGLE_CLIENT_SECRET not set"},
		{"id missing", fakeSettings{"GOOGLE_CLIENT_SECRET": "secret"}, "GOOGLE_CLIENT_ID not set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := GoogleFactory().Build(tc.env)
			require.Error(t, err)
			var missing *MissingSettingsError
			require.ErrorAs(t, err, &missing)
			assert.Equal(t, tc.want, missing.Error())
		})
	}

	complete := fakeSettings{
		"GOOGLE_CLIENT_ID":     "id",
		"GOOGLE_CLIENT_SECRET": "secret",
		"BASE_URL":             "https://base.example:8443/",
	}
	p, err := GoogleFactory().Build(complete)
	require.NoError(t, err)
	raw, err := p.LoginURL(testState)
	require.NoError(t, err)
	assert.Equal(t, "https://base.example:8443/login/google/callback",
		parseURL(t, raw).Query().Get("redirect_uri"),
		"OAUTH_REDIRECT_BASE defaults to BASE_URL")

	complete["OAUTH_REDIRECT_BASE"] = "https://public.example"
	p, err = GoogleFactory().Build(complete)
	require.NoError(t, err)
	raw, err = p.LoginURL(testState)
	require.NoError(t, err)
	assert.Equal(t, "https://public.example/login/google/callback",
		parseURL(t, raw).Query().Get("redirect_uri"))
}

// helper: parseURL is shared with github_test.go.
func parseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}
