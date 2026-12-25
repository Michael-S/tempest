package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/settings"
)

const (
	// oidcDefaultDisplayName is the login/signup button label when
	// OIDC_DISPLAY_NAME is empty.
	oidcDefaultDisplayName = "OpenID Connect"

	// oidcDefaultScopes is used when OIDC_SCOPES is somehow empty; the
	// schema default is the same value.
	oidcDefaultScopes = "openid profile email"

	// oidcCacheTTL bounds how long a discovered document or fetched JWKS is
	// reused before the next login attempt refreshes it.
	oidcCacheTTL = time.Hour

	// oidcMaxRedirects bounds redirects followed while fetching discovery,
	// JWKS or userinfo documents.
	oidcMaxRedirects = 3
)

// oidcAllowedAlgorithms are the asymmetric JWS algorithms accepted for an
// OIDC ID token. "none" and the HMAC algorithms are deliberately absent, so an
// unsigned token or one signed with a shared secret is rejected at parse time.
var oidcAllowedAlgorithms = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512,
}

// OIDCConfig configures the generic OpenID Connect provider. AuthURL,
// TokenURL, UserinfoURL, JWKSURL and HTTPClient exist so tests can substitute
// an httptest server; empty endpoint fields are taken from the issuer's
// discovery document, and a nil HTTPClient uses the shared OAuth client.
type OIDCConfig struct {
	ClientID     string
	ClientSecret logging.Secret
	// RedirectURL is the exact URI registered with the provider,
	// e.g. https://example.com/login/oidc/callback.
	RedirectURL string
	IssuerURL   string
	Scopes      string
	AuthURL     string
	TokenURL    string
	UserinfoURL string
	JWKSURL     string
	// DisplayName is the label on login/signup buttons.
	DisplayName string
	HTTPClient  *http.Client
}

// OIDCProvider implements Provider for a generic OpenID Connect provider
// using the authorization-code flow with PKCE. It stores no provider tokens.
// Discovery metadata and signing keys are cached for oidcCacheTTL.
type OIDCProvider struct {
	cfg    OIDCConfig
	client *http.Client

	mu          sync.Mutex
	discovery   oidcDiscovery
	discoveryAt time.Time
	jwks        jose.JSONWebKeySet
	jwksURL     string
	jwksAt      time.Time
}

// oidcDiscovery is the subset of an OpenID Provider Metadata document Tempest
// reads.
type oidcDiscovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type oidcEndpoints struct {
	authURL     string
	tokenURL    string
	userinfoURL string
	jwksURL     string
}

// NewOIDCProvider returns a generic OIDC provider. It performs no network I/O
// until a login starts, so an unreachable provider cannot block startup.
func NewOIDCProvider(cfg OIDCConfig) Provider {
	cfg.IssuerURL = canonicalIssuer(cfg.IssuerURL)
	cfg.RedirectURL = strings.TrimSpace(cfg.RedirectURL)
	cfg.Scopes = strings.TrimSpace(cfg.Scopes)
	if cfg.Scopes == "" {
		cfg.Scopes = oidcDefaultScopes
	}
	cfg.DisplayName = strings.TrimSpace(cfg.DisplayName)
	if cfg.DisplayName == "" {
		cfg.DisplayName = oidcDefaultDisplayName
	}
	return &OIDCProvider{
		cfg:    cfg,
		client: oidcHTTPClient(cfg.HTTPClient),
	}
}

func (p *OIDCProvider) Type() string { return string(types.OIDCCredential) }

// DisplayName is the configured button label (auth.DisplayNamer).
func (p *OIDCProvider) DisplayName() string { return p.cfg.DisplayName }

func (p *OIDCProvider) LoginURL(st State) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), oauthHTTPTimeout)
	defer cancel()
	ep, err := p.endpoints(ctx)
	if err != nil {
		return "", err
	}
	params := oauthLoginParams(p.cfg.ClientID, p.cfg.RedirectURL, p.cfg.Scopes, st)
	if st.Nonce != "" {
		params.Set("nonce", st.Nonce)
	}
	raw, err := buildAuthURL(ep.authURL, params)
	if err != nil {
		return "", fmt.Errorf("parsing oidc auth URL: %w", err)
	}
	return raw, nil
}

func (p *OIDCProvider) HandleCallback(r *http.Request, st State) (Result, error) {
	ep, err := p.endpoints(r.Context())
	if err != nil {
		return Result{}, err
	}
	tok, err := requestToken(r, p.client, ep.tokenURL,
		p.cfg.ClientID, p.cfg.ClientSecret, p.cfg.RedirectURL, st)
	if err != nil {
		return Result{}, err
	}
	if tok.IDToken == "" {
		return Result{}, providerError("the login provider returned no identity token")
	}
	claims, err := p.verifyIDToken(r.Context(), tok.IDToken, ep, st)
	if err != nil {
		return Result{}, err
	}

	email, emailVerified, name := claims.Email, claims.EmailVerified, claims.Name
	if (email == "" || !emailVerified) && ep.userinfoURL != "" && tok.AccessToken != "" {
		info, err := p.fetchUserinfo(r.Context(), ep.userinfoURL, tok.AccessToken, claims.Subject)
		if err != nil {
			return Result{}, err
		}
		if info.email != "" && info.verified {
			email, emailVerified = info.email, true
			if name == "" {
				name = info.name
			}
		}
	}
	// Like Google and GitHub, only a verified address is a login we accept:
	// an unverified one must never become an account-linking key (R3).
	if email == "" || !emailVerified {
		return Result{}, providerError("your identity provider account has no verified email address")
	}

	return Result{
		Credential: types.Credential{
			Type: types.OIDCCredential,
			// Issuer-scoped so rotating the client id or two issuers that
			// share subject ids cannot collide (R3).
			ScopedID: p.cfg.IssuerURL + "|" + claims.Subject,
		},
		DisplayName: displayNameOr(name, email, p.cfg.DisplayName),
		Email:       email,
	}, nil
}

// endpoints merges explicit endpoint settings with the issuer's discovery
// document. Discovery is only contacted when a required endpoint is missing.
func (p *OIDCProvider) endpoints(ctx context.Context) (oidcEndpoints, error) {
	ep := oidcEndpoints{
		authURL:     strings.TrimSpace(p.cfg.AuthURL),
		tokenURL:    strings.TrimSpace(p.cfg.TokenURL),
		userinfoURL: strings.TrimSpace(p.cfg.UserinfoURL),
		jwksURL:     strings.TrimSpace(p.cfg.JWKSURL),
	}
	if ep.authURL != "" && ep.tokenURL != "" && ep.jwksURL != "" {
		return ep, nil
	}
	doc, err := p.discoveryDoc(ctx)
	if err != nil {
		return ep, err
	}
	if ep.authURL == "" {
		ep.authURL = doc.AuthorizationEndpoint
	}
	if ep.tokenURL == "" {
		ep.tokenURL = doc.TokenEndpoint
	}
	if ep.userinfoURL == "" {
		ep.userinfoURL = doc.UserinfoEndpoint
	}
	if ep.jwksURL == "" {
		ep.jwksURL = doc.JWKSURI
	}
	if ep.authURL == "" || ep.tokenURL == "" || ep.jwksURL == "" {
		return ep, providerError("the login provider's discovery document is incomplete")
	}
	return ep, nil
}

// discoveryDoc returns the cached OpenID Provider Metadata, refreshing it
// once it is older than oidcCacheTTL. The mutex serializes concurrent login
// attempts so one provider fetch serves a burst.
func (p *OIDCProvider) discoveryDoc(ctx context.Context) (oidcDiscovery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.discovery.Issuer != "" && time.Since(p.discoveryAt) < oidcCacheTTL {
		return p.discovery, nil
	}
	if p.cfg.IssuerURL == "" {
		return oidcDiscovery{}, providerError("the login provider has no issuer configured")
	}
	u := p.cfg.IssuerURL + "/.well-known/openid-configuration"
	var doc oidcDiscovery
	if err := getJSON(ctx, p.client, u, "", nil, &doc); err != nil {
		return oidcDiscovery{}, err
	}
	if canonicalIssuer(doc.Issuer) != p.cfg.IssuerURL {
		return oidcDiscovery{}, providerError("the login provider's discovery document names a different issuer")
	}
	for _, raw := range []string{doc.AuthorizationEndpoint, doc.TokenEndpoint, doc.UserinfoEndpoint, doc.JWKSURI} {
		if raw != "" && !validHTTPURL(raw) {
			return oidcDiscovery{}, providerError("the login provider's discovery document contains an invalid endpoint")
		}
	}
	p.discovery = doc
	p.discoveryAt = time.Now()
	return doc, nil
}

// oidcClaims are the ID-token claims Tempest relies on.
type oidcClaims struct {
	Issuer        string
	Audiences     []string
	Expiry        int64
	NotBefore     *int64
	Nonce         string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

func parseOIDCClaims(payload []byte) (oidcClaims, error) {
	var wire struct {
		Iss           string          `json:"iss"`
		Aud           json.RawMessage `json:"aud"`
		Exp           int64           `json:"exp"`
		Nbf           *int64          `json:"nbf"`
		Nonce         string          `json:"nonce"`
		Sub           string          `json:"sub"`
		Email         string          `json:"email"`
		EmailVerified json.RawMessage `json:"email_verified"`
		Name          string          `json:"name"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		return oidcClaims{}, &ProviderError{Message: "could not read the login provider's identity token", Cause: err}
	}
	auds, err := parseTokenAudience(wire.Aud)
	if err != nil {
		return oidcClaims{}, &ProviderError{Message: "the login provider returned a malformed identity token", Cause: err}
	}
	verified, err := parseTokenBool(wire.EmailVerified)
	if err != nil {
		return oidcClaims{}, &ProviderError{Message: "the login provider returned a malformed identity token", Cause: err}
	}
	return oidcClaims{
		Issuer:        wire.Iss,
		Audiences:     auds,
		Expiry:        wire.Exp,
		NotBefore:     wire.Nbf,
		Nonce:         wire.Nonce,
		Subject:       wire.Sub,
		Email:         strings.ToLower(strings.TrimSpace(wire.Email)),
		EmailVerified: verified,
		Name:          wire.Name,
	}, nil
}

// verifyIDToken validates the JWS signature against the provider's JWKS and
// checks the required claims (R5). The signature is verified even though the
// token comes from the token endpoint over TLS: an OIDC provider can publish
// its key set and tests/spec require rejecting a bad or unsigned token.
func (p *OIDCProvider) verifyIDToken(ctx context.Context, raw string, ep oidcEndpoints, st State) (oidcClaims, error) {
	jws, err := jose.ParseSignedCompact(raw, oidcAllowedAlgorithms)
	if err != nil {
		return oidcClaims{}, &ProviderError{
			Message: "the login provider returned an unsigned or unsupported identity token",
			Cause:   err,
		}
	}
	if len(jws.Signatures) != 1 {
		return oidcClaims{}, providerError("the login provider returned a malformed identity token")
	}
	keys, err := p.signingKeys(ctx, ep.jwksURL, jws.Signatures[0].Header.KeyID)
	if err != nil {
		return oidcClaims{}, err
	}
	var payload []byte
	var verifyErr error
	for _, key := range keys {
		payload, verifyErr = jws.Verify(key)
		if verifyErr == nil {
			break
		}
	}
	if verifyErr != nil || payload == nil {
		return oidcClaims{}, &ProviderError{
			Message: "the login provider returned an identity token with an invalid signature",
			Cause:   verifyErr,
		}
	}
	claims, err := parseOIDCClaims(payload)
	if err != nil {
		return oidcClaims{}, err
	}
	if err := p.checkClaims(claims, st); err != nil {
		return oidcClaims{}, err
	}
	return claims, nil
}

func (p *OIDCProvider) checkClaims(c oidcClaims, st State) error {
	if c.Issuer != p.cfg.IssuerURL {
		return providerError("the login provider returned a token for a different issuer")
	}
	if !audienceContains(c.Audiences, p.cfg.ClientID) {
		return providerError("the login provider returned a token for a different application")
	}
	now := time.Now().Unix()
	if c.Expiry == 0 || now >= c.Expiry {
		return providerError("the login response has expired; try again")
	}
	if c.NotBefore != nil && now < *c.NotBefore {
		return providerError("the login response is not yet valid")
	}
	if st.Nonce == "" || subtle.ConstantTimeCompare([]byte(st.Nonce), []byte(c.Nonce)) != 1 {
		return providerError("the login response has an unexpected nonce")
	}
	if c.Subject == "" {
		return providerError("the login provider returned no account identifier")
	}
	return nil
}

// signingKeys returns candidate keys for kid, refetching the JWKS once when
// the cached set does not contain a matching key (key rotation).
func (p *OIDCProvider) signingKeys(ctx context.Context, jwksURL, kid string) ([]jose.JSONWebKey, error) {
	for attempt := 0; attempt < 2; attempt++ {
		set, err := p.publicKeys(ctx, jwksURL, attempt == 1)
		if err != nil {
			return nil, err
		}
		var keys []jose.JSONWebKey
		for _, key := range set.Keys {
			if key.Use != "" && key.Use != "sig" {
				continue
			}
			if kid != "" && key.KeyID != kid {
				continue
			}
			keys = append(keys, key)
		}
		if len(keys) > 0 {
			return keys, nil
		}
	}
	return nil, providerError("the login provider's signing key was not found")
}

func (p *OIDCProvider) publicKeys(ctx context.Context, jwksURL string, force bool) (jose.JSONWebKeySet, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !force && p.jwksAt != (time.Time{}) && p.jwksURL == jwksURL &&
		time.Since(p.jwksAt) < oidcCacheTTL {
		return p.jwks, nil
	}
	var set jose.JSONWebKeySet
	if err := getJSON(ctx, p.client, jwksURL, "", nil, &set); err != nil {
		return jose.JSONWebKeySet{}, err
	}
	if len(set.Keys) == 0 {
		return jose.JSONWebKeySet{}, providerError("the login provider returned no signing keys")
	}
	p.jwks = set
	p.jwksURL = jwksURL
	p.jwksAt = time.Now()
	return set, nil
}

type oidcUserinfo struct {
	email    string
	verified bool
	name     string
}

// fetchUserinfo reads profile/email claims from the userinfo endpoint when
// the ID token does not carry a verified email. A userinfo response whose sub
// disagrees with the ID token is refused.
func (p *OIDCProvider) fetchUserinfo(ctx context.Context, userinfoURL, accessToken, subject string) (oidcUserinfo, error) {
	var wire struct {
		Sub           string          `json:"sub"`
		Email         string          `json:"email"`
		EmailVerified json.RawMessage `json:"email_verified"`
		Name          string          `json:"name"`
	}
	if err := getJSON(ctx, p.client, userinfoURL, accessToken, nil, &wire); err != nil {
		return oidcUserinfo{}, err
	}
	if wire.Sub != "" && subject != "" && wire.Sub != subject {
		return oidcUserinfo{}, providerError("the login provider returned profile data for a different account")
	}
	verified, err := parseTokenBool(wire.EmailVerified)
	if err != nil {
		return oidcUserinfo{}, &ProviderError{Message: "the login provider returned a malformed profile response", Cause: err}
	}
	return oidcUserinfo{
		email:    strings.ToLower(strings.TrimSpace(wire.Email)),
		verified: verified,
		name:     wire.Name,
	}, nil
}

// audienceContains reports whether the aud claim names clientID.
func audienceContains(audiences []string, clientID string) bool {
	for _, aud := range audiences {
		if aud == clientID {
			return true
		}
	}
	return false
}

func canonicalIssuer(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// oidcHTTPClient bounds every OIDC HTTP call with a timeout and limits
// redirects to http(s) targets.
func oidcHTTPClient(given *http.Client) *http.Client {
	base := given
	if base == nil {
		base = defaultOAuthClient
	}
	c := *base
	if c.Timeout == 0 {
		c.Timeout = oauthHTTPTimeout
	}
	prev := base.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > oidcMaxRedirects {
			return fmt.Errorf("too many redirects")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("redirect to unsupported scheme %q", req.URL.Scheme)
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	return &c
}

// OIDCFactory is the registry entry for the generic OIDC provider. It stays
// disabled until OIDC_ENABLED is true and every required setting is valid;
// Registry.Load logs one warning and installs no /login/oidc route otherwise.
func OIDCFactory() Factory {
	return Factory{
		Type: string(types.OIDCCredential),
		Build: func(src settings.Source) (Provider, error) {
			if !src.GetBool("OIDC_ENABLED") {
				return nil, errors.New("OIDC_ENABLED is not enabled")
			}
			clientCfg, err := oauthClientConfig(src, types.OIDCCredential)
			if err != nil {
				return nil, err
			}
			issuer := canonicalIssuer(src.GetString("OIDC_ISSUER_URL"))
			if issuer == "" {
				return nil, &MissingSettingsError{Names: []string{"OIDC_ISSUER_URL"}}
			}
			if !validHTTPURL(issuer) {
				return nil, errors.New("OIDC_ISSUER_URL must be an http(s) URL")
			}
			endpoints := map[string]string{
				"OIDC_AUTHORIZATION_ENDPOINT": strings.TrimSpace(src.GetString("OIDC_AUTHORIZATION_ENDPOINT")),
				"OIDC_TOKEN_ENDPOINT":         strings.TrimSpace(src.GetString("OIDC_TOKEN_ENDPOINT")),
				"OIDC_USERINFO_ENDPOINT":      strings.TrimSpace(src.GetString("OIDC_USERINFO_ENDPOINT")),
				"OIDC_JWKS_ENDPOINT":          strings.TrimSpace(src.GetString("OIDC_JWKS_ENDPOINT")),
			}
			for name, value := range endpoints {
				if value != "" && !validHTTPURL(value) {
					return nil, fmt.Errorf("%s must be an http(s) URL", name)
				}
			}
			return NewOIDCProvider(OIDCConfig{
				ClientID:     clientCfg.clientID,
				ClientSecret: clientCfg.clientSecret,
				RedirectURL:  clientCfg.redirectURL,
				IssuerURL:    issuer,
				Scopes:       src.GetString("OIDC_SCOPES"),
				AuthURL:      endpoints["OIDC_AUTHORIZATION_ENDPOINT"],
				TokenURL:     endpoints["OIDC_TOKEN_ENDPOINT"],
				UserinfoURL:  endpoints["OIDC_USERINFO_ENDPOINT"],
				JWKSURL:      endpoints["OIDC_JWKS_ENDPOINT"],
				DisplayName:  src.GetString("OIDC_DISPLAY_NAME"),
			}), nil
		},
	}
}
