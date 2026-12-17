package database

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

func createInviteForTest(t *testing.T, tx Tx, role types.Role, expires time.Time) []byte {
	t.Helper()
	token := tokenutil.Gen128Base64()
	hash := tokenutil.HashToken(token)
	require.NoError(t, tx.CreateInvite(Invite{
		TokenHash: hash,
		Role:      role,
		CreatedAt: time.Now(),
		ExpiresAt: expires,
	}))
	return hash
}

// TestInviteTokenNotStoredInPlaintext covers M3-02 R1: the table keeps the
// sha256, so a database leak does not yield a usable invite link.
func TestInviteTokenNotStoredInPlaintext(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	token := tokenutil.Gen128Base64()
	hash := tokenutil.HashToken(token)

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.CreateInvite(Invite{
		TokenHash: hash,
		Role:      types.RoleUser,
		CreatedAt: time.Now(),
	}))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	var stored []byte
	require.NoError(t, tx.sqlTx.QueryRow(`SELECT tokenHash FROM invites`).Scan(&stored))
	assert.Equal(t, hash, stored)
	assert.NotEqual(t, []byte(token), stored, "the plaintext token must never be stored")
}

func TestInviteRedeemReturnsRole(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, "id_alice")
	hash := createInviteForTest(t, tx, types.RoleAdmin, time.Time{})

	role, err := tx.RedeemInvite(hash, "id_alice", time.Now())
	require.NoError(t, err)
	assert.Equal(t, types.RoleAdmin, role)

	inv, err := tx.InviteByToken(hash)
	require.NoError(t, err)
	assert.True(t, inv.Used())
	assert.Equal(t, types.AccountID("id_alice"), inv.UsedBy)
}

// TestInviteSingleUse covers M3-02 R3: only one caller can flip the row, and
// a second redemption fails rather than creating a second account.
func TestInviteSingleUse(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	hash := createInviteForTest(t, tx, types.RoleUser, time.Time{})

	_, err = tx.RedeemInvite(hash, "id_alice", time.Now())
	require.NoError(t, err)

	_, err = tx.RedeemInvite(hash, "id_bob", time.Now())
	assert.ErrorIs(t, err, ErrInviteUsed)
}

func TestExpiredInviteRejected(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, "id_alice")
	hash := createInviteForTest(t, tx, types.RoleUser, time.Now().Add(-time.Minute))

	_, err = tx.RedeemInvite(hash, "id_alice", time.Now())
	assert.ErrorIs(t, err, ErrInviteExpired)
}

func TestInviteRevokedCannotRedeem(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, "id_alice")
	hash := createInviteForTest(t, tx, types.RoleUser, time.Time{})

	deleted, err := tx.RevokeInvite(hash)
	require.NoError(t, err)
	assert.True(t, deleted)

	_, err = tx.RedeemInvite(hash, "id_alice", time.Now())
	assert.ErrorIs(t, err, ErrNoSuchInvite)

	deleted, err = tx.RevokeInvite(hash)
	require.NoError(t, err)
	assert.False(t, deleted, "revoking twice is not an error")
}

// TestInviteNeverExpires pins the NULL expiresAt convention: a zero time must
// not be read as "expired in 1970".
func TestInviteNeverExpires(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, "id_alice")
	hash := createInviteForTest(t, tx, types.RoleUser, time.Time{})

	inv, err := tx.InviteByToken(hash)
	require.NoError(t, err)
	assert.True(t, inv.ExpiresAt.IsZero())
	assert.False(t, inv.Expired(time.Now()))
	assert.False(t, errors.Is(err, ErrInviteExpired))
}
