package database

import (
	"path/filepath"
	"testing"
	"time"

	"database/sql"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSettingRoundTrip(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		_, ok, err := tx.Setting("BASE_URL")
		assert.NoError(t, err)
		assert.False(t, ok, "an unset setting has no row")

		at := time.Unix(1700000000, 0)
		assert.NoError(t, tx.SetSetting(Setting{
			Name:      "BASE_URL",
			Value:     "https://example.com",
			UpdatedAt: at,
			UpdatedBy: "acct_alice",
		}))

		s, ok, err := tx.Setting("BASE_URL")
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "https://example.com", s.Value)
		assert.Equal(t, at, s.UpdatedAt)
		assert.Equal(t, "acct_alice", string(s.UpdatedBy))

		// An upsert replaces the old row rather than failing on the PK.
		assert.NoError(t, tx.SetSetting(Setting{
			Name:      "BASE_URL",
			Value:     "https://new.example",
			UpdatedAt: at.Add(time.Hour),
		}))
		s, ok, err = tx.Setting("BASE_URL")
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "https://new.example", s.Value)
		assert.Empty(t, string(s.UpdatedBy), "a headless write clears attribution")
	})
}

func TestEmptySettingValueIsStored(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		assert.NoError(t, tx.SetSetting(Setting{Name: "HTTP_PORT", Value: ""}))
		s, ok, err := tx.Setting("HTTP_PORT")
		require.NoError(t, err)
		require.True(t, ok, "an empty value must still have a row")
		assert.Equal(t, "", s.Value)
	})
}

func TestSettingNamesAndDelete(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		assert.NoError(t, tx.SetSetting(Setting{Name: "HTTP_PORT", Value: "80"}))
		assert.NoError(t, tx.SetSetting(Setting{Name: "BASE_URL", Value: "https://x"}))
		rows, err := tx.Settings()
		require.NoError(t, err)
		require.Len(t, rows, 2)
		assert.Equal(t, "BASE_URL", rows[0].Name, "rows are ordered by name")
		assert.Equal(t, "HTTP_PORT", rows[1].Name)

		assert.NoError(t, tx.DeleteSetting("HTTP_PORT"))
		_, ok, err := tx.Setting("HTTP_PORT")
		assert.NoError(t, err)
		assert.False(t, ok)
		// Deleting again is not an error.
		assert.NoError(t, tx.DeleteSetting("HTTP_PORT"))
	})
}

// The DB-level wrappers used by settings.Layered open their own transactions;
// use an on-disk database so sql.DB cannot hand each call a different
// connection with its own :memory: database.
func TestSettingStorageWrappers(t *testing.T) {
	sqlDB, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "settings.sqlite3"))
	require.NoError(t, err)
	db, err := InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	_, ok, err := db.SettingValue("BASE_URL")
	assert.NoError(t, err)
	assert.False(t, ok)

	assert.NoError(t, db.SetSettingValue("BASE_URL", "https://stored.example", ""))
	v, ok, err := db.SettingValue("BASE_URL")
	assert.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "https://stored.example", v)

	assert.NoError(t, db.SetSettingValue("HTTP_PORT", "", ""))
	names, err := db.SettingNames()
	assert.NoError(t, err)
	assert.Equal(t, []string{"BASE_URL", "HTTP_PORT"}, names)

	// A stored empty value survives the wrapper round-trip.
	v, ok, err = db.SettingValue("HTTP_PORT")
	assert.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "", v)
}
