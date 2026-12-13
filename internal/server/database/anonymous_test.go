package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// TestAddAnonymousAccount covers M2-05 R4 and the credential invariant: a guest
// account is a visitor with the supplied profile, and its anonymous credential
// is marked login = false so it can never authenticate a real login.
func TestAddAnonymousAccount(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		cred := types.Credential{
			Type:     types.AnonymousCredential,
			ScopedID: "guest-token",
		}
		profile := testProfile(t, "Anonymous abc123", "")
		require.NoError(t, tx.AddAnonymousAccount("id_guest", profile, cred))

		role, err := tx.AccountRole("id_guest")
		require.NoError(t, err)
		assert.Equal(t, types.RoleVisitor, role)

		stored, err := tx.AccountProfile("id_guest")
		require.NoError(t, err)
		nameStruct, err := stored.DisplayName()
		require.NoError(t, err)
		name, err := nameStruct.DefaultText()
		require.NoError(t, err)
		assert.Equal(t, "Anonymous abc123", name,
			"the profile must be stored with the account, not left empty")

		accountID, err := tx.CredentialAccountID(cred)
		require.NoError(t, err)
		assert.Equal(t, types.AccountID("id_guest"), accountID)

		var login bool
		require.NoError(t, tx.sqlTx.QueryRow(
			`SELECT login FROM credentials WHERE type = ? AND scopedId = ?`,
			cred.Type, cred.ScopedID,
		).Scan(&login))
		assert.False(t, login, "an anonymous credential must never log in")

		// CredentialRole still resolves the guest to its visitor role, which
		// is what GetSessions relies on.
		role, err = tx.CredentialRole(cred)
		require.NoError(t, err)
		assert.Equal(t, types.RoleVisitor, role)
	})
}

// TestAccountRoleMissing is the error path: an unknown account id is not
// silently reported as a role.
func TestAccountRoleMissing(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		_, err := tx.AccountRole("id_nobody")
		assert.ErrorIs(t, err, ErrNoSuchAccount)
	})
}
