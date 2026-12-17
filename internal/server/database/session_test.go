package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

func newTestSession(id string, account types.AccountID, at time.Time) Session {
	return Session{
		ID:         id,
		AccountID:  account,
		CreatedAt:  at,
		LastSeenAt: at,
		UserAgent:  "Test Browser/1.0",
		RemoteAddr: "192.0.2.1:1234",
	}
}

// TestSessionLifecycle walks a session row through creation, use, revocation
// and deletion, and checks that the ownership filter on revoke holds.
func TestSessionLifecycle(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	now := time.Unix(1_700_000_000, 0)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	require.NoError(t, tx.CreateSession(newTestSession("sess-alice", "id_alice", now)))
	require.NoError(t, tx.Commit())

	// The row comes back with its metadata.
	tx, err = db.Begin()
	require.NoError(t, err)
	got, err := tx.SessionByID("sess-alice")
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_alice"), got.AccountID)
	assert.Equal(t, now, got.CreatedAt)
	assert.Equal(t, now, got.LastSeenAt)
	assert.Equal(t, "Test Browser/1.0", got.UserAgent)
	assert.Equal(t, "192.0.2.1:1234", got.RemoteAddr)
	assert.False(t, got.Revoked())

	// Touch moves lastSeenAt but not createdAt.
	later := now.Add(5 * time.Minute)
	require.NoError(t, tx.TouchSession("sess-alice", later))
	got, err = tx.SessionByID("sess-alice")
	require.NoError(t, err)
	assert.Equal(t, now, got.CreatedAt)
	assert.Equal(t, later, got.LastSeenAt)

	// Unknown ids are reported as such.
	_, err = tx.SessionByID("sess-nope")
	assert.ErrorIs(t, err, ErrNoSuchSession)

	// Bob cannot revoke alice's session; the row is untouched.
	revoked, err := tx.RevokeSession("sess-alice", "id_bob", later)
	require.NoError(t, err)
	assert.False(t, revoked)
	got, err = tx.SessionByID("sess-alice")
	require.NoError(t, err)
	assert.False(t, got.Revoked())

	// Alice can, and a second revoke is a no-op.
	revoked, err = tx.RevokeSession("sess-alice", "id_alice", later)
	require.NoError(t, err)
	assert.True(t, revoked)
	got, err = tx.SessionByID("sess-alice")
	require.NoError(t, err)
	assert.Equal(t, later, got.RevokedAt)

	revoked, err = tx.RevokeSession("sess-alice", "id_alice", later.Add(time.Minute))
	require.NoError(t, err)
	assert.False(t, revoked, "an already-revoked session must not be revoked twice")

	require.NoError(t, tx.Commit())
}

// TestListSessionsHidesRevoked checks that the list the shell shows contains
// only live sessions, most recently used first, and only the caller's.
func TestListSessionsHidesRevoked(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	now := time.Unix(1_700_000_000, 0)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")

	old := newTestSession("sess-old", "id_alice", now)
	old.LastSeenAt = now.Add(-time.Hour)
	fresh := newTestSession("sess-fresh", "id_alice", now)
	fresh.LastSeenAt = now
	gone := newTestSession("sess-gone", "id_alice", now)
	bobs := newTestSession("sess-bob", "id_bob", now)
	for _, s := range []Session{old, fresh, gone, bobs} {
		require.NoError(t, tx.CreateSession(s))
	}
	_, err = tx.RevokeSession("sess-gone", "id_alice", now)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	list, err := tx.ListSessions("id_alice")
	require.NoError(t, err)
	ids := make([]string, len(list))
	for i, s := range list {
		ids[i] = s.ID
	}
	assert.Equal(t, []string{"sess-fresh", "sess-old"}, ids)

	// An account with no sessions gets an empty list, not an error.
	list, err = tx.ListSessions("id_nobody")
	require.NoError(t, err)
	assert.Empty(t, list)
}

// TestRevokeAllSessionsKeepsOne checks the "log out everywhere" query: every
// live session of the account except the kept one is revoked, and other
// accounts are untouched.
func TestRevokeAllSessionsKeepsOne(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	now := time.Unix(1_700_000_000, 0)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	for _, s := range []Session{
		newTestSession("sess-keep", "id_alice", now),
		newTestSession("sess-a", "id_alice", now),
		newTestSession("sess-b", "id_alice", now),
		newTestSession("sess-bob", "id_bob", now),
	} {
		require.NoError(t, tx.CreateSession(s))
	}
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	n, err := tx.RevokeAllSessions("id_alice", "sess-keep", now)
	require.NoError(t, err, "revoke-all")
	assert.Equal(t, int64(2), n)

	for id, wantRevoked := range map[string]bool{
		"sess-keep": false,
		"sess-a":    true,
		"sess-b":    true,
		"sess-bob":  false,
	} {
		row, err := tx.SessionByID(id)
		require.NoError(t, err, id)
		assert.Equal(t, wantRevoked, row.Revoked(), "session %s", id)
	}
}

// TestDeleteSessionsRevokedBefore checks the purge: old revoked rows go, live
// rows and recent revocations stay.
func TestDeleteSessionsRevokedBefore(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	now := time.Unix(1_700_000_000, 0)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	for _, s := range []Session{
		newTestSession("sess-live", "id_alice", now),
		newTestSession("sess-old-revoked", "id_alice", now),
		newTestSession("sess-new-revoked", "id_alice", now),
	} {
		require.NoError(t, tx.CreateSession(s))
	}
	_, err = tx.RevokeSession("sess-old-revoked", "id_alice", now)
	require.NoError(t, err)
	_, err = tx.RevokeSession("sess-new-revoked", "id_alice", now)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	// Cut off between the two revocations by treating "old" as revoked
	// earlier: rewrite its timestamp directly, the way a month of uptime
	// would have.
	_, err = tx.sqlTx.Exec(`UPDATE sessions SET revokedAt = ? WHERE id = ?`,
		now.Add(-31*24*time.Hour).Unix(), "sess-old-revoked")
	require.NoError(t, err)

	n, err := tx.DeleteSessionsRevokedBefore(now.Add(-30 * 24 * time.Hour))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	for id, wantKept := range map[string]bool{
		"sess-live":        true,
		"sess-new-revoked": true,
		"sess-old-revoked": false,
	} {
		_, err := tx.SessionByID(id)
		if wantKept {
			assert.NoError(t, err, "session %s", id)
		} else {
			assert.ErrorIs(t, err, ErrNoSuchSession, "session %s", id)
		}
	}
}
