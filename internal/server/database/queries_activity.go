package database

// This file contains SQL query wrappers for queries_activity.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"database/sql"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ActivityEntry is one row of an account's activity feed (M4-06a), joined with
// the grain title so the shell can group events by grain without a keyring
// sync. Times are Unix seconds; a zero ReadAt means unread.
type ActivityEntry struct {
	ID         int64
	GrainID    types.GrainID
	GrainTitle string
	Path       string
	ThreadPath string
	TypeID     uint16
	Title      string
	Body       string
	CreatedAt  time.Time
	ReadAt     time.Time
}

// NewActivity is one fan-out row to insert: one account's copy of one event.
// ThreadPath is empty when the event is not part of a thread; the column is
// NULL then, so "no thread" is distinguishable from "thread at the grain
// root" only by the caller passing "".
//
// ActorID is the account whose SessionContext posted the event, or empty for
// backgroundActivity (no acting user). Mentioned is true when the app listed
// this recipient with ActivityEvent.User.mentioned; it is what allows the
// email digest to send (M4-06b).
type NewActivity struct {
	GrainID    types.GrainID
	AccountID  types.AccountID
	ActorID    types.AccountID
	Path       string
	ThreadPath string
	TypeID     uint16
	Title      string
	Body       string
	Mentioned  bool
	CreatedAt  time.Time
}

// InsertActivity writes one recipient's copy of an event. The caller decides
// the recipient set (and checks that each one can still see the grain); this
// method only stores a row.
func (tx Tx) InsertActivity(a NewActivity) error {
	var threadPath any
	if a.ThreadPath != "" {
		threadPath = a.ThreadPath
	}
	var actorID any
	if a.ActorID != "" {
		actorID = a.ActorID
	}
	_, err := tx.sqlTx.Exec(
		`INSERT INTO activity
			(grainId, accountId, actorId, path, threadPath, typeId, title, body,
			 mentioned, createdAt)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.GrainID,
		a.AccountID,
		actorID,
		a.Path,
		threadPath,
		a.TypeID,
		a.Title,
		a.Body,
		a.Mentioned,
		a.CreatedAt.Unix(),
	)
	if err != nil {
		return exc.WrapError("InsertActivity", err)
	}
	return nil
}

// activityVisibleTo is the read-side access predicate for the activity feed
// (M4-06a R7): a recipient who lost access to the grain - by revoking a link
// or a grant - must not see its title or path, and a trashed grain's feed is
// not linked to. It repeats the same three sources as AccountGrainPermissions:
// ownership, a live keyring entry, and a named grant. The outer query must
// alias the tables as `activity` and `grains`, and pass the current Unix time
// for the keyring expiry check.
const activityVisibleTo = `
	AND (
		grains.ownerId = activity.accountId
		OR EXISTS (
			SELECT 1 FROM sturdyRefs
			JOIN keyringEntries ON keyringEntries.sha256 = sturdyRefs.sha256
			WHERE sturdyRefs.grainId = activity.grainId
			  AND sturdyRefs.objectId IS NULL
			  AND sturdyRefs.ownerType = 'userkeyring'
			  AND sturdyRefs.owner = activity.accountId
			  AND (sturdyRefs.expires IS NULL OR sturdyRefs.expires > ?)
		)
		OR EXISTS (
			SELECT 1 FROM grants
			WHERE grants.grainId = activity.grainId
			  AND grants.granteeId = activity.accountId
		)
	)`

// ActivityForAccount lists one account's activity, newest first, with
// id > since. A `since` of 0 therefore returns the newest `limit` events,
// which is what the feed page loads; a later poll passes the `next` value the
// previous call returned and receives only what is new. Events whose grain
// was trashed or that the account can no longer access are filtered out
// (R7); a grain deleted for good has no `grains` row and cannot join.
func (tx Tx) ActivityForAccount(accountID types.AccountID, since int64, limit int) ([]ActivityEntry, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT
			activity.id, activity.grainId, grains.title, activity.path,
			activity.threadPath, activity.typeId, activity.title, activity.body,
			activity.createdAt, activity.readAt
		FROM activity
		JOIN grains ON grains.id = activity.grainId
		WHERE activity.accountId = ? AND activity.id > ? AND grains.deletedAt IS NULL`+
			activityVisibleTo+
			` ORDER BY activity.id DESC LIMIT ?`,
		accountID,
		since,
		time.Now().Unix(),
		limit,
	)
	if err != nil {
		return nil, exc.WrapError("ActivityForAccount", err)
	}
	defer func() { _ = rows.Close() }()

	var out []ActivityEntry
	for rows.Next() {
		var (
			a          ActivityEntry
			threadPath sql.NullString
			readAt     sql.NullInt64
			createdAt  int64
		)
		if err := rows.Scan(
			&a.ID, &a.GrainID, &a.GrainTitle, &a.Path, &threadPath,
			&a.TypeID, &a.Title, &a.Body, &createdAt, &readAt,
		); err != nil {
			return nil, exc.WrapError("ActivityForAccount: scan", err)
		}
		a.ThreadPath = threadPath.String
		a.CreatedAt = time.Unix(createdAt, 0)
		if readAt.Valid {
			a.ReadAt = time.Unix(readAt.Int64, 0)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("ActivityForAccount: rows", err)
	}
	return out, nil
}

// UnreadActivityCount counts the account's unread activity that it can still
// see. It is the badge's source of truth; it applies the same read-side filter
// as ActivityForAccount so a revoked recipient's badge drops with its rows.
func (tx Tx) UnreadActivityCount(accountID types.AccountID) (int, error) {
	var n int
	err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*)
		FROM activity
		JOIN grains ON grains.id = activity.grainId
		WHERE activity.accountId = ? AND activity.readAt IS NULL AND grains.deletedAt IS NULL`+
			activityVisibleTo,
		accountID,
		time.Now().Unix(),
	).Scan(&n)
	if err != nil {
		return 0, exc.WrapError("UnreadActivityCount", err)
	}
	return n, nil
}

// MarkActivityRead marks the given rows read for accountID, ignoring ids that
// belong to another account or are already read. It returns the number of rows
// it actually changed.
func (tx Tx) MarkActivityRead(accountID types.AccountID, ids []int64, now time.Time) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(ids)+2)
	args = append(args, now.Unix(), accountID)
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE activity SET readAt = ?
		WHERE accountId = ? AND readAt IS NULL AND id IN (`+
			strings.Join(placeholders, ",")+`)`,
		args...,
	)
	if err != nil {
		return 0, exc.WrapError("MarkActivityRead", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("MarkActivityRead: rows affected", err)
	}
	return int(n), nil
}

// DeleteActivityBeforeBatch deletes at most limit activity rows created
// strictly before cutoff and returns how many went (M18-02). The 90-day
// retention purge loops it, one transaction per batch, to bound how long the
// single writer lock is held. A limit <= 0 deletes nothing.
func (tx Tx) DeleteActivityBeforeBatch(cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	res, err := tx.sqlTx.Exec(
		`DELETE FROM activity WHERE rowid IN
			(SELECT rowid FROM activity WHERE createdAt < ? LIMIT ?)`,
		cutoff.Unix(), limit,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteActivityBeforeBatch", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteActivityBeforeBatch: rows affected", err)
	}
	return int(n), nil
}

// DeleteActivityBefore deletes all activity created strictly before cutoff in
// one unbounded statement and returns how many rows went. Kept for callers
// and tests that want one shot; periodic maintenance uses
// DeleteActivityBeforeBatch instead (M18-02).
func (tx Tx) DeleteActivityBefore(cutoff time.Time) (int, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM activity WHERE createdAt < ?`, cutoff.Unix(),
	)
	if err != nil {
		return 0, exc.WrapError("DeleteActivityBefore", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteActivityBefore: rows affected", err)
	}
	return int(n), nil
}

// ActivityDigestEntry is one row of the email digest (M4-06b): the feed fields
// plus the acting account, because R1 wants the actor's display name in the
// message and ActivityEntry does not carry it.
type ActivityDigestEntry struct {
	ActivityEntry
	ActorID types.AccountID
}

// UnreadMentionsForAccount lists the account's unread mentions, newest first,
// up to limit, for the email digest. It applies the same read-side visibility
// filter as ActivityForAccount: a mention whose grain was trashed or whose
// grant was revoked is not emailed, because the email must never carry
// something the recipient cannot currently view (M4-06b R7 / Pitfalls).
func (tx Tx) UnreadMentionsForAccount(accountID types.AccountID, limit int) ([]ActivityDigestEntry, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT
			activity.id, activity.grainId, grains.title, activity.path,
			activity.threadPath, activity.typeId, activity.title, activity.body,
			activity.actorId, activity.createdAt, activity.readAt
		FROM activity
		JOIN grains ON grains.id = activity.grainId
		WHERE activity.accountId = ? AND activity.mentioned = 1
		  AND activity.readAt IS NULL AND grains.deletedAt IS NULL`+
			activityVisibleTo+
			` ORDER BY activity.id ASC LIMIT ?`,
		accountID,
		time.Now().Unix(),
		limit,
	)
	if err != nil {
		return nil, exc.WrapError("UnreadMentionsForAccount", err)
	}
	defer func() { _ = rows.Close() }()

	var out []ActivityDigestEntry
	for rows.Next() {
		var (
			e          ActivityDigestEntry
			actorID    sql.NullString
			threadPath sql.NullString
			readAt     sql.NullInt64
			createdAt  int64
		)
		if err := rows.Scan(
			&e.ID, &e.GrainID, &e.GrainTitle, &e.Path, &threadPath,
			&e.TypeID, &e.Title, &e.Body, &actorID, &createdAt, &readAt,
		); err != nil {
			return nil, exc.WrapError("UnreadMentionsForAccount: scan", err)
		}
		e.ActorID = types.AccountID(actorID.String)
		e.ThreadPath = threadPath.String
		e.CreatedAt = time.Unix(createdAt, 0)
		if readAt.Valid {
			e.ReadAt = time.Unix(readAt.Int64, 0)
		}
		out = append(out, e)
	}
	return out, exc.WrapError("UnreadMentionsForAccount: rows", rows.Err())
}
