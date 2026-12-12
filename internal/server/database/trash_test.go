package database

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// deletedAt reads the grains.deletedAt column directly; tests in this package
// are allowed SQL, and there is no exported getter for the timestamp.
func deletedAt(t *testing.T, tx Tx, id types.GrainID) (unix int64, ok bool) {
	t.Helper()
	var v sql.NullInt64
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT deletedAt FROM grains WHERE id = ?`, id,
	).Scan(&v))
	return v.Int64, v.Valid
}

func TestTrashHidesFromKeyring(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		keyring := tx.AccountKeyring("id_alice")

		views, err := keyring.AllUiViews()
		require.NoError(t, err)
		require.Len(t, views, 1)

		require.NoError(t, tx.TrashGrain("grain123", time.Now()))

		views, err = keyring.AllUiViews()
		require.NoError(t, err)
		assert.Empty(t, views, "a trashed grain must not be in the live keyring")

		trashed, err := keyring.AllTrashedViews()
		require.NoError(t, err)
		require.Len(t, trashed, 1)
		assert.Equal(t, types.GrainID("grain123"), trashed[0].Grain.ID)
		assert.Equal(t, "Example Grain", trashed[0].Grain.Title)
	})
}

func TestRestoreReturnsToKeyring(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		keyring := tx.AccountKeyring("id_alice")

		require.NoError(t, tx.TrashGrain("grain123", time.Now()))
		require.NoError(t, tx.RestoreGrain("grain123"))

		views, err := keyring.AllUiViews()
		require.NoError(t, err)
		require.Len(t, views, 1)
		assert.Equal(t, "Example Grain", views[0].Grain.Title)

		trashed, err := keyring.AllTrashedViews()
		require.NoError(t, err)
		assert.Empty(t, trashed)

		_, ok := deletedAt(t, tx, "grain123")
		assert.False(t, ok, "restore must clear deletedAt")
	})
}

func TestRestoreKeepsOriginalTrashTime(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		first := time.Unix(1_000_000, 0)
		require.NoError(t, tx.TrashGrain("grain123", first))
		unix, ok := deletedAt(t, tx, "grain123")
		require.True(t, ok)
		require.Equal(t, first.Unix(), unix)

		require.NoError(t, tx.RestoreGrain("grain123"))

		// A later trash uses the new time: restore ends the previous trash
		// period rather than resuming it.
		second := first.Add(24 * time.Hour)
		require.NoError(t, tx.TrashGrain("grain123", second))
		unix, ok = deletedAt(t, tx, "grain123")
		require.True(t, ok)
		assert.Equal(t, second.Unix(), unix)
	})
}

func TestTrashRestoreAreIdempotent(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		first := time.Unix(1_000_000, 0)
		require.NoError(t, tx.TrashGrain("grain123", first))
		// A second trash keeps the first timestamp.
		require.NoError(t, tx.TrashGrain("grain123", first.Add(time.Hour)))
		unix, ok := deletedAt(t, tx, "grain123")
		require.True(t, ok)
		assert.Equal(t, first.Unix(), unix)

		require.NoError(t, tx.RestoreGrain("grain123"))
		// Restoring a live grain is a no-op.
		require.NoError(t, tx.RestoreGrain("grain123"))
		_, ok = deletedAt(t, tx, "grain123")
		assert.False(t, ok)
	})
}

func TestTrashRestoreMissingGrain(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		assert.ErrorIs(t, tx.TrashGrain("no-such-grain", time.Now()), ErrNoSuchGrain)
		assert.ErrorIs(t, tx.RestoreGrain("no-such-grain"), ErrNoSuchGrain)
		_, err := tx.GrainTrashed("no-such-grain")
		assert.ErrorIs(t, err, ErrNoSuchGrain)
	})
}

func TestGrainTrashed(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		trashed, err := tx.GrainTrashed("grain123")
		require.NoError(t, err)
		assert.False(t, trashed)

		require.NoError(t, tx.TrashGrain("grain123", time.Now()))
		trashed, err = tx.GrainTrashed("grain123")
		require.NoError(t, err)
		assert.True(t, trashed)
	})
}
