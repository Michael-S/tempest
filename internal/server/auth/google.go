package auth

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/settings"
)

const (
	// defaultGoogleAuthURL and defaultGoogleTokenURL are Google's OAuth
	// endpoints. GoogleConfig can point elsewhere so tests can use an
	// httptest server.
	defaultGoogleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultGoogleTokenURL = "https://oauth2.googleapis.com/token" //nolint:gosec // public OAuth endpoint URL, not a credential

	// googleScope requests the OpenID identity, the verified email, and the
	// profile name.
	googleScope = "openid email profile"

	// googleIssuer is the only issuer we accept in an ID token. Google has
	// historically emitted both spellings.
	googleIssuer    = "https://accounts.google.com"
	googleIssuerAlt = "accounts.google.com"
)

// GoogleConfig configures the Google login provider. AuthURL, TokenURL and
// HTTPClient exist so tests can substitute an httptest server; the zero value
// uses Google's real endpoints.
type GoogleConfig struct {
	ClientID     string
	ClientSecret logging.Secret
	// RedirectURL is the exact URI registered with Google,
	// e.g. https://example.com/login/google/callback.
	RedirectURL string
	AuthURL     string
	TokenURL    string
	HTTPClient  *http.Client
}

// GoogleProvider implements Provider for Google's authorization-code flow
// with PKCE. It requests no refresh token (access_type=online) and stores no
// tokens (R8).
type GoogleProvider struct {
	cfg GoogleConfig
}

// NewGoogleProvider returns a Google provider, filling in the production
// endpoints when the config leaves them empty.
func NewGoogleProvider(cfg GoogleConfig) Provider {
	if cfg.AuthURL == "" {
		cfg.AuthURL = defaultGoogleAuthURL
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = defaultGoogleTokenURL
	}
	return &GoogleProvider{cfg: cfg}
}

func (p *GoogleProvider) Type() string { return string(types.GoogleCredential) }

func (p *GoogleProvider) LoginURL(st State) (string, error) {
	u, err := url.Parse(p.cfg.AuthURL)
	if err != nil {
		return "", fmt.Errorf("parsing google auth URL: %w", err)
	}
	u.RawQuery = url.Values{
		"client_id":             {p.cfg.ClientID},
		"redirect_uri":          {p.cfg.RedirectURL},
		"response_type":         {"code"},
		"scope":                 {googleScope},
		"state":                 {st.Value},
		"code_challenge":        {st.PKCEChallenge()},
		"code_challenge_method": {"S256"},
		// Force the account chooser: a shared browser must not silently
		// log in as whoever was last active.
		"prompt": {"select_account"},
		// No refresh token: Tempest never keeps provider tokens (R8).
		"access_type": {"online"},
	}.Encode()
	return u.String(), nil
}

func (p *GoogleProvider) HandleCallback(r *http.Request, st State) (Result, error) {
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
		IDToken          string `json:"id_token"`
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
	if tok.IDToken == "" {
		return Result{}, providerError("the login provider returned no identity token")
	}

	claims, err := parseGoogleIDToken(tok.IDToken)
	if err != nil {
		return Result{}, err
	}
	if claims.Issuer != googleIssuer && claims.Issuer != googleIssuerAlt {
		return Result{}, providerError("the login provider returned a token for a different issuer")
	}
	if !claims.audienceContains(p.cfg.ClientID) {
		return Result{}, providerError("the login provider returned a token for a different application")
	}
	if time.Now().Unix() >= claims.Expiry {
		return Result{}, providerError("the login response has expired; try again")
	}
	if claims.Subject == "" {
		return Result{}, providerError("the login provider returned no account identifier")
	}
	// Only a verified address may be used for account linking (R5); an
	// unverified one is a provider-side anomaly, not a login we accept.
	if claims.Email == "" || !claims.EmailVerified {
		return Result{}, providerError("your Google account has no verified email address")
	}

	return Result{
		Credential: types.Credential{
			Type:     types.GoogleCredential,
			ScopedID: claims.Subject,
		},
		DisplayName: displayNameOr(claims.Name, claims.Email, "Google user"),
		Email:       claims.Email,
	}, nil
}

// googleClaims are the ID-token claims Tempest relies on.
type googleClaims struct {
	Issuer        string
	Audiences     []string
	Expiry        int64
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

func (c googleClaims) audienceContains(clientID string) bool {
	for _, aud := range c.Audiences {
		if aud == clientID {
			return true
		}
	}
	return false
}

// parseGoogleIDToken decodes the claims of an ID token. There is
// deliberately no signature check: the token is the direct response of
// Google's token endpoint to our code+PKCE exchange over TLS, never data the
// browser supplied. Google's own guidance is that signature validation is
// needed only when the token reaches the client through an untrusted path
// (implicit/hybrid flow). If that ever changes, this is the place to add
// JWKS verification.
func parseGoogleIDToken(raw string) (googleClaims, error) {
	var claims googleClaims
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return claims, providerError("the login provider returned a malformed identity token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims, &ProviderError{Message: "could not read the login provider's identity token", Cause: err}
	}
	var wire struct {
		Iss           string          `json:"iss"`
		Aud           json.RawMessage `json:"aud"`
		Exp           int64           `json:"exp"`
		Sub           string          `json:"sub"`
		Email         string          `json:"email"`
		EmailVerified json.RawMessage `json:"email_verified"`
		Name          string          `json:"name"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		return claims, &ProviderError{Message: "could not read the login provider's identity token", Cause: err}
	}
	auds, err := parseTokenAudience(wire.Aud)
	if err != nil {
		return claims, &ProviderError{Message: "the login provider returned a malformed identity token", Cause: err}
	}
	verified, err := parseTokenBool(wire.EmailVerified)
	if err != nil {
		return claims, &ProviderError{Message: "the login provider returned a malformed identity token", Cause: err}
	}
	return googleClaims{
		Issuer:        wire.Iss,
		Audiences:     auds,
		Expiry:        wire.Exp,
		Subject:       wire.Sub,
		Email:         strings.ToLower(strings.TrimSpace(wire.Email)),
		EmailVerified: verified,
		Name:          wire.Name,
	}, nil
}

// parseTokenAudience accepts the JWT `aud` claim in either form: a single
// string (the normal code-flow case) or an array.
func parseTokenAudience(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return []string{single}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// parseTokenBool accepts a JSON boolean or its string form ("true"/"false"),
// which some providers emit for email_verified.
func parseTokenBool(raw json.RawMessage) (bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, err
	}
	return s == "true", nil
}

// GoogleFactory is the registry entry for Google. It reports the missing
// setting names when either half of the client pair is absent.
func GoogleFactory() Factory {
	return Factory{
		Type: string(types.GoogleCredential),
		Build: func(src settings.Source) (Provider, error) {
			cfg, err := oauthClientConfig(src, types.GoogleCredential)
			if err != nil {
				return nil, err
			}
			return NewGoogleProvider(GoogleConfig{
				ClientID:     cfg.clientID,
				ClientSecret: cfg.clientSecret,
				RedirectURL:  cfg.redirectURL,
			}), nil
		},
	}
}
