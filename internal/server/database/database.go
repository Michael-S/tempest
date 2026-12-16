// Package database manages Tempest's database.
//
// Tempest uses SQLite, but we encapsulate our queries here to avoid having
// SQL strewn throughout the codebase. This package provides some wrapper
// objects for the database & transactions, which have methods for the
// queries we want to support.
//
// File-backed databases run in WAL mode with a bounded connection pool so
// readers do not block the single writer; in-memory databases stay on the
// rollback journal with one connection, because each connection to ":memory:"
// is a separate database.
package database

import (
	"context"
	"database/sql"
	"strings"

	_ "github.com/mattn/go-sqlite3" // registers the sqlite3 database/sql driver

	"zenhack.net/go/tempest/internal/config"
)

// DBPath returns the configured database path. It is a function rather than a
// constant because config.Localstatedir is injectable (M7-01a).
func DBPath() string {
	return config.Localstatedir + "/sandstorm/sandstorm.sqlite3"
}

// Connection-pool bounds for file-backed databases. SQLite's single-writer
// model means extra connections beyond a handful of concurrent WAL readers
// only consume file descriptors and wait for the write lock; one writer at a
// time is still enforced by SQLite.
const (
	maxOpenConnsFile = 8
	maxIdleConnsFile = 4
)

// isMemorySQLitePath reports whether path names an in-memory SQLite database.
// WAL is meaningless for those, and every pooled connection to ":memory:" is a
// separate database, so they must use one connection and no WAL parameters.
func isMemorySQLitePath(path string) bool {
	if path == ":memory:" {
		return true
	}
	if strings.HasPrefix(path, "file::memory:") {
		return true
	}
	// Query-parameter forms: file:foo?mode=memory&cache=shared and any
	// parameter whose value is :memory:.
	if strings.Contains(path, "mode=memory") || strings.Contains(path, "=:memory:") {
		return true
	}
	return false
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
//   - _journal_mode=WAL and _synchronous=NORMAL (file paths only): WAL lets
//     readers continue while the single writer commits; journal_mode is
//     persistent in the database file, and setting it on each connection makes
//     the intent explicit and ensures a fresh file starts in WAL.
func sqliteDSN(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep + "_foreign_keys=on&_busy_timeout=5000"
	if !isMemorySQLitePath(path) {
		dsn += "&_journal_mode=WAL&_synchronous=NORMAL"
	}
	return dsn
}

// OpenSQL opens the SQLite database at path with Tempest's connection settings
// but without touching its schema. Callers that only read schema state (the
// migrate CLI's dry run) use it instead of OpenPath.
//
// The pool is bounded here, before returning: 1 connection for in-memory
// databases (each connection is its own database) and maxOpenConnsFile /
// maxIdleConnsFile for files. A caller may still tighten the bound afterwards.
func OpenSQL(path string) (*sql.DB, error) {
	sqlDB, err := sql.Open("sqlite3", sqliteDSN(path))
	if err != nil {
		return nil, err
	}
	if isMemorySQLitePath(path) {
		sqlDB.SetMaxOpenConns(1)
	} else {
		sqlDB.SetMaxOpenConns(maxOpenConnsFile)
		sqlDB.SetMaxIdleConns(maxIdleConnsFile)
		sqlDB.SetConnMaxLifetime(0)
	}
	return sqlDB, nil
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

// BeginTx begins a transaction that is canceled when ctx is canceled. Callers
// that have a request or operation context should use this and pass it down;
// BeginTx adds no deadline of its own.
func (db DB) BeginTx(ctx context.Context) (Tx, error) {
	tx, err := db.sqlDB.BeginTx(ctx, nil)
	return Tx{sqlTx: tx}, err
}

// Begin wraps sql.DB.Begin with context.Background(). It is kept for callers
// with no context in scope (database internals, background loops without one,
// tests); new code should use BeginTx(ctx).
func (db DB) Begin() (Tx, error) {
	return db.BeginTx(context.Background())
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
