package session

import (
	"encoding/base64"

	"zenhack.net/go/tempest/internal/capnp/cookie"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

type UserSession struct {
	SessionID  []byte `capnp:"sessionId"`
	Credential types.Credential
}

func GenSessionID() []byte {
	return tokenutil.GenToken()
}

// IDKey returns the sessions-table key for a cookie's SessionID. The cookie
// carries raw random bytes; the database stores base64url text. Every lookup
// must go through this function, or it silently misses.
func IDKey(id []byte) string {
	return base64.RawURLEncoding.EncodeToString(id)
}

func (sess *UserSession) Unseal(store Store, payload Payload) error {
	return unseal(sess, cookie.UserSession_TypeID, store, payload)
}

func (sess UserSession) Seal(store Store) (string, error) {
	return seal(
		sess,
		cookie.UserSession_TypeID,
		cookie.NewRootUserSession,
		store,
	)
}

func (sess UserSession) CookieName() string {
	return "sandstorm-user-session"
}

// IsAnonymous reports whether the session is a guest identity the server
// minted for a visitor who has no login (M2-05). The credential is a real
// credential: it authenticates the session and names an account, but it can
// never be used to log in (its credentials row has login = false).
func (sess UserSession) IsAnonymous() bool {
	return sess.Credential.Type == types.AnonymousCredential
}
