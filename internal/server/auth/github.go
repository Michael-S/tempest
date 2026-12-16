package auth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/settings"
)

const (
	// defaultGitHub*URL are GitHub's OAuth endpoints and REST API root.
	defaultGitHubAuthURL  = "https://github.com/login/oauth/authorize"
	defaultGitHubTokenURL = "https://github.com/login/oauth/access_token" //nolint:gosec // public OAuth endpoint URL, not a credential
	defaultGitHubAPIBase  = "https://api.github.com"

	// githubScope requests the profile and the (separate) email list.
	// GitHub's /user response has no usable email for most accounts.
	githubScope = "read:user user:email"

	// githubAPIVersion pins the REST API version, as GitHub requires for
	// stable response shapes.
	githubAPIVersion = "2022-11-28"
)

// GitHubConfig configures the GitHub login provider. AuthURL, TokenURL,
// APIBase and HTTPClient exist so tests can substitute an httptest server.
type GitHubConfig struct {
	ClientID     string
	ClientSecret logging.Secret
	// RedirectURL is the exact URI registered with the OAuth app,
	// e.g. https://example.com/login/github/callback.
	RedirectURL string
	AuthURL     string
	TokenURL    string
	APIBase     string
	HTTPClient  *http.Client
}

// GitHubProvider implements Provider for GitHub's authorization-code flow with
// PKCE. No token is stored (R8).
type GitHubProvider struct {
	cfg GitHubConfig
}

// NewGitHubProvider returns a GitHub provider, filling in production endpoints
// when the config leaves them empty.
func NewGitHubProvider(cfg GitHubConfig) Provider {
	if cfg.AuthURL == "" {
		cfg.AuthURL = defaultGitHubAuthURL
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = defaultGitHubTokenURL
	}
	if cfg.APIBase == "" {
		cfg.APIBase = defaultGitHubAPIBase
	}
	return &GitHubProvider{cfg: cfg}
}

func (p *GitHubProvider) Type() string { return string(types.GitHubCredential) }

func (p *GitHubProvider) LoginURL(st State) (string, error) {
	u, err := url.Parse(p.cfg.AuthURL)
	if err != nil {
		return "", fmt.Errorf("parsing github auth URL: %w", err)
	}
	u.RawQuery = url.Values{
		"client_id":             {p.cfg.ClientID},
		"redirect_uri":          {p.cfg.RedirectURL},
		"scope":                 {githubScope},
		"state":                 {st.Value},
		"code_challenge":        {st.PKCEChallenge()},
		"code_challenge_method": {"S256"},
	}.Encode()
	return u.String(), nil
}

func (p *GitHubProvider) HandleCallback(r *http.Request, st State) (Result, error) {
	q := r.URL.Query()
	if err := callbackError(q); err != nil {
		return Result{}, err
	}
	code := q.Get("code")
	if code == "" {
		return Result{}, providerError("the login provider sent no authorization code")
	}

	body, err := postForm(r.Context(), p.cfg.HTTPClient, p.cfg.TokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.cfg.RedirectURL},
		"client_id":     {p.cfg.ClientID},
		"client_secret": {p.cfg.ClientSecret.Reveal()},
		"code_verifier": {st.PKCEVerifier},
	}, nil)
	if err != nil {
		return Result{}, err
	}

	var tok struct {
		AccessToken      string `json:"access_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return Result{}, &ProviderError{Message: "could not read the login provider's response", Cause: err}
	}
	if tok.Error != "" {
		return Result{}, &ProviderError{
			Message: fmt.Sprintf("the login provider refused the code exchange (%s)", tok.Error),
			Cause:   fmt.Errorf("token endpoint: %s", tok.ErrorDescription),
		}
	}
	if tok.AccessToken == "" {
		return Result{}, providerError("the login provider returned no access token")
	}

	hdr := map[string]string{
		"User-Agent":           "tempest",
		"X-GitHub-Api-Version": githubAPIVersion,
	}
	var user struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := getJSON(r.Context(), p.cfg.HTTPClient, p.cfg.APIBase+"/user", tok.AccessToken, hdr, &user); err != nil {
		return Result{}, err
	}
	if user.ID == 0 {
		return Result{}, providerError("the login provider returned no account identifier")
	}

	// The scoped id is GitHub's numeric id, never the login (renameable) or
	// the email (changeable) (R4).
	scopedID := strconv.FormatInt(user.ID, 10)

	email, err := p.verifiedPrimaryEmail(r, tok.AccessToken, hdr)
	if err != nil {
		return Result{}, err
	}

	return Result{
		Credential: types.Credential{
			Type:     types.GitHubCredential,
			ScopedID: scopedID,
		},
		DisplayName: displayNameOr(user.Name, email, displayNameOr("", "", user.Login)),
		Email:       email,
	}, nil
}

// verifiedPrimaryEmail calls /user/emails, which is mandatory: /user returns
// null for accounts with a private email and has no verified flag at all
// (R3). Only a primary, verified address may be used for account linking.
func (p *GitHubProvider) verifiedPrimaryEmail(
	r *http.Request,
	token string,
	hdr map[string]string,
) (string, error) {
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := getJSON(r.Context(), p.cfg.HTTPClient, p.cfg.APIBase+"/user/emails", token, hdr, &emails); err != nil {
		return "", err
	}
	for _, e := range emails {
		if e.Primary && e.Verified {
			return strings.ToLower(strings.TrimSpace(e.Email)), nil
		}
	}
	return "", providerError("your GitHub account has no verified primary email address")
}

// GitHubFactory is the registry entry for GitHub.
func GitHubFactory() Factory {
	return Factory{
		Type: string(types.GitHubCredential),
		Build: func(src settings.Source) (Provider, error) {
			cfg, err := oauthClientConfig(src, types.GitHubCredential)
			if err != nil {
				return nil, err
			}
			return NewGitHubProvider(GitHubConfig{
				ClientID:     cfg.clientID,
				ClientSecret: cfg.clientSecret,
				RedirectURL:  cfg.redirectURL,
			}), nil
		},
	}
}

// oauthClientConfig is the settings half shared by both providers: the client
// pair and the callback URL, which is derived from OAUTH_REDIRECT_BASE (or
// BASE_URL) rather than from req.Host, because behind a proxy the Host is the
// proxy's and the provider compares the redirect URI byte for byte.
type oauthClientSettings struct {
	clientID     string
	clientSecret logging.Secret
	redirectURL  string
}

func oauthClientConfig(src settings.Source, typ types.CredentialType) (oauthClientSettings, error) {
	idName := strings.ToUpper(string(typ)) + "_CLIENT_ID"
	secretName := strings.ToUpper(string(typ)) + "_CLIENT_SECRET"
	id := src.GetString(idName)
	secret := src.GetString(secretName)
	if id == "" || secret == "" {
		names := make([]string, 0, 2)
		if id == "" {
			names = append(names, idName)
		}
		if secret == "" {
			names = append(names, secretName)
		}
		return oauthClientSettings{}, &MissingSettingsError{Names: names}
	}

	base := src.GetString("OAUTH_REDIRECT_BASE")
	if base == "" {
		base = src.GetString("BASE_URL")
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return oauthClientSettings{}, &MissingSettingsError{Names: []string{"OAUTH_REDIRECT_BASE"}}
	}
	return oauthClientSettings{
		clientID:     id,
		clientSecret: logging.Secret(secret),
		redirectURL:  base + "/login/" + string(typ) + "/callback",
	}, nil
}
