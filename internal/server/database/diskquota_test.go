package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGrainDiskQuotaCRUD covers M6-05b's persistence methods: fresh grain
// defaults, the disk quota override round-trip and clearing to NULL, the
// measurement update, project id allocation (monotonic, idempotent per
// grain), the listing, and unknown-grain errors.
func TestGrainDiskQuotaCRUD(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestData(t, tx)
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err := tx.GrainDisk("grain123")
	require.NoError(t, err)
	assert.Empty(t, rec.DiskQuota, "a fresh grain has no disk overrides")
	assert.Zero(t, rec.DiskUsed)
	assert.False(t, rec.DiskOverQuota)
	assert.Zero(t, rec.ProjectID)

	require.NoError(t, tx.SetGrainDiskQuota("grain123", "1048576"))
	require.NoError(t, tx.SetGrainDiskUsage("grain123", 900000, false))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err = tx.GrainDisk("grain123")
	require.NoError(t, err)
	assert.Equal(t, "1048576", rec.DiskQuota)
	assert.Equal(t, uint64(900000), rec.DiskUsed)
	assert.False(t, rec.DiskOverQuota)

	// The measurement can flip over-quota and back.
	require.NoError(t, tx.SetGrainDiskUsage("grain123", 1048576, true))
	rec, err = tx.GrainDisk("grain123")
	require.NoError(t, err)
	assert.True(t, rec.DiskOverQuota)

	// Project ids are unique, monotonic and never reused.
	first, err := tx.AllocateGrainProjectID("grain123")
	require.NoError(t, err)
	assert.Equal(t, int64(1), first)
	again, err := tx.AllocateGrainProjectID("grain123")
	require.NoError(t, err)
	assert.Equal(t, first, again, "allocating twice keeps the same project id")

	require.NoError(t, tx.AddGrain(NewGrain{GrainID: "grain2", PkgID: "pkg123", OwnerID: "id_alice", Title: "Second"}))
	second, err := tx.AllocateGrainProjectID("grain2")
	require.NoError(t, err)
	assert.Equal(t, int64(2), second)

	rows, err := tx.ListGrainDisks()
	require.NoError(t, err)
	require.Len(t, rows, 2)

	// Empty string clears the override back to NULL.
	require.NoError(t, tx.SetGrainDiskQuota("grain123", ""))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err = tx.GrainDisk("grain123")
	require.NoError(t, err)
	assert.Empty(t, rec.DiskQuota)
	assert.ErrorIs(t, tx.SetGrainDiskQuota("no_such_grain", "1"), ErrNoSuchGrain)
	assert.ErrorIs(t, tx.SetGrainDiskQuota("no_such_grain", ""), ErrNoSuchGrain)
	_, err = tx.GrainDisk("no_such_grain")
	assert.ErrorIs(t, err, ErrNoSuchGrain)
	_, err = tx.AllocateGrainProjectID("no_such_grain")
	assert.ErrorIs(t, err, ErrNoSuchGrain)
	require.NoError(t, tx.Rollback())
}
