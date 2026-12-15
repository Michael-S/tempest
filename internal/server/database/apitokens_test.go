package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testAPITokenHash(b byte) []byte {
	h := make([]byte, 32)
	for i := range h {
		h[i] = b
	}
	return h
}

// TestAPITokenCRUD covers the queries behind M6-03a: insert, lookup by hash,
// the account listing (newest first, revoked omitted), revocation scoped to
// the owner, and the last-used touch M6-03b will call.
func TestAPITokenCRUD(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now().Truncate(time.Second)
		grainHash := testAPITokenHash(0x11)
		wideHash := testAPITokenHash(0x22)

		require.NoError(t, tx.AddAPIToken(APIToken{
			TokenHash:   grainHash,
			AccountID:   "id_alice",
			GrainID:     "grain123",
			Label:       "grain token",
			Permissions: []bool{true, false},
			Delivery:    APITokenDeliveryHost,
			CreatedAt:   now,
		}))
		require.NoError(t, tx.AddAPIToken(APIToken{
			TokenHash:   wideHash,
			AccountID:   "id_alice",
			Label:       "account token",
			Permissions: nil,
			Delivery:    APITokenDeliveryBearer,
			CreatedAt:   now.Add(time.Second),
		}))

		grainTok, err := tx.APITokenByHash(grainHash)
		require.NoError(t, err)
		assert.Equal(t, grainHash, grainTok.TokenHash)
		assert.Equal(t, "id_alice", string(grainTok.AccountID))
		assert.Equal(t, "grain123", string(grainTok.GrainID))
		assert.Equal(t, "Example Grain", grainTok.GrainTitle)
		assert.Equal(t, "grain token", grainTok.Label)
		assert.Equal(t, []bool{true, false}, grainTok.Permissions)
		assert.Equal(t, APITokenDeliveryHost, grainTok.Delivery)
		assert.False(t, grainTok.Revoked())
		assert.Nil(t, grainTok.ExpiresAt)
		assert.Nil(t, grainTok.LastUsedAt)

		wideTok, err := tx.APITokenByHash(wideHash)
		require.NoError(t, err)
		assert.Equal(t, "", string(wideTok.GrainID))
		assert.Equal(t, "", wideTok.GrainTitle)
		assert.Empty(t, wideTok.Permissions)
		assert.Equal(t, APITokenDeliveryBearer, wideTok.Delivery)

		listed, err := tx.APITokensForAccount("id_alice")
		require.NoError(t, err)
		require.Len(t, listed, 2)
		assert.Equal(t, wideHash, listed[0].TokenHash, "newest first")
		assert.Equal(t, grainHash, listed[1].TokenHash)
		other, err := tx.APITokensForAccount("id_bob")
		require.NoError(t, err)
		assert.Empty(t, other, "tokens are scoped to their account")

		// Touch records last use; expiry is reported relative to now.
		usedAt := now.Add(2 * time.Minute)
		require.NoError(t, tx.TouchAPIToken(grainHash, usedAt))
		grainTok, err = tx.APITokenByHash(grainHash)
		require.NoError(t, err)
		require.NotNil(t, grainTok.LastUsedAt)
		assert.Equal(t, usedAt.Unix(), grainTok.LastUsedAt.Unix())
		assert.False(t, grainTok.Expired(usedAt))

		exp := now.Add(time.Hour)
		grainTok.ExpiresAt = &exp
		assert.False(t, grainTok.Expired(now))
		assert.True(t, grainTok.Expired(now.Add(2*time.Hour)))

		// Revocation is scoped to the owner and one-way.
		revoked, err := tx.RevokeAPIToken(grainHash, "id_bob", now)
		require.NoError(t, err)
		assert.False(t, revoked, "another account cannot revoke the token")
		revoked, err = tx.RevokeAPIToken(grainHash, "id_alice", now)
		require.NoError(t, err)
		assert.True(t, revoked)
		revoked, err = tx.RevokeAPIToken(grainHash, "id_alice", now)
		require.NoError(t, err)
		assert.False(t, revoked, "a second revoke is a no-op")

		revokedTok, err := tx.APITokenByHash(grainHash)
		require.NoError(t, err)
		assert.True(t, revokedTok.Revoked())
		require.NotNil(t, revokedTok.RevokedAt)

		listed, err = tx.APITokensForAccount("id_alice")
		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, wideHash, listed[0].TokenHash)

		_, err = tx.APITokenByHash(testAPITokenHash(0x33))
		assert.ErrorIs(t, err, ErrNoSuchAPIToken)
	})
}

// TestAPITokenCleanup covers the lifecycle rule: a grain token goes when its
// grain is permanently deleted, and both scopes go when the account is
// deleted (M3-07b's DeleteAccount must clean every table keyed by account).
func TestAPITokenCleanup(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now()
		aliceGrain := testAPITokenHash(0x41)
		aliceWide := testAPITokenHash(0x42)
		bobGrain := testAPITokenHash(0x43)
		for _, tok := range []APIToken{
			{TokenHash: aliceGrain, AccountID: "id_alice", GrainID: "grain123", Label: "a", CreatedAt: now},
			{TokenHash: aliceWide, AccountID: "id_alice", Label: "b", CreatedAt: now},
			{TokenHash: bobGrain, AccountID: "id_bob", GrainID: "grain123", Label: "c", CreatedAt: now},
		} {
			require.NoError(t, tx.AddAPIToken(tok))
		}

		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
		for _, hash := range [][]byte{aliceGrain, bobGrain} {
			_, err := tx.APITokenByHash(hash)
			assert.ErrorIs(t, err, ErrNoSuchAPIToken, "grain tokens die with the grain")
		}
		_, err := tx.APITokenByHash(aliceWide)
		assert.NoError(t, err, "an account-wide token is not tied to a grain")

		require.NoError(t, tx.DeleteAccount("id_alice"))
		_, err = tx.APITokenByHash(aliceWide)
		assert.ErrorIs(t, err, ErrNoSuchAPIToken, "delete account removes its tokens")
	})
}
