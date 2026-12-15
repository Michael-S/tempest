package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGrainLimitsCRUD covers M6-05a R4's persistence methods: NULL default,
// per-grain override round-trip, clearing to NULL, the admin listing, and an
// unknown grain.
func TestGrainLimitsCRUD(t *testing.T) {
	db := openTestDB(t)
	defer db.Close()
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestData(t, tx)
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	mem, cpu, err := tx.GrainLimits("grain123")
	require.NoError(t, err)
	assert.Empty(t, mem, "a fresh grain has no memory override")
	assert.Empty(t, cpu, "a fresh grain has no cpu override")
	require.NoError(t, tx.SetGrainLimits("grain123", "1073741824", "25000 100000"))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	mem, cpu, err = tx.GrainLimits("grain123")
	require.NoError(t, err)
	assert.Equal(t, "1073741824", mem)
	assert.Equal(t, "25000 100000", cpu)
	rows, err := tx.ListGrainsWithLimits()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "grain123", string(rows[0].ID))
	assert.Equal(t, "id_alice", string(rows[0].Owner))
	assert.Equal(t, "1073741824", rows[0].MemoryMax)
	assert.Equal(t, "25000 100000", rows[0].CPUMax)
	// Empty strings clear the overrides back to NULL.
	require.NoError(t, tx.SetGrainLimits("grain123", "", ""))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	mem, cpu, err = tx.GrainLimits("grain123")
	require.NoError(t, err)
	assert.Empty(t, mem)
	assert.Empty(t, cpu)
	assert.ErrorIs(t, tx.SetGrainLimits("no_such_grain", "1", "max"), ErrNoSuchGrain)
	_, _, err = tx.GrainLimits("no_such_grain")
	assert.ErrorIs(t, err, ErrNoSuchGrain)
	require.NoError(t, tx.Rollback())
}
