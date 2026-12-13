package database

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// TestFindAccountsPrivacy is the lookup's privacy contract (M3-07b R5,
// M2-04 R6): exact email and handle matches always work, prefix matches are
// returned only when the caller allows them (role user or higher) and are
// capped, and the query never creates an account.
func TestFindAccountsPrivacy(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		// AddTestData gives Alice the handle "alice" and Bob "bob".
		for i := 0; i < 20; i++ {
			require.NoError(t, tx.AddAccount(NewAccount{
				ID:      types.AccountID(fmt.Sprintf("id_person_%02d", i)),
				Role:    types.RoleUser,
				Profile: testProfile(t, fmt.Sprintf("Person %02d", i), fmt.Sprintf("person%02d", i)),
			}))
		}

		// A visitor (prefix = false) gets exact matches only, even for a
		// query that is the prefix of 20 display names.
		got, err := tx.FindAccounts("person", 10, false)
		require.NoError(t, err)
		assert.Empty(t, got, "visitors must not get prefix matches")

		// A user matches by prefix, capped at the limit.
		got, err = tx.FindAccounts("person", 10, true)
		require.NoError(t, err)
		assert.Len(t, got, 10, "prefix matches must be capped at the limit")

		// Exact handle matches do not need prefix matching.
		got, err = tx.FindAccounts("bob", 10, false)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, types.AccountID("id_bob"), got[0].ID)

		// An unknown query matches nothing and creates no account.
		got, err = tx.FindAccounts("nobody@example.com", 10, true)
		require.NoError(t, err)
		assert.Empty(t, got)
		exists, err := tx.AccountExists("nobody@example.com")
		require.NoError(t, err)
		assert.False(t, exists)
	})
}

// TestFindAccountsExactEmail checks that a verified email credential makes the
// address a lookup key, and that the result carries it (the caller decides
// whether to expose it).
func TestFindAccountsExactEmail(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AddCredential(NewCredential{
			AccountID:  "id_bob",
			Login:      true,
			Credential: types.Credential{Type: types.EmailCredential, ScopedID: "bob@example.com"},
		}))

		got, err := tx.FindAccounts("bob@example.com", 10, false)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, types.AccountID("id_bob"), got[0].ID)
		assert.Equal(t, "bob@example.com", got[0].Email)
	})
}

// TestListAccountsSearchAndPaging covers the admin listing: the query matches
// id, name, handle and email, and paging reports the unpaged total.
func TestListAccountsSearchAndPaging(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx) // Alice (admin), Bob (user)
		got, total, err := tx.ListAccounts("", 1, 0)
		require.NoError(t, err)
		assert.Equal(t, 2, total)
		assert.Len(t, got, 1)

		got, total, err = tx.ListAccounts("id_bob", 10, 0)
		require.NoError(t, err)
		assert.Equal(t, 1, total)
		require.Len(t, got, 1)
		assert.Equal(t, types.AccountID("id_bob"), got[0].ID)

		got, total, err = tx.ListAccounts("alice", 10, 1)
		require.NoError(t, err)
		assert.Equal(t, 1, total)
		assert.Empty(t, got, "an offset past the matches yields an empty page")
	})
}
