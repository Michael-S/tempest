package servermain

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// addTestCredential attaches a dev credential to an existing account and
// returns it. The scoped id is the account id, so these credentials are
// unique per account.
func addTestCredential(t *testing.T, tx database.Tx, id types.AccountID) types.Credential {
	t.Helper()
	cred := types.Credential{
		Type:     types.DevCredential,
		ScopedID: string(id),
	}
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  id,
		Login:      true,
		Credential: cred,
	}))
	return cred
}

// addTestAccountWithCredential creates an account with the given role and a
// dev credential, returning the credential.
func addTestAccountWithCredential(
	t *testing.T,
	tx database.Tx,
	id types.AccountID,
	role types.Role,
) types.Credential {
	t.Helper()
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      id,
		Role:    role,
		Profile: testProfile(t),
	}))
	return addTestCredential(t, tx, id)
}

func TestRenameGrainPersists(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)

	require.NoError(t, renameGrain(tx, cred, "grain123", "  New title  "))

	info, err := tx.GrainInfo("grain123")
	require.NoError(t, err)
	// The stored title is trimmed.
	assert.Equal(t, "New title", info.Title)
}

func TestRenameGrainOwnerOnly(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)

	// bob is a shared viewer: a user account holding a live grant, but not
	// the owner.
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))

	err := renameGrain(tx, bobCred, "grain123", "Not allowed")
	assert.ErrorIs(t, err, ErrNoAccess)

	info, err := tx.GrainInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, "Test grain", info.Title)
}

func TestRenameGrainAdminAllowed(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)

	adminCred := addTestAccountWithCredential(t, tx, "id_root", types.RoleAdmin)
	require.NoError(t, renameGrain(tx, adminCred, "grain123", "Renamed by admin"))

	info, err := tx.GrainInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, "Renamed by admin", info.Title)
}

func TestRenameGrainRejectsEmptyAndLong(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)

	for _, title := range []string{
		"",
		"   ",
		"\t\n",
		strings.Repeat("x", 256),
	} {
		assert.ErrorIs(t, renameGrain(tx, cred, "grain123", title), ErrInvalidTitle,
			"title %q must be rejected", title)
	}

	info, err := tx.GrainInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, "Test grain", info.Title)

	// The boundary value is accepted.
	require.NoError(t, renameGrain(tx, cred, "grain123", strings.Repeat("x", 255)))
}

func TestRenameGrainMissingRow(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)

	err := renameGrain(tx, cred, "no-such-grain", "New title")
	assert.ErrorIs(t, err, database.ErrNoSuchGrain)

	// The database method owns the same contract.
	assert.ErrorIs(t, tx.RenameGrain("no-such-grain", "New title"), database.ErrNoSuchGrain)
}
