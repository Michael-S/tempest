package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// githubFixture is an httptest stand-in for GitHub's token endpoint, /user and
// /user/emails. Tests mutate the fields to shape one scenario.
type githubFixture struct {
	user   map[string]any
	emails []map[string]any
	token  string
}

// newGitHubProviderForTest starts the fixture server and returns a provider
// pointed at it.
func newGitHubProviderForTest(t *testing.T, f *githubFixture) Provider {
	t.Helper()
	if f.token == "" {
		f.token = "gho_test_token"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"access_token": f.token,
			"token_type":   "bearer",
			"scope":        "read:user,user:email",
		})
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer "+f.token, r.Header.Get("Authorization"),
			"profile calls must carry the access token")
		assert.NotEmpty(t, r.Header.Get("User-Agent"), "GitHub requires a User-Agent")
		_ = json.NewEncoder(w).Encode(f.user)
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(f.emails)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return NewGitHubProvider(GitHubConfig{
		ClientID:     "gh-client",
		ClientSecret: "gh-secret-value",
		RedirectURL:  "https://tempest.example/login/github/callback",
		AuthURL:      srv.URL + "/authorize",
		TokenURL:     srv.URL + "/token",
		APIBase:      srv.URL,
		HTTPClient:   srv.Client(),
	})
}

func githubCallbackRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "/login/github/callback?code=the-code", nil)
}

func TestGitHubLoginURLContainsPKCEAndState(t *testing.T) {
	p := newGitHubProviderForTest(t, &githubFixture{})
	raw, err := p.LoginURL(testState)
	require.NoError(t, err)

	q := parseURL(t, raw).Query()
	assert.Equal(t, "gh-client", q.Get("client_id"))
	assert.Equal(t, "https://tempest.example/login/github/callback", q.Get("redirect_uri"))
	assert.Equal(t, "read:user user:email", q.Get("scope"))
	assert.Equal(t, "state-value", q.Get("state"))
	assert.Equal(t, testState.PKCEChallenge(), q.Get("code_challenge"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
}

// TestGitHubUsesNumericIDAsScopedID covers R4: the credential is keyed by the
// numeric id, so a later rename or email change cannot orphan the account.
func TestGitHubUsesNumericIDAsScopedID(t *testing.T) {
	p := newGitHubProviderForTest(t, &githubFixture{
		user: map[string]any{
			"id":    4242,
			"login": "alice",
			"name":  "Alice Example",
			"email": nil,
		},
		emails: []map[string]any{
			{"email": "alice@example.com", "primary": true, "verified": true},
		},
	})

	res, err := p.HandleCallback(githubCallbackRequest(), testState)
	require.NoError(t, err)
	assert.Equal(t, "4242", res.Credential.ScopedID, "scoped id must be the numeric user id")
	assert.NotEqual(t, "alice", res.Credential.ScopedID)
	assert.Equal(t, "github", string(res.Credential.Type))
	assert.Equal(t, "Alice Example", res.DisplayName)
	assert.Equal(t, "alice@example.com", res.Email)
}

// TestGitHubRequiresVerifiedPrimaryEmail covers R3: /user's email is not
// trustworthy (and is null for private-email accounts), so only a primary,
// verified entry from /user/emails may be used.
func TestGitHubRequiresVerifiedPrimaryEmail(t *testing.T) {
	for _, tc := range []struct {
		name   string
		emails []map[string]any
	}{
		{"no emails", nil},
		{"unverified primary", []map[string]any{
			{"email": "alice@example.com", "primary": true, "verified": false},
		}},
		{"verified but not primary", []map[string]any{
			{"email": "alice@example.com", "primary": false, "verified": true},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newGitHubProviderForTest(t, &githubFixture{
				user: map[string]any{
					"id":    4242,
					"login": "alice",
					"email": "alice@example.com",
				},
				emails: tc.emails,
			})
			_, err := p.HandleCallback(githubCallbackRequest(), testState)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "verified primary email")
		})
	}
}

// TestGitHubDisplayNameFallsBackToEmail: GitHub's name field is optional.
func TestGitHubDisplayNameFallsBackToEmail(t *testing.T) {
	p := newGitHubProviderForTest(t, &githubFixture{
		user: map[string]any{"id": 7, "login": "octocat", "name": ""},
		emails: []map[string]any{
			{"email": "octo@example.com", "primary": true, "verified": true},
		},
	})
	res, err := p.HandleCallback(githubCallbackRequest(), testState)
	require.NoError(t, err)
	assert.Equal(t, "octo", res.DisplayName,
		"with no name, the email local part is a better label than the login")
}

func TestGitHubFactoryRequiresBothSettings(t *testing.T) {
	_, err := GitHubFactory().Build(fakeSettings{"GITHUB_CLIENT_ID": "id"})
	require.Error(t, err)
	var missing *MissingSettingsError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, "GITHUB_CLIENT_SECRET not set", missing.Error())

	p, err := GitHubFactory().Build(fakeSettings{
		"GITHUB_CLIENT_ID":     "id",
		"GITHUB_CLIENT_SECRET": "secret",
		"OAUTH_REDIRECT_BASE":  "https://public.example/",
	})
	require.NoError(t, err)
	raw, err := p.LoginURL(testState)
	require.NoError(t, err)
	assert.Equal(t, "https://public.example/login/github/callback",
		parseURL(t, raw).Query().Get("redirect_uri"))
}

func TestGitHubCallbackAccessDenied(t *testing.T) {
	p := newGitHubProviderForTest(t, &githubFixture{})
	req := httptest.NewRequest(http.MethodGet, "/login/github/callback?error=access_denied", nil)
	_, err := p.HandleCallback(req, testState)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cancelled")
}
