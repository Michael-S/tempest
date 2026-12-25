package legacy

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestImportDoesNotCreateTransfers covers M17-08's legacy parity note:
// Sandstorm snapshots carry no exportable server-to-server transfer records,
// and raw transfer tokens are never imported into the new tables. The
// migrated target has transfers and transferGrains (created by migration 22)
// but both start empty.
func TestImportDoesNotCreateTransfers(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")
	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")

	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	for _, table := range []string{"transfers", "transferGrains"} {
		var exists int
		require.NoError(t, sqlDB.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
		).Scan(&exists))
		assert.Equal(t, 1, exists, "migrated target must have the %s table", table)

		var rows int
		require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&rows))
		assert.Zero(t, rows, "import must not create rows in %s", table)
	}
}
