package session

import (
	"time"

	"zenhack.net/go/tempest/internal/capnp/cookie"
)

const (
	// ConversionIntentTTL is how long a recorded guest-conversion intent may
	// be used by a login. The cookie carries a Max-Age hint, but the server
	// checks issuedAt itself.
	ConversionIntentTTL = 15 * time.Minute

	// PendingConversionTTL is how long the confirmation page may be used after
	// a login carried the guest through.
	PendingConversionTTL = 15 * time.Minute
)

// ConvertIntent is the sealed cookie a guest's "Save your progress" action
// writes (M17-21): it names the live guest account the visitor asked to keep
// across the coming login. It only ever records an id the server resolved
// from the live guest session.
type ConvertIntent struct {
	GuestAccountID string `capnp:"guestAccountId"`
	IssuedAt       int64  `capnp:"issuedAt"`
}

func (c *ConvertIntent) Unseal(store Store, payload Payload) error {
	return unseal(c, cookie.ConvertIntent_TypeID, store, payload)
}

func (c ConvertIntent) Seal(store Store) (string, error) {
	return seal(
		c,
		cookie.ConvertIntent_TypeID,
		cookie.NewRootConvertIntent,
		store,
	)
}

func (c ConvertIntent) CookieName() string {
	return "tempest-convert-intent"
}

// PendingConversion is the sealed cookie written after a login completes with
// guest intent. It is bound to the target account so another account cannot
// confirm or cancel it.
type PendingConversion struct {
	GuestAccountID  string `capnp:"guestAccountId"`
	TargetAccountID string `capnp:"targetAccountId"`
	TargetCreated   bool   `capnp:"targetCreated"`
	IssuedAt        int64  `capnp:"issuedAt"`
}

func (p *PendingConversion) Unseal(store Store, payload Payload) error {
	return unseal(p, cookie.PendingConversion_TypeID, store, payload)
}

func (p PendingConversion) Seal(store Store) (string, error) {
	return seal(
		p,
		cookie.PendingConversion_TypeID,
		cookie.NewRootPendingConversion,
		store,
	)
}

func (p PendingConversion) CookieName() string {
	return "tempest-conversion-pending"
}
