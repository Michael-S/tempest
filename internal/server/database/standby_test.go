package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGrainStandbyCRUD covers M17-10 R1's persistence methods: NULL defaults,
// setting and clearing each override, the all-grains listing, and an unknown
// grain.
func TestGrainStandbyCRUD(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestData(t, tx)
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	o, err := tx.GrainStandby("grain123")
	require.NoError(t, err)
	assert.Nil(t, o.TimeoutSeconds, "a fresh grain has no timeout override")
	assert.Nil(t, o.Disabled, "a fresh grain has no disabled override")

	all, err := tx.AllGrainStandby()
	require.NoError(t, err)
	assert.Empty(t, all, "grains without overrides are omitted from the listing")

	timeout := int64(3600)
	disabled := true
	require.NoError(t, tx.SetGrainStandby("grain123", GrainStandbyOverride{
		TimeoutSeconds: &timeout,
		Disabled:       &disabled,
	}))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	o, err = tx.GrainStandby("grain123")
	require.NoError(t, err)
	require.NotNil(t, o.TimeoutSeconds)
	require.NotNil(t, o.Disabled)
	assert.Equal(t, int64(3600), *o.TimeoutSeconds)
	assert.True(t, *o.Disabled)

	all, err = tx.AllGrainStandby()
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NotNil(t, all["grain123"].TimeoutSeconds)
	assert.Equal(t, int64(3600), *all["grain123"].TimeoutSeconds)

	// A false disabled override is stored as 0 (not NULL) and round-trips.
	disabled = false
	require.NoError(t, tx.SetGrainStandby("grain123", GrainStandbyOverride{
		Disabled: &disabled,
	}))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	o, err = tx.GrainStandby("grain123")
	require.NoError(t, err)
	assert.Nil(t, o.TimeoutSeconds, "nil clears the timeout override")
	require.NotNil(t, o.Disabled)
	assert.False(t, *o.Disabled)

	// Clearing both overrides back to NULL.
	require.NoError(t, tx.SetGrainStandby("grain123", GrainStandbyOverride{}))
	require.NoError(t, tx.Commit())

	tx, err = db.Begin()
	require.NoError(t, err)
	o, err = tx.GrainStandby("grain123")
	require.NoError(t, err)
	assert.Nil(t, o.TimeoutSeconds)
	assert.Nil(t, o.Disabled)

	assert.ErrorIs(t, tx.SetGrainStandby("no_such_grain", GrainStandbyOverride{}), ErrNoSuchGrain)
	_, err = tx.GrainStandby("no_such_grain")
	assert.ErrorIs(t, err, ErrNoSuchGrain)
	require.NoError(t, tx.Rollback())
}
