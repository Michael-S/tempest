package session

import (
	"zenhack.net/go/tempest/internal/capnp/cookie"
)

// AuthState is the payload of a login provider's short-lived state cookie.
// It carries the CSRF state value, the PKCE verifier, and an invite token
// through the provider redirect. It is sealed with the same session store as
// the user-session cookie, so an attacker cannot forge a state value.
//
// The cookie name is per provider: two login attempts in different tabs (or
// against different providers) must not overwrite each other's state.
type AuthState struct {
	ProviderType   string `capnp:"providerType"`
	State          string `capnp:"state"`
	PKCEVerifier   string `capnp:"pkceVerifier"`
	InviteToken    string `capnp:"inviteToken"`
	Nonce          string `capnp:"nonce"`
	GuestAccountID string `capnp:"guestAccountId"`
	IssuedAt       int64  `capnp:"issuedAt"`
}

func (s *AuthState) Unseal(store Store, payload Payload) error {
	return unseal(s, cookie.AuthState_TypeID, store, payload)
}

func (s AuthState) Seal(store Store) (string, error) {
	return seal(
		s,
		cookie.AuthState_TypeID,
		cookie.NewRootAuthState,
		store,
	)
}

// CookieName includes the provider type so that per-provider state cookies
// never collide. The caller must set ProviderType before reading.
func (s AuthState) CookieName() string {
	return "tempest-auth-state-" + s.ProviderType
}
