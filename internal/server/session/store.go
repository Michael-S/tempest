package session

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/pogs"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/util/exn"
)

type Store struct {
	// sealing is always the first configured key: new cookies are sealed
	// with the current key.
	sealing capnpAEAD

	// unsealing holds every configured key, current first. Accepting the old
	// key keeps cookies minted before a rotation valid until they expire.
	unsealing []capnpAEAD
}

func GetKeys() (keys [][32]byte, err error) {
	// NOTE: rotation is manual: move the old current key (bytes 0-31) to
	// slot 1 (bytes 32-63) in <localstatedir>/sandstorm/session-key by hand.
	// A --rotate-session-key command was deferred in M5-05b and is recorded
	// as an accepted risk in doc/hardening.md; NewStore's two-key window
	// supports a manual rotation.
	path := config.Localstatedir + "/sandstorm/session-key"
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		data = make([]byte, 64)
		rand.Read(data)
		err = os.WriteFile(path, data, 0600)
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	ret := make([][32]byte, 2)
	copy(ret[0][:], data[:32])
	copy(ret[1][:], data[32:])
	return ret, nil
}

// NewStore returns a Store that seals with keys[0] and can unseal with any of
// keys. GetKeys returns two keys so a manual rotation can move the old current
// key to slot 1 (the CLI rotation command was deferred in M5-05b; see
// doc/hardening.md accepted risks).
func NewStore(keys [][32]byte) Store {
	if len(keys) == 0 {
		panic("session.NewStore: no keys")
	}
	store := Store{sealing: newCapnpAEAD(keys[0])}
	for _, key := range keys {
		store.unsealing = append(store.unsealing, newCapnpAEAD(key))
	}
	return store
}

// sturdyRefTokenAD separates sealed sturdy-ref tokens from every other use of
// the session key, so a token sealed here cannot be opened as a cookie.
var sturdyRefTokenAD = []byte("tempest/sturdyref-token/v1")

// SealToken encrypts a bearer token for storage in the database, under the
// current sealing key. The result is not usable without that key, so a
// database leak alone does not hand out restorable capabilities.
func (s Store) SealToken(token []byte) ([]byte, error) {
	ciphertext := s.sealing.sealBytes(token, sturdyRefTokenAD)
	return ciphertext, nil
}

// UnsealToken decrypts a token sealed by SealToken. Any configured key is
// accepted, so tokens stored before a key rotation keep working.
func (s Store) UnsealToken(payload []byte) ([]byte, error) {
	var err error
	for _, aead := range s.unsealing {
		var token []byte
		token, err = aead.openBytes(payload, sturdyRefTokenAD)
		if err == nil {
			return token, nil
		}
	}
	return nil, err
}

type Payload struct {
	CookieName string
	Data       string

	// MaxAge is the cookie lifetime in seconds. Zero means a browser-session
	// cookie (the default for every cookie except a guest identity).
	MaxAge int
}

func (p Payload) ToCookie(isHttps bool) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // Secure is set from isHttps, HttpOnly and SameSite are set below
		Name:     p.CookieName,
		Value:    p.Data,
		Path:     "/",
		MaxAge:   p.MaxAge,
		Secure:   isHttps,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

// unsealCapnp tries every configured key, newest first. A cookie sealed before
// a rotation is accepted by the old key.
func (s Store) unsealCapnp(buf []byte, typeId uint64) (*capnp.Message, error) {
	var lastErr error
	for _, aead := range s.unsealing {
		msg, err := aead.unsealCapnp(buf, typeId)
		if err == nil {
			return msg, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func unseal(val any, typeId uint64, store Store, payload Payload) error {
	return exn.Try0(func(throw exn.Thrower) {
		buf, err := hex.DecodeString(payload.Data)
		throw(err)
		msg, err := store.unsealCapnp(buf, typeId)
		throw(err)
		root, err := msg.Root()
		throw(err)
		throw(pogs.Extract(val, typeId, root.Struct()))
	})
}

func seal[T ~capnp.StructKind, U any](
	val U,
	typeId uint64,
	NewRoot func(*capnp.Segment) (T, error),
	store Store,
) (string, error) {
	return exn.Try(func(throw exn.Thrower) string {
		msg, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
		throw(err)
		root, err := NewRoot(seg)
		throw(err)
		throw(pogs.Insert(typeId, capnp.Struct(root), &val))
		return hex.EncodeToString(store.sealing.sealCapnp(msg, typeId))
	})
}

type CookieReader interface {
	Unseal(Store, Payload) error
	CookieName() string
}

type CookieWriter interface {
	Seal(Store) (string, error)
	CookieName() string
}

func ReadCookie[T CookieReader](store Store, req *http.Request, val T) error {
	c, err := req.Cookie(val.CookieName())
	if err != nil {
		return err
	}
	return val.Unseal(store, Payload{
		CookieName: c.Name,
		Data:       c.Value,
	})
}

// ClearCookie expires the named cookie. The attributes match ToCookie so the
// browser recognises it as the same cookie; MaxAge < 0 deletes it.
func ClearCookie(w http.ResponseWriter, name string, isHTTPS bool) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is set from isHTTPS, HttpOnly and SameSite are set below
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   isHTTPS,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// WriteCookie seals val and sets it as a cookie. isHTTPS must reflect the
// scheme the client used (see HTTPConfig.isHTTPS); req.URL.Scheme is empty on
// server requests, which is why the caller decides rather than this function.
func WriteCookie[T CookieWriter](store Store, w http.ResponseWriter, val T, isHTTPS bool) error {
	return WriteCookieMaxAge(store, w, val, isHTTPS, 0)
}

// WriteCookieMaxAge is WriteCookie with an explicit lifetime in seconds. A
// guest identity uses it so a visitor who opened a share link keeps access
// after closing the browser; every login cookie stays a session cookie.
func WriteCookieMaxAge[T CookieWriter](
	store Store,
	w http.ResponseWriter,
	val T,
	isHTTPS bool,
	maxAge int,
) error {
	data, err := val.Seal(store)
	if err != nil {
		return err
	}
	http.SetCookie(w, Payload{
		CookieName: val.CookieName(),
		Data:       data,
		MaxAge:     maxAge,
	}.ToCookie(isHTTPS))
	return nil
}
