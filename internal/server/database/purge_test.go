package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// countRows counts the rows in table. The table name is a test-local constant,
// never user input, so interpolating it into the query is safe.
func countRows(t *testing.T, tx Tx, table string) int {
	t.Helper()
	var n int
	require.NoError(t, tx.sqlTx.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// TestPermanentDeleteRemovesKeyringEntries is the foreign-key trap: with
// foreign keys enforced (as they now are on every connection), deleting the
// grain's sturdyRefs while a keyringEntries row still references one would
// fail with a FOREIGN KEY constraint error, and leaving the entry behind would
// keep a deleted grain in the owner's keyring. It is a guard for
// PermanentlyDeleteGrain's required delete order.
func TestPermanentDeleteRemovesKeyringEntries(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain123", []bool{true}))
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{true},
			CreatedAt:   time.Now(),
		}))
		require.NotZero(t, countRows(t, tx, "keyringEntries"))
		require.NotZero(t, countRows(t, tx, "sturdyRefs"))
		require.NotZero(t, countRows(t, tx, "grants"))

		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))

		assert.Zero(t, countRows(t, tx, "keyringEntries"),
			"the grain's keyring entries must be deleted")
		assert.Zero(t, countRows(t, tx, "sturdyRefs"),
			"the grain's sturdyRefs must be deleted")
		assert.Zero(t, countRows(t, tx, "grants"),
			"the grain's named grants must be deleted")
		assert.Zero(t, countRows(t, tx, "grains"),
			"the grain row must be deleted")
	})
}

// TestPermanentDeleteKeepsOtherGrains proves the deletion is scoped to one
// grain: bob's grain and its keyring entry survive.
func TestPermanentDeleteKeepsOtherGrains(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain456",
			PkgID:   "abcdef",
			OwnerID: "id_bob",
			Title:   "Bob's Grain",
		}))
		require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain123", []bool{true}))
		require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain456", []bool{true}))

		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))

		assert.Equal(t, 1, countRows(t, tx, "grains"))
		assert.Equal(t, 1, countRows(t, tx, "keyringEntries"))
		assert.Equal(t, 1, countRows(t, tx, "sturdyRefs"))

		views, err := tx.AccountKeyring("id_bob").AllUiViews()
		require.NoError(t, err)
		require.Len(t, views, 1)
		assert.Equal(t, "Bob's Grain", views[0].Grain.Title)
	})
}

// TestPermanentDeleteIsIdempotent: the purge may race the shell's "delete
// forever", and a retried deletion must not fail.
func TestPermanentDeleteIsIdempotent(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
		assert.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
		assert.NoError(t, tx.PermanentlyDeleteGrain("nonexistent"))
	})
}

func TestGrainsTrashedBefore(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now()

		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain456",
			PkgID:   "abcdef",
			OwnerID: "id_alice",
			Title:   "Old Grain",
		}))
		require.NoError(t, tx.TrashGrain("grain123", now.Add(-31*24*time.Hour)))
		require.NoError(t, tx.TrashGrain("grain456", now.Add(-1*24*time.Hour)))

		ids, err := tx.GrainsTrashedBefore(now.Add(-30 * 24 * time.Hour))
		require.NoError(t, err)
		assert.Equal(t, []types.GrainID{"grain123"}, ids,
			"only trash older than the cutoff is due for purging")
	})
}
