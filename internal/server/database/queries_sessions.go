package database

// This file contains SQL query wrappers for queries_sessions.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"database/sql"
	"errors"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ErrNoSuchSession is returned when a query names a session id that has no
// row. A deleted row behaves exactly like an unknown id: the session is gone.
var ErrNoSuchSession = errors.New("no such session")

// Session is a row in the sessions table: a server-side record of a login.
// The sealed cookie remains the authority on who the caller is; this row says
// whether that cookie is still allowed to act.
//
// RevokedAt is zero while the session is live. A revoked row is never valid
// again and exists only for the audit trail until the purge deletes it.
type Session struct {
	ID         string
	AccountID  types.AccountID
	CreatedAt  time.Time
	LastSeenAt time.Time
	UserAgent  string
	RemoteAddr string
	RevokedAt  time.Time

	// CSRFToken is the per-session token that state-changing HTML forms
	// must echo (M3-07b). Empty for rows written before the column existed;
	// the server generates one on first use (servermain.csrfToken).
	CSRFToken string
}

// Revoked reports whether the session has been logged out or revoked.
func (s Session) Revoked() bool { return !s.RevokedAt.IsZero() }

const sessionColumns = `id, accountId, createdAt, lastSeenAt, userAgent, remoteAddr, revokedAt, csrfToken`

// scanSession reads one row in sessionColumns order.
func scanSession(row interface{ Scan(...any) error }) (Session, error) {
	var (
		id, accountID         string
		createdAt, lastSeenAt int64
		userAgent, remoteAddr string
		revokedAt             sql.NullInt64
		csrfToken             string
	)
	err := row.Scan(&id, &accountID, &createdAt, &lastSeenAt, &userAgent, &remoteAddr, &revokedAt, &csrfToken)
	if err != nil {
		return Session{}, err
	}
	s := Session{
		ID:         id,
		AccountID:  types.AccountID(accountID),
		CreatedAt:  time.Unix(createdAt, 0),
		LastSeenAt: time.Unix(lastSeenAt, 0),
		UserAgent:  userAgent,
		RemoteAddr: remoteAddr,
		CSRFToken:  csrfToken,
	}
	if revokedAt.Valid {
		s.RevokedAt = time.Unix(revokedAt.Int64, 0)
	}
	return s, nil
}

// CreateSession records a new login. id is the base64url text form of the
// cookie's session id (session.IDKey); the caller has already resolved the
// account.
func (tx Tx) CreateSession(s Session) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO sessions (id, accountId, createdAt, lastSeenAt, userAgent, remoteAddr, csrfToken)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.ID,
		s.AccountID,
		s.CreatedAt.Unix(),
		s.LastSeenAt.Unix(),
		s.UserAgent,
		s.RemoteAddr,
		s.CSRFToken,
	)
	return exc.WrapError("CreateSession", err)
}

// SetSessionCSRFToken stores the token for an existing session. It is called
// for rows minted before the column existed; new sessions get theirs at
// creation.
func (tx Tx) SetSessionCSRFToken(id, token string) error {
	res, err := tx.sqlTx.Exec(
		`UPDATE sessions SET csrfToken = ? WHERE id = ?`, token, id)
	if err != nil {
		return exc.WrapError("SetSessionCSRFToken", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetSessionCSRFToken", err)
	}
	if n == 0 {
		return ErrNoSuchSession
	}
	return nil
}

// SessionByID returns the session row with the given id, or ErrNoSuchSession.
func (tx Tx) SessionByID(id string) (Session, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+sessionColumns+` FROM sessions WHERE id = ?`, id)
	s, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNoSuchSession
	}
	return s, exc.WrapError("SessionByID", err)
}

// TouchSession records that the session was used at at. It deliberately does
// not filter on revokedAt: a revoked session that is still being presented is
// not "active", but a broken timestamp is not worth failing the caller over,
// and the validity check decides whether the request proceeds.
func (tx Tx) TouchSession(id string, at time.Time) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE sessions SET lastSeenAt = ? WHERE id = ?`, at.Unix(), id)
	return exc.WrapError("TouchSession", err)
}

// RevokeSession marks one of accountID's live sessions revoked. It reports
// whether a row changed; an unknown id, another account's session, and an
// already-revoked session all report false.
func (tx Tx) RevokeSession(id string, accountID types.AccountID, at time.Time) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE sessions SET revokedAt = ?
		WHERE id = ? AND accountId = ? AND revokedAt IS NULL`,
		at.Unix(), id, accountID)
	if err != nil {
		return false, exc.WrapError("RevokeSession", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("RevokeSession", err)
	}
	return n > 0, nil
}

// RevokeAllSessions revokes every live session of accountID except keepID (the
// caller's own session, which it keeps). It returns the number revoked.
func (tx Tx) RevokeAllSessions(accountID types.AccountID, keepID string, at time.Time) (int64, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE sessions SET revokedAt = ?
		WHERE accountId = ? AND id != ? AND revokedAt IS NULL`,
		at.Unix(), accountID, keepID)
	if err != nil {
		return 0, exc.WrapError("RevokeAllSessions", err)
	}
	return res.RowsAffected()
}

// ListSessions returns accountID's live sessions, most recently used first.
// Revoked rows are not listed: the page shows the sessions that can still act.
func (tx Tx) ListSessions(accountID types.AccountID) ([]Session, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+sessionColumns+` FROM sessions
		WHERE accountId = ? AND revokedAt IS NULL
		ORDER BY lastSeenAt DESC, createdAt DESC, id`,
		accountID)
	if err != nil {
		return nil, exc.WrapError("ListSessions", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, exc.WrapError("ListSessions", err)
		}
		ret = append(ret, s)
	}
	return ret, exc.WrapError("ListSessions", rows.Err())
}

// DeleteSessionsRevokedBeforeBatch deletes at most limit session rows revoked
// before cutoff and returns how many were removed (M18-02). Live rows are
// never touched, however old. A limit <= 0 deletes nothing.
func (tx Tx) DeleteSessionsRevokedBeforeBatch(cutoff time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	res, err := tx.sqlTx.Exec(
		`DELETE FROM sessions WHERE rowid IN
			(SELECT rowid FROM sessions
			 WHERE revokedAt IS NOT NULL AND revokedAt < ? LIMIT ?)`,
		cutoff.Unix(), limit)
	if err != nil {
		return 0, exc.WrapError("DeleteSessionsRevokedBeforeBatch", err)
	}
	return res.RowsAffected()
}

// DeleteSessionsRevokedBefore deletes all rows revoked before cutoff in one
// unbounded statement and returns how many were removed. Kept for callers and
// tests that want one shot; periodic maintenance uses
// DeleteSessionsRevokedBeforeBatch instead (M18-02).
func (tx Tx) DeleteSessionsRevokedBefore(cutoff time.Time) (int64, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM sessions WHERE revokedAt IS NOT NULL AND revokedAt < ?`,
		cutoff.Unix())
	if err != nil {
		return 0, exc.WrapError("DeleteSessionsRevokedBefore", err)
	}
	return res.RowsAffected()
}
