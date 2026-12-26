package servermain

import (
	"database/sql"
	"testing"

	"capnproto.org/go/capnp/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// openTestDB returns an initialized, empty in-memory database. It is closed
// when the test finishes.
func openTestDB(t *testing.T) database.DB {
	t.Helper()
	sqlDB, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	// Every pooled connection to :memory: is a separate, empty database.
	// Background loops (the standby sweep, the notifier) query on their own
	// goroutines, so keep the pool to the one connection the schema was
	// created on.
	sqlDB.SetMaxOpenConns(1)
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

// beginTestTx starts a transaction that is rolled back when the test finishes.
// Tests that need the data visible to another transaction should commit
// explicitly instead.
func beginTestTx(t *testing.T, db database.DB) database.Tx {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() {
		tx.Rollback()
	})
	return tx
}

func testProfile(t *testing.T) identity.Profile {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	prof, err := identity.NewRootProfile(seg)
	require.NoError(t, err)
	return prof
}

func addTestAccount(t *testing.T, tx database.Tx, id types.AccountID) {
	t.Helper()
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      id,
		Role:    types.RoleUser,
		Profile: testProfile(t),
	}))
}

func addTestGrain(t *testing.T, tx database.Tx, id types.GrainID, owner types.AccountID) {
	t.Helper()
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: id,
		PkgID:   "pkg123",
		OwnerID: owner,
		Title:   "Test grain",
	}))
}

// ownerTestGrain creates an account that owns grain123. AddGrain attaches a
// keyring entry to the owner with an empty permission set; that entry is
// narrower than the owner's real rights, which is exactly what R7 exercises.
func ownerTestGrain(t *testing.T, tx database.Tx) types.AccountID {
	t.Helper()
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	return "id_alice"
}

func TestResolvePermissionsOwnerGetsAll(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)

	// The owner's keyring entry grants nothing; the owner still has every
	// permission the app defines.
	perms, err := resolvePermissions(tx, owner, "grain123", 3)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true, true}, perms)
}

func TestResolvePermissionsUnionPadded(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	addTestAccount(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain(
		"grain123", []bool{true, false},
	))

	perms, err := resolvePermissions(tx, "id_bob", "grain123", 3)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, false, false}, perms)
}

func TestResolvePermissionsTruncated(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	addTestAccount(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain(
		"grain123", []bool{true, true, true},
	))

	// The app now defines only two permissions; never index past its list.
	perms, err := resolvePermissions(tx, "id_bob", "grain123", 2)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true}, perms)
}

func TestResolvePermissionsNoGrantIsErrNoAccess(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	addTestAccount(t, tx, "id_bob")

	_, err := resolvePermissions(tx, "id_bob", "grain123", 2)
	assert.ErrorIs(t, err, ErrNoAccess)
}

func TestPermissionsDigest(t *testing.T) {
	t.Run("owner", func(t *testing.T) {
		db := openTestDB(t)
		tx := beginTestTx(t, db)
		owner := ownerTestGrain(t, tx)

		digest, err := permissionsDigest(tx, owner, "grain123")
		require.NoError(t, err)
		assert.Equal(t, "owner", digest)
	})

	t.Run("grant", func(t *testing.T) {
		db := openTestDB(t)
		tx := beginTestTx(t, db)
		ownerTestGrain(t, tx)
		addTestAccount(t, tx, "id_bob")
		require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain(
			"grain123", []bool{true, false},
		))

		digest, err := permissionsDigest(tx, "id_bob", "grain123")
		require.NoError(t, err)
		assert.Equal(t, "tf", digest)
	})

	t.Run("no grant", func(t *testing.T) {
		db := openTestDB(t)
		tx := beginTestTx(t, db)
		ownerTestGrain(t, tx)
		addTestAccount(t, tx, "id_bob")

		_, err := permissionsDigest(tx, "id_bob", "grain123")
		assert.ErrorIs(t, err, ErrNoAccess)
	})
}
