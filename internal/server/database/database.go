// Package database manages Tempest's database.
//
// Tempest uses SQLite, but we encapsulate our queries here to avoid having
// SQL strewn throughout the codebase. This package provides some wrapper
// objects for the database & transactions, which have methods for the
// queries we want to support.
//
// File-backed databases run in WAL mode with a bounded reader connection pool
// so readers do not block the single writer. Write transactions use a separate
// single-connection handle opened with BEGIN IMMEDIATE (see BeginWriteTx), so
// they take the write lock up front and wait on _busy_timeout instead of
// failing a deferred transaction's read-to-write upgrade. In-memory databases
// stay on the rollback journal with one connection, because each connection to
// ":memory:" is a separate database.
//
// Transaction granularity rule (M18-02): periodic, repeatable maintenance work
// (disk-usage measurements, retention deletes) writes in bounded batches, each
// in its own short write transaction, so the single writer lock is released
// between batches and partial progress survives a failure. Externally visible
// atomic mutations (the legacy importer, account merge/convert) deliberately
// stay one transaction, because callers observe all-or-nothing behavior.
package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3" // registers the sqlite3 database/sql driver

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
	return sqliteDSNMode(path, "")
}

// sqliteDSNMode is sqliteDSN with an optional go-sqlite3 _txlock mode
// ("immediate" for the dedicated writer handle). An empty mode leaves the
// driver's default deferred BEGIN.
func sqliteDSNMode(path, txlock string) string {
	return sqliteDSNWith(path, txlock, true, true)
}

// sqliteDSNWith builds the connection DSN with explicit enforcement and WAL
// flags. openWriteHandle uses it to mirror the reader handle's effective
// settings (a database opened outside OpenSQL may not enforce foreign keys or
// use WAL), while production callers get foreign_keys=on and WAL.
func sqliteDSNWith(path, txlock string, foreignKeys, wal bool) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep
	if foreignKeys {
		dsn += "_foreign_keys=on&"
	}
	dsn += "_busy_timeout=5000"
	if wal && !isMemorySQLitePath(path) {
		dsn += "&_journal_mode=WAL&_synchronous=NORMAL"
	}
	if txlock != "" {
		dsn += "&_txlock=" + txlock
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
//
// writeDB is a second handle opened with _txlock=immediate and a single
// connection for file-backed databases, so write transactions take SQLite's
// write lock at BEGIN and wait on _busy_timeout instead of failing a lazy
// upgrade. For in-memory databases writeDB is the same handle as sqlDB,
// because each pooled connection to ":memory:" is a separate database.
type DB struct {
	sqlDB   *sql.DB
	writeDB *sql.DB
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

// BeginWriteTx begins a transaction that acquires SQLite's write lock at BEGIN
// (BEGIN IMMEDIATE) and is canceled when ctx is canceled. Use it for every
// transaction that performs an INSERT, UPDATE or DELETE; read-only
// transactions should keep using BeginTx so concurrent readers are not
// serialized behind the writer.
func (db DB) BeginWriteTx(ctx context.Context) (Tx, error) {
	handle := db.writeDB
	if handle == nil {
		handle = db.sqlDB
	}
	tx, err := handle.BeginTx(ctx, nil)
	return Tx{sqlTx: tx}, err
}

// BeginWrite wraps BeginWriteTx with context.Background().
func (db DB) BeginWrite() (Tx, error) {
	return db.BeginWriteTx(context.Background())
}

// IsBusy reports whether err is SQLite's transient lock contention
// (SQLITE_BUSY / SQLITE_LOCKED), as opposed to a real failure. It is the
// single busy-error predicate in the codebase.
func IsBusy(err error) bool {
	var sqlErr sqlite3.Error
	if errors.As(err, &sqlErr) {
		return sqlErr.Code == sqlite3.ErrBusy || sqlErr.Code == sqlite3.ErrLocked
	}
	var sqlErrPtr *sqlite3.Error
	if errors.As(err, &sqlErrPtr) && sqlErrPtr != nil {
		return sqlErrPtr.Code == sqlite3.ErrBusy || sqlErrPtr.Code == sqlite3.ErrLocked
	}
	return false
}

// RetryWrite runs fn inside a fresh BeginWriteTx transaction, committing on a
// nil return and rolling back otherwise. It retries only when the failure is
// SQLite lock contention (up to 5 attempts, 10/20/40/80 ms backoff), aborting
// early when ctx is canceled and returning the last error. A non-busy error
// is returned immediately. Nothing is committed by a failed attempt, so
// retrying the whole transaction is safe.
func RetryWrite(ctx context.Context, db DB, fn func(Tx) error) error {
	const attempts = 5
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		err := runWriteAttempt(ctx, db, fn)
		if err == nil {
			return nil
		}
		lastErr = err
		if !IsBusy(err) || attempt == attempts-1 {
			return err
		}
		timer := time.NewTimer(time.Duration(10<<attempt) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return lastErr
		case <-timer.C:
		}
	}
	return lastErr
}

// runWriteAttempt runs one BeginWriteTx transaction and reports the first
// failure from begin, fn, or commit.
func runWriteAttempt(ctx context.Context, db DB, fn func(Tx) error) error {
	tx, err := db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
		return err
	}
	return nil
}

// Rollback wraps sql.Tx.Commit
func (tx Tx) Commit() error {
	return tx.sqlTx.Commit()
}

// Rollback wraps sql.Tx.Rollback
func (tx Tx) Rollback() error {
	return tx.sqlTx.Rollback()
}

// Close closes the database handles. The writer handle is only closed
// separately when it is a distinct *sql.DB.
func (db DB) Close() error {
	if db.writeDB != nil && db.writeDB != db.sqlDB {
		err := db.writeDB.Close()
		if err2 := db.sqlDB.Close(); err == nil {
			err = err2
		}
		return err
	}
	return db.sqlDB.Close()
}

// Ping reports whether the database is open and answering. It is the liveness
// check behind GET /health (M5-05a); a closed database returns an error.
func (db DB) Ping(ctx context.Context) error {
	return db.sqlDB.PingContext(ctx)
}
