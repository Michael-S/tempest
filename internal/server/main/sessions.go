package servermain

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

const (
	// sessionValidationTTL bounds how stale a cached "this session is live"
	// answer can be. Revokes ignore it: session.Validator's revoked set is
	// authoritative, so a logout or revoke is visible immediately.
	sessionValidationTTL = 30 * time.Second

	// sessionPurgeRetention is how long a revoked session row survives, for
	// the audit trail. Live sessions are never purged, however old.
	sessionPurgeRetention = 30 * 24 * time.Hour
)

var (
	// errNoSession means the request carried no usable session cookie. It
	// wraps the underlying cookie error.
	errNoSession = errors.New("no user session")

	// errSessionRejected means the cookie unsealed but its session is unknown,
	// revoked, or was deleted. The browser should stop sending it.
	errSessionRejected = errors.New("session is not live")

	// errAccountDisabled means the credential resolved to an account an admin
	// disabled (accounts.disabledAt). Login refuses to mint a session for it;
	// existing sessions are revoked by the disable endpoint.
	errAccountDisabled = errors.New("this account is disabled")
)

// lookupSession is the session.Validator's database fallback: it reports
// whether the sessions row exists and is live, and records the use. It is a
// cache miss, so lastSeenAt is at most one TTL stale; that is the price of not
// writing to SQLite on every asset request.
func (s *server) lookupSession(id string) (string, bool, error) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	row, err := tx.SessionByID(id)
	if errors.Is(err, database.ErrNoSuchSession) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if row.Revoked() {
		return "", false, nil
	}
	if err := tx.TouchSession(id, time.Now()); err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return string(row.AccountID), true, nil
}

// readUserSession unseals the user-session cookie and checks the corresponding
// row. A session id that the database does not know is rejected exactly like a
// revoked one: the table is the authority, not the cookie.
func (s *server) readUserSession(req *http.Request) (session.UserSession, types.AccountID, error) {
	var sess session.UserSession
	if err := session.ReadCookie(s.sessionStore, req, &sess); err != nil {
		return sess, "", fmt.Errorf("%w: %w", errNoSession, err)
	}
	accountID, live, err := s.sessionValidator.Valid(session.IDKey(sess.SessionID))
	if err != nil {
		return sess, "", err
	}
	if !live {
		return sess, "", errSessionRejected
	}
	return sess, types.AccountID(accountID), nil
}

// requireSession is readUserSession plus the response: on failure it writes
// 401, and it deletes a cookie whose session is no longer live so the browser
// stops presenting it.
func (s *server) requireSession(w http.ResponseWriter, req *http.Request) (session.UserSession, types.AccountID, bool) {
	sess, accountID, err := s.readUserSession(req)
	switch {
	case err == nil:
		return sess, accountID, true
	case errors.Is(err, errSessionRejected):
		session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))
	}
	s.log.Debug("request denied: no live user session", "error", err, "url", req.URL)
	http.Error(w, "authentication required", http.StatusUnauthorized)
	return sess, "", false
}

// startSession records a login: it resolves the account behind the credential
// (creating it on first login), writes a sessions row, and returns the cookie
// payload. Every login path must go through it, or logout will not work for
// that session.
func (s *server) startSession(req *http.Request, cred types.Credential) (session.UserSession, types.AccountID, error) {
	sess := session.UserSession{
		SessionID:  session.GenSessionID(),
		Credential: cred,
	}
	now := time.Now()

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		return session.UserSession{}, "", err
	}
	defer tx.Rollback()

	accountID, err := tx.CredentialAccount(cred)
	if err != nil {
		return session.UserSession{}, "", fmt.Errorf("resolving credential: %w", err)
	}
	disabled, err := tx.AccountDisabled(accountID)
	if err != nil {
		return session.UserSession{}, "", fmt.Errorf("checking whether the account is disabled: %w", err)
	}
	if disabled {
		return session.UserSession{}, "", errAccountDisabled
	}
	// M3-08 R2: a login derives organization membership from the account's
	// verified email credentials. This covers the email magic-link path and
	// every later login; provider logins add their verified address in
	// finishLogin. Guest identities have no email credential, so they never
	// join an org.
	emails, err := tx.AccountLoginEmails(accountID)
	if err != nil {
		s.log.Warn("login: reading email credentials for org membership", "error", err)
	} else {
		for _, addr := range emails {
			if _, err := tx.SyncOrgMembership(accountID, addr, now); err != nil {
				s.log.Warn("login: syncing organization membership", "error", err)
			}
		}
	}
	err = tx.CreateSession(database.Session{
		ID:         session.IDKey(sess.SessionID),
		AccountID:  accountID,
		CreatedAt:  now,
		LastSeenAt: now,
		UserAgent:  req.UserAgent(),
		RemoteAddr: req.RemoteAddr,
		CSRFToken:  tokenutil.Gen128Base64(),
	})
	if err != nil {
		return session.UserSession{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return session.UserSession{}, "", err
	}
	return sess, accountID, nil
}

// revokeCurrentSession marks id revoked, resolving the owning account from the
// row itself. Logout calls it; the id is the caller's own, so there is no
// ownership question to ask.
func (s *server) revokeCurrentSession(id string, at time.Time) error {
	tx, err := s.db.BeginWrite()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	row, err := tx.SessionByID(id)
	if errors.Is(err, database.ErrNoSuchSession) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.RevokeSession(id, row.AccountID, at); err != nil {
		return err
	}
	return tx.Commit()
}

// handleLogout implements POST /logout: it revokes the current session, expires
// the cookie, and redirects to the root. It is a POST because SameSite=Strict
// keeps the cookie off cross-site form posts, and a GET logout link would let
// any page log the user out.
//
// Logout is idempotent: an already-invalid session still clears the cookie and
// redirects. A database failure is logged but does not block the redirect; the
// cookie is gone either way.
func (s *server) handleLogout(w http.ResponseWriter, req *http.Request) {
	var sess session.UserSession
	if err := session.ReadCookie(s.sessionStore, req, &sess); err == nil {
		id := session.IDKey(sess.SessionID)
		if err := s.revokeCurrentSession(id, time.Now()); err != nil {
			s.log.Error("logout: revoking session", "error", err)
		} else {
			// In-process authority: every goroutine sees the revoke from
			// here on, even before any cache entry expires.
			s.sessionValidator.MarkRevoked(id)
			// M17-16: drop capabilities handed to the app for this session.
			s.revokeCapabilities(capFilter{sessionID: id})
		}
	}
	session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))
	http.Redirect(w, req, "/", http.StatusSeeOther)
}

// accountSessionJSON is one entry of GET /account/sessions. ID is the full
// session id because POST /account/sessions/{id}/revoke needs it; IDPrefix is
// what the shell displays, so a screenshot does not expose a usable id.
type accountSessionJSON struct {
	ID         string `json:"id"`
	IDPrefix   string `json:"idPrefix"`
	Current    bool   `json:"current"`
	CreatedAt  string `json:"createdAt"`
	LastSeenAt string `json:"lastSeenAt"`
	UserAgent  string `json:"userAgent"`
	RemoteAddr string `json:"remoteAddr"`
}

func sessionIDPrefix(id string) string {
	const n = 8
	if len(id) > n {
		return id[:n]
	}
	return id
}

// handleListSessions implements GET /account/sessions: the caller's live
// sessions, most recently used first. Revoked rows are not listed; they exist
// only for the audit trail.
func (s *server) handleListSessions(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	current := session.IDKey(sess.SessionID)

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("list sessions: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sessions")
		return
	}
	defer tx.Rollback()

	rows, err := tx.ListSessions(accountID)
	if err != nil {
		s.log.Error("list sessions", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sessions")
		return
	}
	out := make([]accountSessionJSON, 0, len(rows))
	var currentEntry *accountSessionJSON
	for _, row := range rows {
		entry := accountSessionJSON{
			ID:         row.ID,
			IDPrefix:   sessionIDPrefix(row.ID),
			Current:    row.ID == current,
			CreatedAt:  row.CreatedAt.UTC().Format(time.RFC3339),
			LastSeenAt: row.LastSeenAt.UTC().Format(time.RFC3339),
			UserAgent:  row.UserAgent,
			RemoteAddr: row.RemoteAddr,
		}
		if entry.Current {
			currentEntry = &entry
			continue
		}
		out = append(out, entry)
	}
	if currentEntry != nil {
		out = append([]accountSessionJSON{*currentEntry}, out...)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

// handleRevokeSession implements POST /account/sessions/{id}/revoke. A session
// that does not belong to the caller is reported as 404, like a nonexistent
// one, so the endpoint cannot be used to probe other accounts.
func (s *server) handleRevokeSession(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	target := mux.Vars(req)["id"]
	current := session.IDKey(sess.SessionID)

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("revoke session: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke session")
		return
	}
	defer tx.Rollback()

	revoked, err := tx.RevokeSession(target, accountID, time.Now())
	if err != nil {
		s.log.Error("revoke session", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke session")
		return
	}
	if !revoked {
		s.writeJSONError(w, http.StatusNotFound, "no such session")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("revoke session: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke session")
		return
	}

	s.sessionValidator.MarkRevoked(target)
	// M17-16: the revoked session's open app capabilities stop working on
	// their next call.
	s.revokeCapabilities(capFilter{sessionID: target})
	isCurrent := target == current
	if isCurrent {
		session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"current": isCurrent})
}

// handleRevokeAllSessions implements POST /account/sessions/revoke-all. It
// keeps the caller's current session; revoking that too is what /logout and
// POST /account/sessions/{id}/revoke are for.
func (s *server) handleRevokeAllSessions(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	current := session.IDKey(sess.SessionID)

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("revoke all sessions: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke sessions")
		return
	}
	defer tx.Rollback()

	// The ids are needed to mark them in the validator, so list first and
	// revoke one by one; the set is tiny.
	rows, err := tx.ListSessions(accountID)
	if err != nil {
		s.log.Error("revoke all sessions: listing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke sessions")
		return
	}
	now := time.Now()
	var revoked []string
	for _, row := range rows {
		if row.ID == current {
			continue
		}
		changed, err := tx.RevokeSession(row.ID, accountID, now)
		if err != nil {
			s.log.Error("revoke all sessions", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not revoke sessions")
			return
		}
		if changed {
			revoked = append(revoked, row.ID)
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("revoke all sessions: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke sessions")
		return
	}
	for _, id := range revoked {
		s.sessionValidator.MarkRevoked(id)
		s.revokeCapabilities(capFilter{sessionID: id})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"revoked": len(revoked)})
}

// csrfToken returns the per-session CSRF token that state-changing admin
// forms must echo back. A session minted before the column existed has none;
// one is generated on first use and stored, so an upgrade does not force a
// re-login just to use the admin pages.
func (s *server) csrfToken(sess session.UserSession) (string, error) {
	id := session.IDKey(sess.SessionID)
	tx, err := s.db.BeginWrite()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	row, err := tx.SessionByID(id)
	if errors.Is(err, database.ErrNoSuchSession) {
		return "", errSessionRejected
	}
	if err != nil {
		return "", err
	}
	if row.CSRFToken != "" {
		return row.CSRFToken, nil
	}
	token := tokenutil.Gen128Base64()
	if err := tx.SetSessionCSRFToken(id, token); err != nil {
		return "", err
	}
	return token, tx.Commit()
}

// checkCSRF verifies the token posted by a state-changing form against the
// caller's session. It must be called before any mutation. On failure it
// writes 403 and returns false; the caller just returns.
func (s *server) checkCSRF(w http.ResponseWriter, req *http.Request, sess session.UserSession) bool {
	want, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("csrf: reading token", "error", err)
		http.Error(w, "could not verify this form", http.StatusInternalServerError)
		return false
	}
	got := req.FormValue("csrf")
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		s.log.Debug("admin: rejected a form with a bad CSRF token", "url", req.URL)
		http.Error(w, "invalid or missing CSRF token; reload the page and try again",
			http.StatusForbidden)
		return false
	}
	return true
}

// writeJSON writes v as the response body. Encoding errors can only come from
// values that cannot fail (the handlers pass maps of strings and slices), so
// they are logged rather than turned into a second status.
func (s *server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.log.Error("writing JSON response", "error", err)
	}
}

func (s *server) writeJSONError(w http.ResponseWriter, status int, msg string) {
	s.writeJSON(w, status, map[string]string{"error": msg})
}
