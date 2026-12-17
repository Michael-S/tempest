package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
)

// TestGrainLimitsCRUD covers M6-05a R4's persistence methods: NULL default,
// per-grain override round-trip, clearing to NULL, the admin listing, and an
// unknown grain.
func TestGrainLimitsCRUD(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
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

// TestListGrainsWithLimitsIncludesPackageIdentity covers M9-04 R1: the listing
// carries the grain's package id and the joined package app id, and a grain
// whose package row has an empty or missing appId still scans as empty.
func TestListGrainsWithLimitsIncludesPackageIdentity(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(NewAccount{
		ID:      "id_alice",
		Role:    types.RoleUser,
		Profile: testProfile(t, "Alice", "alice"),
	}))
	require.NoError(t, tx.AddPackage(Package{
		ID:       "pkg_with_app",
		AppID:    "app_with_app",
		Manifest: testManifest(t, 1, 0),
	}))
	require.NoError(t, tx.ReadyPackage("pkg_with_app"))
	// A legacy package row (empty appId) and a grain whose package row is
	// absent must both scan the COALESCE'd appId as "".
	require.NoError(t, tx.AddPackage(Package{
		ID:       "pkg_no_app",
		Manifest: testManifest(t, 1, 0),
	}))
	require.NoError(t, tx.ReadyPackage("pkg_no_app"))
	for _, g := range []NewGrain{
		{GrainID: "grain_with_app", PkgID: "pkg_with_app", OwnerID: "id_alice", Title: "With app"},
		{GrainID: "grain_no_app", PkgID: "pkg_no_app", OwnerID: "id_alice", Title: "No app id"},
		{GrainID: "grain_missing_pkg", PkgID: "pkg_missing", OwnerID: "id_alice", Title: "Missing package"},
	} {
		require.NoError(t, tx.AddGrain(g))
	}
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.ListGrainsWithLimits()
	require.NoError(t, err)
	byID := make(map[string]AdminGrainRow, len(rows))
	for _, row := range rows {
		byID[string(row.ID)] = row
	}
	require.Len(t, byID, 3)

	row := byID["grain_with_app"]
	assert.Equal(t, "pkg_with_app", row.PackageID)
	assert.Equal(t, "app_with_app", row.AppID)

	row = byID["grain_no_app"]
	assert.Equal(t, "pkg_no_app", row.PackageID)
	assert.Empty(t, row.AppID, "a package with an empty appId scans as empty")

	row = byID["grain_missing_pkg"]
	assert.Equal(t, "pkg_missing", row.PackageID)
	assert.Empty(t, row.AppID, "a grain with no package row scans the COALESCE'd appId as empty")
}
