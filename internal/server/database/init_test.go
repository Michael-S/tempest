package database

import (
	"database/sql"
	"math"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// Try initializing the database, make sure it succeeds
func TestInit(t *testing.T) {
	sqlDB, err := sql.Open("sqlite3", ":memory:")
	assert.NoError(t, err)
	db, err := InitDB(sqlDB)
	assert.NoError(t, err)
	assert.NoError(t, db.Close())
}

// TestInitMigratesSturdyRefsCreatedAt opens a database created with the
// pre-M0-04 sturdyRefs statement and checks that InitDB adds the createdAt
// column without losing existing rows.
func TestInitMigratesSturdyRefsCreatedAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite3")
	sqlDB, err := sql.Open("sqlite3", path)
	require.NoError(t, err)

	_, err = sqlDB.Exec(
		`CREATE TABLE sturdyRefs (
			sha256 BLOB PRIMARY KEY NOT NULL,
			ownerType VARCHAR NOT NULL,
			owner VARCHAR NOT NULL,
			expires INTEGER,
			grainId VARCHAR(22),
			objectId BLOB
		)`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(
		`INSERT INTO sturdyRefs (sha256, ownerType, owner, expires)
		VALUES (x'00', 'external-api', '', 1)`)
	require.NoError(t, err)

	db, err := InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	// The pre-existing row survives; it simply has no creation time.
	var createdAt sql.NullInt64
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT createdAt FROM sturdyRefs WHERE sha256 = x'00'`,
	).Scan(&createdAt))
	assert.False(t, createdAt.Valid)

	// New rows get one.
	_, err = tx.SaveSturdyRef(
		SturdyRefKey{
			Token:     tokenutil.GenToken(),
			OwnerType: "external-api",
		},
		SturdyRefValue{Expires: time.Unix(math.MaxInt64, 0)},
	)
	require.NoError(t, err)
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT createdAt FROM sturdyRefs WHERE ownerType = 'external-api' ORDER BY createdAt DESC LIMIT 1`,
	).Scan(&createdAt))
	assert.True(t, createdAt.Valid)
	assert.NotZero(t, createdAt.Int64)
}
