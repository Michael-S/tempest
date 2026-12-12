package legacy

import (
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"zenhack.net/go/tempest/internal/server/database"
)

// writeCollection writes a Sandstorm-style BSON collection file: a sequence
// of little-endian uint32 length prefixes followed by that many bytes of
// BSON document.
func writeCollection(t *testing.T, dir, name string, docs ...bson.M) {
	t.Helper()
	var buf []byte
	for _, doc := range docs {
		raw, err := bson.Marshal(doc)
		require.NoError(t, err)
		var lenBuf [4]byte
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(raw)))
		buf = append(buf, lenBuf[:]...)
		buf = append(buf, raw...)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), buf, 0o644))
}

// TestImportGrainAttachIsIdempotent imports a grain and then re-attaches it
// to its owner (what happens when a share link is redeemed by the owner, or
// when attach() follows a sync()). The keyring entry must be updated in
// place, not duplicated: importGrains uses AddGrain, which calls
// Keyring.AttachGrain.
func TestImportGrainAttachIsIdempotent(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users")
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	require.NoError(t, Import(sqlitePath, snapshotDir))

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer sqlDB.Close()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer db.Close()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	// A second attach for the same owner must update the existing row.
	require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain123", nil))

	// One row means one entry: a duplicate keyring row would join twice and
	// produce two views here.
	views, err := tx.AccountKeyring("id_alice").AllUiViews()
	require.NoError(t, err)
	require.Equal(t, 1, len(views))
	assert.Equal(t, "Imported Grain", views[0].Grain.Title)
}

// TestImportGrainsAreLive covers the M1-02a legacy-parity requirement: the
// Sandstorm export drops trashed grains, so every imported grain must land
// with deletedAt NULL (live). If a future change starts setting deletedAt in
// importGrains, this fails.
func TestImportGrainsAreLive(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users")
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	require.NoError(t, Import(sqlitePath, snapshotDir))

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer sqlDB.Close()

	var deletedAt sql.NullInt64
	require.NoError(t, sqlDB.QueryRow(
		`SELECT deletedAt FROM grains WHERE id = ?`, "grain123",
	).Scan(&deletedAt))
	assert.False(t, deletedAt.Valid, "imported grains must be live")
}
