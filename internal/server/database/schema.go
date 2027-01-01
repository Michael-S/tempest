package database

import (
	"database/sql"
	"log/slog"
	"strings"
	"time"

	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
)

// A Package records information about a package in the database.
type Package struct {
	ID       types.ID[Package] // The package id.
	Manifest spk.Manifest      // The manifest as encoded in the spk.

	// AppID is the app's identity -- the package signing key, in
	// Sandstorm's base32 text format (spk.AppID.String()). Packages with
	// the same AppID are versions of the same app. Empty means unknown:
	// rows imported or installed before M1-06 (or whose import document had
	// no appId) cannot be updated in place, only reinstalled.
	AppID string

	// AppVersion and MinUpgradableAppVersion are denormalised from the
	// manifest so queries can compare versions without decoding manifests.
	// They are always written from Manifest, never from these fields.
	AppVersion              uint32
	MinUpgradableAppVersion uint32

	// Owner is the account that installed the package. Empty means the
	// package is global: legacy imports, and installs before M1-07.
	Owner types.AccountID

	// InstallTime is when the package was installed. Zero for imported
	// rows whose snapshot carried no timestamp.
	InstallTime time.Time
}

// Initializes the database, applying any pending schema migrations, and
// returns a DB object.
//
// The schema itself lives in migrations.go: InitDB only opens the migration
// machinery. A database whose recorded version is newer than this binary is
// refused (ErrDatabaseNewer) rather than modified.
func InitDB(sqlDB *sql.DB) (DB, error) {
	if err := Migrate(sqlDB, slog.Default()); err != nil {
		return DB{}, err
	}
	path, err := databaseFilePath(sqlDB)
	if err != nil {
		return DB{}, err
	}
	writeDB, err := openWriteHandle(sqlDB, path)
	if err != nil {
		return DB{}, err
	}
	stats := &dbStats{}
	if path != "" && !isMemorySQLitePath(path) {
		stats.path = path
	}
	return DB{sqlDB: sqlDB, writeDB: writeDB, stats: stats}, nil
}

// openWriteHandle opens the single-connection BEGIN IMMEDIATE handle for a
// file-backed database. In-memory databases have no cross-connection upgrade
// race and each connection is a separate database, so they reuse sqlDB.
func openWriteHandle(sqlDB *sql.DB, path string) (*sql.DB, error) {
	if path == "" || isMemorySQLitePath(path) {
		return sqlDB, nil
	}
	// Mirror the reader handle's effective connection settings. A database
	// opened through OpenSQL has foreign keys on and WAL; a raw sql.Open in a
	// test may have the SQLite defaults (off, delete), and the writer must
	// agree with it so the two handles see the same schema semantics.
	foreignKeys := 1
	if err := sqlDB.QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		return nil, err
	}
	var journalMode string
	if err := sqlDB.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		return nil, err
	}
	dsn := sqliteDSNWith(path, "immediate", foreignKeys != 0, strings.EqualFold(journalMode, "wal"))
	writeDB, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)
	return writeDB, nil
}
