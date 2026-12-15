// Package database manages Tempest's database.
//
// Tempest uses SQLite, but we encapsulate our queries here to avoid having
// SQL strewn throughout the codebase. This package provides some wrapper
// objects for the database & transactions, which have methods for the
// queries we want to support.
package database

import (
	"context"
	"database/sql"
	"strings"

	_ "github.com/mattn/go-sqlite3"

	"zenhack.net/go/tempest/internal/config"
)

// DBPath returns the configured database path. It is a function rather than a
// constant because config.Localstatedir is injectable (M7-01a).
func DBPath() string {
	return config.Localstatedir + "/sandstorm/sandstorm.sqlite3"
}

// sqliteDSN appends the connection settings every Tempest connection needs to
// path. go-sqlite3 applies these per connection, so they are in the DSN rather
// than in a startup pragma: a PRAGMA on one *sql.DB connection would be
// invisible to the connection the next query takes from the pool.
//
//   - _foreign_keys=on: SQLite does not enforce foreign keys by default, and
//     several schema constraints (grains.packageId, sessions.accountId,
//     keyringEntries.sha256) are only real with enforcement on.
//   - _busy_timeout=5000: wait instead of failing with SQLITE_BUSY when a
//     second connection (the server and the CLI, or a migration backup) holds
//     the write lock.
func sqliteDSN(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "_foreign_keys=on&_busy_timeout=5000"
}

// OpenSQL opens the SQLite database at path with Tempest's connection settings
// but without touching its schema. Callers that only read schema state (the
// migrate CLI's dry run) use it instead of OpenPath.
func OpenSQL(path string) (*sql.DB, error) {
	return sql.Open("sqlite3", sqliteDSN(path))
}

// OpenPath opens the database at path, applying any pending migrations, and
// returns a DB object. Open is the same for the configured database path.
func OpenPath(path string) (DB, error) {
	sqlDB, err := OpenSQL(path)
	if err != nil {
		return DB{}, err
	}
	return InitDB(sqlDB)
}

func Open() (DB, error) {
	return OpenPath(DBPath())
}

// Wrapper object around a SQL database.
type DB struct {
	sqlDB *sql.DB
}

// Transaction
type Tx struct {
	sqlTx *sql.Tx
}

// Begin wraps sql.DB.Begin
func (db DB) Begin() (Tx, error) {
	tx, err := db.sqlDB.Begin()
	return Tx{sqlTx: tx}, err
}

// Rollback wraps sql.Tx.Commit
func (tx Tx) Commit() error {
	return tx.sqlTx.Commit()
}

// Rollback wraps sql.Tx.Rollback
func (tx Tx) Rollback() error {
	return tx.sqlTx.Rollback()
}

// Closes the underlying database
func (db DB) Close() error {
	return db.sqlDB.Close()
}

// Ping reports whether the database is open and answering. It is the liveness
// check behind GET /health (M5-05a); a closed database returns an error.
func (db DB) Ping(ctx context.Context) error {
	return db.sqlDB.PingContext(ctx)
}
