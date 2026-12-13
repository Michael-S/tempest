package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGrantUnionsWithLink covers M2-04 R2: access is the union of a redeemed
// link (keyringEntries) and a named grant. A grant must widen, never replace,
// what a link already gives.
func TestGrantUnionsWithLink(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain(
			"grain123", []bool{true, false},
		))
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{false, true},
			CreatedAt:   time.Now(),
		}))

		perms, err := tx.AccountGrainPermissions("id_bob", "grain123")
		require.NoError(t, err)
		assert.Equal(t, []bool{true, true}, perms)
	})
}

// TestGranteeSeesGrainInKeyring covers R3: AllUiViews must include a grain
// reachable only through a named grant, and must not list it twice when a link
// grant and a named grant both point at it.
func TestGranteeSeesGrainInKeyring(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{true, false},
			CreatedAt:   time.Now(),
		}))

		views, err := tx.AccountKeyring("id_bob").AllUiViews()
		require.NoError(t, err)
		require.Len(t, views, 1)
		assert.Equal(t, GrainInfo{
			ID:    "grain123",
			Title: "Example Grain",
			Owner: "id_alice",
		}, views[0].Grain)
		assert.Equal(t, []bool{true, false}, views[0].Permissions)

		// A link redemption on the same grain must union, not duplicate.
		require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain(
			"grain123", []bool{false, true},
		))
		views, err = tx.AccountKeyring("id_bob").AllUiViews()
		require.NoError(t, err)
		require.Len(t, views, 1, "the grain must appear once")
		assert.Equal(t, []bool{true, true}, views[0].Permissions)
	})
}

// TestTwoGrantorsIndependent covers R1: two grantors can grant different sets
// on the same grain and each revokes only their own row.
func TestTwoGrantorsIndependent(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		addTestAccount(t, tx, "id_carol")
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{true, true},
			CreatedAt:   time.Now(),
		}))
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_carol",
			Permissions: []bool{true, false},
			CreatedAt:   time.Now(),
		}))

		require.NoError(t, tx.RemoveGrant("grain123", "id_bob", "id_alice"))

		perms, err := tx.AccountGrainPermissions("id_bob", "grain123")
		require.NoError(t, err)
		assert.Equal(t, []bool{true, false}, perms,
			"removing one grantor's row must leave the other's intact")
	})
}

// TestRemoveGrantRevokesOnNextRequest covers R7: once a grant is removed,
// permission resolution on the next call reports no grant, so a cached session
// keyed by the old digest is not reused.
func TestRemoveGrantRevokesOnNextRequest(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{true},
			CreatedAt:   time.Now(),
		}))

		perms, err := tx.AccountGrainPermissions("id_bob", "grain123")
		require.NoError(t, err)
		assert.Equal(t, []bool{true}, perms)

		require.NoError(t, tx.RemoveGrant("grain123", "id_bob", "id_alice"))
		_, err = tx.AccountGrainPermissions("id_bob", "grain123")
		assert.ErrorIs(t, err, ErrNoGrant)
	})
}

// TestDeleteAccountRemovesGrants covers the account-lifecycle rule: deleting
// an account drops the grant rows in which it is either party, so no grant
// dangles on a nonexistent account.
func TestDeleteAccountRemovesGrants(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		addTestAccount(t, tx, "id_carol")
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{true},
			CreatedAt:   time.Now(),
		}))
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_carol",
			GrantorID:   "id_bob",
			Permissions: []bool{true},
			CreatedAt:   time.Now(),
		}))

		require.NoError(t, tx.DeleteAccount("id_bob"))

		grants, err := tx.GrantsForGrain("grain123")
		require.NoError(t, err)
		assert.Empty(t, grants, "both grant directions must be deleted with the account")
	})
}

// TestAddGrantReplacesOnConflict verifies the per-(grain, grantee, grantor)
// upsert: re-adding from the same grantor replaces the permission set rather
// than inserting a second row.
func TestAddGrantReplacesOnConflict(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		for _, perms := range [][]bool{{true, false}, {false, true}} {
			require.NoError(t, tx.AddGrant(Grant{
				GrainID:     "grain123",
				GranteeID:   "id_bob",
				GrantorID:   "id_alice",
				Permissions: perms,
				Note:        "note",
				CreatedAt:   time.Now(),
			}))
		}
		grants, err := tx.GrantsForGrain("grain123")
		require.NoError(t, err)
		require.Len(t, grants, 1)
		assert.Equal(t, []bool{false, true}, grants[0].Permissions)
	})
}
