package auth

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"time"

	"zenhack.net/go/tempest/internal/server/session"
)

const (
	// StateTTL is how long a provider redirect may take before the callback
	// is rejected. The browser is also told Max-Age=StateTTL, but the server
	// check is authoritative: a client can replay a cookie.
	StateTTL = 5 * time.Minute

	// stateCookiePathPrefix scopes the cookie to the provider's routes, so
	// it is never sent to the shell, app subdomains, or another provider.
	stateCookiePathPrefix = "/login/"

	// stateCookieNamePrefix is distinct from sandstorm-user-session and from
	// the grain-session cookie; the provider type makes it per-provider.
	stateCookieNamePrefix = "tempest-auth-state-"
)

// CheckState verifies the callback's ?state= value against the sealed cookie.
// It does not reopen the cookie; the caller supplies the values.
func CheckState(want State, issuedAt time.Time, queryValue string, now time.Time) error {
	if want.Value == "" {
		return ErrStateExpired
	}
	if now.Sub(issuedAt) > StateTTL {
		return ErrStateExpired
	}
	if subtle.ConstantTimeCompare([]byte(want.Value), []byte(queryValue)) != 1 {
		return ErrStateMismatch
	}
	return nil
}

// WriteStateCookie seals st into a short-lived SameSite=Lax cookie. Lax, not
// Strict: the callback is a cross-site top-level navigation, and Strict would
// withhold the cookie on the way back from the provider.
//
// The cookie is HttpOnly: JavaScript never needs the state value, and a
// provider page must not be able to read it.
func WriteStateCookie(
	store session.Store,
	w http.ResponseWriter,
	providerType string,
	st State,
	now time.Time,
	isHTTPS bool,
) error {
	payload := session.AuthState{
		ProviderType:   providerType,
		State:          st.Value,
		PKCEVerifier:   st.PKCEVerifier,
		InviteToken:    st.InviteToken,
		Nonce:          st.Nonce,
		GuestAccountID: st.GuestAccountID,
		IssuedAt:       now.Unix(),
	}
	data, err := payload.Seal(store)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is set from isHTTPS, HttpOnly and SameSite are set below
		Name:     payload.CookieName(),
		Value:    data,
		Path:     stateCookiePathPrefix + providerType,
		MaxAge:   int(StateTTL.Seconds()),
		Secure:   isHTTPS,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

// ReadStateCookie unseals the provider's state cookie. The returned State
// carries the invite token; the issued-at time is the server's expiry check
// (the browser may have ignored Max-Age).
func ReadStateCookie(
	store session.Store,
	req *http.Request,
	providerType string,
) (State, time.Time, error) {
	var payload session.AuthState
	payload.ProviderType = providerType
	if err := session.ReadCookie(store, req, &payload); err != nil {
		return State{}, time.Time{}, fmt.Errorf("%w: %w", ErrStateExpired, err)
	}
	if payload.ProviderType != providerType {
		return State{}, time.Time{}, fmt.Errorf("%w: cookie is for provider %q", ErrStateExpired, payload.ProviderType)
	}
	return State{
		Value:          payload.State,
		PKCEVerifier:   payload.PKCEVerifier,
		InviteToken:    payload.InviteToken,
		Nonce:          payload.Nonce,
		GuestAccountID: payload.GuestAccountID,
	}, time.Unix(payload.IssuedAt, 0), nil
}

// ClearStateCookie expires the provider's state cookie. It must use the same
// Path as WriteStateCookie or the browser keeps the original.
func ClearStateCookie(w http.ResponseWriter, providerType string, isHTTPS bool) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is set from isHTTPS, HttpOnly and SameSite are set below
		Name:     stateCookieNamePrefix + providerType,
		Value:    "",
		Path:     stateCookiePathPrefix + providerType,
		MaxAge:   -1,
		Secure:   isHTTPS,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}
