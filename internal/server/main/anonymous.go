package servermain

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

const (
	// anonymousAccountLimit is how many new guest identities one remote IP
	// may create per anonymousAccountWindow. Anonymous account creation is
	// an unauthenticated write, so it needs a speed bump; a returning guest
	// presents a cookie and never reaches this.
	anonymousAccountLimit  = 10
	anonymousAccountWindow = time.Hour

	// anonymousSessionMaxAge is the cookie lifetime for a guest identity,
	// in seconds (30 days). It is the only cookie that survives closing the
	// browser: a guest who opened a share link should still see the grain
	// tomorrow. Logins stay session cookies.
	anonymousSessionMaxAge = 30 * 24 * 60 * 60
)

// errAnonymousRateLimited is returned when one address has minted too many
// guest identities. It maps to 429.
var errAnonymousRateLimited = errors.New(
	"too many guest sessions from this address; try again later",
)

// newAnonymousCredential returns a credential for a brand-new guest identity.
// The scoped id is random and never reused; the cookie is the only place it
// is stored, so losing the cookie loses the identity.
func newAnonymousCredential() types.Credential {
	return types.Credential{
		Type:     types.AnonymousCredential,
		ScopedID: tokenutil.Gen128Base64(),
	}
}

// anonymousDisplayName renders R4's name: "Anonymous" plus a short suffix
// derived from the account id, so two guests in one app's user list are
// distinguishable without exposing the id itself.
func anonymousDisplayName(accountID types.AccountID) string {
	const suffixLen = 6
	id := string(accountID)
	if len(id) > suffixLen {
		id = id[:suffixLen]
	}
	return "Anonymous " + id
}

// remoteIP returns the host part of the request's RemoteAddr. Behind a proxy
// this is the proxy; X-Forwarded-For is deliberately not consulted, because
// it is client-controlled unless a trusted proxy rewrites it.
func remoteIP(req *http.Request) string {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		return req.RemoteAddr
	}
	return host
}

// mintAnonymousSession creates a guest identity and records a session for it:
// it writes the account (visitor role, "Anonymous <suffix>" profile) and a
// non-login anonymous credential, then goes through startSession so the
// revocation machinery has a row, and sets the 30-day cookie.
//
// This is the only place anonymous accounts are created. It is called from
// the /_capnp-api handler when the request carries no live user session, not
// from asset requests: a page load touches dozens of assets and would mint
// dozens of accounts.
func (s *server) mintAnonymousSession(
	w http.ResponseWriter,
	req *http.Request,
) (session.UserSession, error) {
	if !s.anonLimiter.Allow(remoteIP(req)) {
		s.log.Debug("guest session refused: rate limit",
			"remoteAddr", req.RemoteAddr,
		)
		return session.UserSession{}, errAnonymousRateLimited
	}

	cred := newAnonymousCredential()
	accountID := types.AccountID(tokenutil.Gen128Base64())

	profile, err := buildProfile(
		anonymousDisplayName(accountID), "", identity.Profile_Pronouns_neutral,
	)
	if err != nil {
		return session.UserSession{}, fmt.Errorf("building guest profile: %w", err)
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		return session.UserSession{}, err
	}
	defer tx.Rollback()
	if err := tx.AddAnonymousAccount(accountID, profile, cred); err != nil {
		return session.UserSession{}, fmt.Errorf("creating guest account: %w", err)
	}
	// Commit before startSession: its credential lookup must see the row,
	// or it would create a second (login) account for the same credential.
	if err := tx.Commit(); err != nil {
		return session.UserSession{}, err
	}

	sess, _, err := s.startSession(req, cred)
	if err != nil {
		return session.UserSession{}, fmt.Errorf("starting guest session: %w", err)
	}
	if err := session.WriteCookieMaxAge(
		s.sessionStore, w, sess, s.cfg.HTTP.isHTTPS(req), anonymousSessionMaxAge,
	); err != nil {
		return session.UserSession{}, fmt.Errorf("writing guest session cookie: %w", err)
	}

	s.log.Debug("guest session created",
		"account", string(accountID),
		"remoteAddr", req.RemoteAddr,
	)
	return sess, nil
}
