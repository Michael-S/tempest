// Package auth defines the login-provider framework: a narrow Provider
// interface, a registry that installs /login/<type> routes, and the
// short-lived state cookie that carries CSRF state and PKCE data through the
// provider redirect.
//
// A provider is a Go type registered at startup. Adding Google or GitHub is
// therefore a new file plus one registration, not a new set of handlers.
//
// The dev login (/login/dev) is deliberately not a provider: it is a
// development backdoor, not an authentication protocol. The email
// magic-link flow (/login/email/{token}) also keeps its existing two-phase
// routes: it has no redirect to a third party, so fitting it into
// LoginURL/HandleCallback would add a state machine without removing any
// code. Both are documented exceptions here.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/settings"
)

// A State is the per-attempt data carried through a provider redirect. It is
// random, short-lived, and stored server-side only as the sealed state
// cookie.
type State struct {
	// Value is echoed by the provider as ?state=. It is compared on the
	// callback, which is what stops an attacker from feeding the victim a
	// callback for an attacker-controlled login.
	Value string

	// PKCEVerifier is the RFC 7636 code verifier. Its S256 challenge is
	// sent to the provider by LoginURL; the verifier never leaves the
	// sealed cookie until the token exchange.
	PKCEVerifier string

	// InviteToken is set when the login started from an invite link. The
	// callback applies it to the account it creates.
	InviteToken string

	// Nonce is the OpenID Connect nonce sent to the provider and compared
	// with the ID token's `nonce` claim. It is unused by other providers.
	Nonce string

	// GuestAccountID is set when the login started with a guest-conversion
	// intent (M17-21). It is the guest account id the server resolved from
	// the live guest session, carried through the provider redirect.
	GuestAccountID string
}

// A Result is what a provider returns after validating its callback. The
// credential must be a stable provider subject, never an email address (which
// can change).
//
// Email, when non-empty, must be an address the provider has verified in this
// callback. The framework uses it only to link a first login to an existing
// account; a provider that cannot verify the address must leave Email empty.
type Result struct {
	Credential  types.Credential
	DisplayName string
	Email       string

	// Groups are the directory groups the provider found for the user
	// (LDAP). The server maps them to a role on every login; providers
	// without a group concept leave this nil.
	Groups []string
}

// A Provider is one login protocol. Implementations must be safe for
// concurrent use: a Provider is registered once and shared by all requests.
type Provider interface {
	// Type is the credential type this provider writes, and the {type} in
	// /login/{type}. It must be non-empty and stable.
	Type() string

	// LoginURL returns the URL to redirect the user to, plus the state
	// value to store. The state's Value and PKCEVerifier are already
	// populated by the caller; LoginURL only renders them into the URL.
	LoginURL(state State) (url string, err error)

	// HandleCallback validates the provider's response (including the
	// code exchange, when applicable) and returns the credential plus any
	// profile data to apply on first login. state is the value from the
	// sealed cookie, so it can be trusted for PKCE and invite data.
	HandleCallback(r *http.Request, state State) (Result, error)
}

// A DisplayNamer is a Provider with a configured human-readable label (the
// generic OIDC provider uses OIDC_DISPLAY_NAME). Callers fall back to the
// provider type when a provider does not implement it.
type DisplayNamer interface {
	DisplayName() string
}

// A FormProvider is an optional Provider extension for a login protocol that
// is submitted through an HTML form instead of a redirect (LDAP). The
// framework installs GET /login/<type> to render the form and POST
// FormAction() to validate it; redirect providers are unchanged.
type FormProvider interface {
	Provider

	// FormAction is the local path the login form posts to, e.g.
	// "/login/ldap". It must start with "/".
	FormAction() string

	// HandleForm validates a submitted form (for LDAP, the username and
	// password the user entered) and returns the credential plus profile
	// data. A returned *ProviderError's Message is shown to the user.
	HandleForm(r *http.Request, state State) (Result, error)
}

// A CallbackMethodProvider is an optional Provider extension for a protocol
// whose callback arrives as an HTTP POST rather than a GET redirect (SAML's
// HTTP-POST binding). installAuthRoutes registers /login/<type>/callback with
// this method instead of GET.
type CallbackMethodProvider interface {
	Provider

	// CallbackMethod is the HTTP method the callback route accepts (for
	// example http.MethodPost). Empty means GET.
	CallbackMethod() string
}

// A CallbackStateProvider is an optional Provider extension for a protocol
// whose callback carries the CSRF state value somewhere other than the query
// string (SAML carries it in the RelayState form field). The value is still
// compared against the sealed state cookie by CheckState.
type CallbackStateProvider interface {
	Provider

	// CallbackState returns the state value from the callback request. It
	// may parse the form; the framework wraps POST bodies in a size limit
	// before calling it.
	CallbackState(r *http.Request) string
}

// A MetadataProvider is an optional Provider extension for a protocol with a
// public metadata document (SAML SP metadata). installAuthRoutes registers
// MetadataPath() on the root host and serves it with ServeMetadata.
type MetadataProvider interface {
	Provider

	// MetadataPath is the local path of the metadata document, e.g.
	// "/saml/metadata". It must start with "/".
	MetadataPath() string

	// ServeMetadata writes the provider's metadata document.
	ServeMetadata(w http.ResponseWriter, r *http.Request)
}

// A StartupWarner is an optional Provider that logs one warning when it is
// registered, for a configuration that works but weakens security (LDAP
// without TLS). Registry.Load calls it once after registering the provider.
type StartupWarner interface {
	LogStartupWarning(lg *slog.Logger)
}

// Registry is the set of providers whose routes are installed. It is safe for
// concurrent use, though registration normally happens once at startup.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
}

func NewRegistry() *Registry {
	return &Registry{providers: make(map[string]Provider)}
}

// Register adds p under its Type. Registering two providers with the same type
// is a startup programming error, so it panics rather than silently picking
// one.
func (r *Registry) Register(p Provider) {
	t := p.Type()
	if t == "" {
		panic("auth: provider has empty Type()")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.providers[t]; ok {
		panic("auth: duplicate provider type: " + t)
	}
	r.providers[t] = p
}

// Get returns the provider registered under t.
func (r *Registry) Get(t string) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[t]
	return p, ok
}

// All returns every registered provider, sorted by type so route installation
// is deterministic.
func (r *Registry) All() []Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ret := make([]Provider, 0, len(r.providers))
	for _, p := range r.providers {
		ret = append(ret, p)
	}
	sort.Slice(ret, func(i, j int) bool {
		return ret[i].Type() < ret[j].Type()
	})
	return ret
}

// A Factory builds a provider from the layered settings source. It exists so
// that a provider whose configuration is absent is skipped, with one warning,
// instead of making every provider read settings at request time or panic at
// startup.
type Factory struct {
	// Type is the credential type, used in the warning when Build fails.
	Type string

	// Build constructs the provider. Return a *MissingSettingsError (or
	// any error) when required settings are absent; the registry will not
	// register the provider.
	Build func(settings.Source) (Provider, error)
}

// MissingSettingsError reports settings that must be present for a provider
// to be usable. Names are the schema names, e.g. GOOGLE_CLIENT_ID.
type MissingSettingsError struct {
	Names []string
}

func (e *MissingSettingsError) Error() string {
	return strings.Join(e.Names, ", ") + " not set"
}

// Load builds and registers each factory whose settings are complete. A
// factory that returns an error is skipped and logs exactly one warning, e.g.
// "google login disabled: GOOGLE_CLIENT_ID not set".
func (r *Registry) Load(src settings.Source, lg *slog.Logger, factories ...Factory) {
	for _, f := range factories {
		p, err := f.Build(src)
		if err != nil {
			lg.Warn(fmt.Sprintf("%s login disabled: %v", f.Type, err))
			continue
		}
		if p == nil {
			lg.Warn(fmt.Sprintf("%s login disabled: factory returned no provider", f.Type))
			continue
		}
		if p.Type() != f.Type {
			lg.Warn(fmt.Sprintf("%s login disabled: factory built provider type %q", f.Type, p.Type()))
			continue
		}
		r.Register(p)
		if w, ok := p.(StartupWarner); ok {
			w.LogStartupWarning(lg)
		}
	}
}

// ErrStateMismatch means the callback's state parameter does not match the
// sealed cookie. ErrStateExpired means the cookie is older than StateTTL or
// carries no state value.
var (
	ErrStateMismatch = errors.New("login state does not match")
	ErrStateExpired  = errors.New("login attempt expired; start again")
)

// NewState returns fresh random state for one login attempt. inviteToken is
// carried through the redirect unchanged and may be empty.
func NewState(inviteToken string) (State, error) {
	value, err := randomBase64(32)
	if err != nil {
		return State{}, err
	}
	verifier, err := randomBase64(32)
	if err != nil {
		return State{}, err
	}
	nonce, err := randomBase64(32)
	if err != nil {
		return State{}, err
	}
	return State{Value: value, PKCEVerifier: verifier, InviteToken: inviteToken, Nonce: nonce}, nil
}

// PKCEChallenge is the S256 code challenge for the state's verifier.
func (s State) PKCEChallenge() string {
	sum := sha256.Sum256([]byte(s.PKCEVerifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func randomBase64(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
