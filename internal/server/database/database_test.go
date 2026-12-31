package database

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func TestSQLiteDSNEnablesWALAndSync(t *testing.T) {
	for _, path := range []string{"/tmp/x.sqlite3", "/tmp/x.sqlite3?cache=shared"} {
		dsn := sqliteDSN(path)
		for _, want := range []string{
			"_journal_mode=WAL",
			"_synchronous=NORMAL",
			"_foreign_keys=on",
			"_busy_timeout=5000",
		} {
			require.Contains(t, dsn, want, "DSN for %q", path)
		}
		require.True(t, strings.HasPrefix(dsn, path), "DSN must keep the path prefix")
	}
	require.Contains(t, sqliteDSN("/tmp/x.sqlite3?cache=shared"), "?cache=shared&_foreign_keys=on")
}

func TestSQLiteDSNMemoryDisablesWAL(t *testing.T) {
	memory := []string{
		":memory:",
		"file::memory:?cache=shared",
		"file:foo?mode=memory&cache=shared",
		"file:foo?cache=shared&mode=memory",
	}
	file := []string{
		"/tmp/x.sqlite3",
		"/tmp/x.sqlite3?cache=shared",
		"file:/tmp/x.sqlite3?mode=rw",
	}
	for _, path := range memory {
		require.True(t, isMemorySQLitePath(path), "isMemorySQLitePath(%q)", path)
		dsn := sqliteDSN(path)
		require.NotContains(t, dsn, "_journal_mode=WAL", "in-memory DSN for %q", path)
		require.NotContains(t, dsn, "_synchronous=NORMAL", "in-memory DSN for %q", path)
		require.Contains(t, dsn, "_foreign_keys=on")
		require.Contains(t, dsn, "_busy_timeout=5000")
	}
	for _, path := range file {
		require.False(t, isMemorySQLitePath(path), "isMemorySQLitePath(%q)", path)
	}
}

func TestOpenPathUsesWALAndBoundedPool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.sqlite3")
	db, err := OpenPath(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var mode string
	require.NoError(t, db.sqlDB.QueryRow("PRAGMA journal_mode").Scan(&mode))
	require.Equal(t, "wal", mode)
	require.Equal(t, maxOpenConnsFile, db.sqlDB.Stats().MaxOpenConnections)
}

func TestOpenSQLMemorySingleConnection(t *testing.T) {
	sqlDB, err := OpenSQL(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	require.Equal(t, 1, sqlDB.Stats().MaxOpenConnections)
	_, err = sqlDB.Exec(`CREATE TABLE t (x INTEGER)`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO t (x) VALUES (42)`)
	require.NoError(t, err)
	var x int
	require.NoError(t, sqlDB.QueryRow(`SELECT x FROM t`).Scan(&x))
	require.Equal(t, 42, x)

	var mode string
	require.NoError(t, sqlDB.QueryRow("PRAGMA journal_mode").Scan(&mode))
	require.Equal(t, "memory", mode)
}

func TestSQLiteDSNWriterKeepsSettings(t *testing.T) {
	dsn := sqliteDSNMode("/tmp/x.sqlite3", "immediate")
	for _, want := range []string{
		"_journal_mode=WAL",
		"_synchronous=NORMAL",
		"_foreign_keys=on",
		"_busy_timeout=5000",
		"_txlock=immediate",
	} {
		require.Contains(t, dsn, want)
	}
}

func TestIsBusy(t *testing.T) {
	require.True(t, IsBusy(sqlite3.Error{Code: sqlite3.ErrBusy}))
	require.True(t, IsBusy(sqlite3.Error{Code: sqlite3.ErrLocked}))
	require.True(t, IsBusy(&sqlite3.Error{Code: sqlite3.ErrBusy}))
	require.False(t, IsBusy(sqlite3.Error{Code: sqlite3.ErrConstraint}))
	require.False(t, IsBusy(errors.New("other")))
	require.False(t, IsBusy(nil))
}

// openLockedFileDB returns a migrated file-backed DB and a second raw
// connection that can hold the write lock, plus a helper to end that lock.
func openLockedFileDB(t *testing.T) (DB, *sql.Conn) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lock.sqlite3")
	db, err := OpenPath(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.sqlDB.Exec(`CREATE TABLE t (x INTEGER NOT NULL)`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(`INSERT INTO t (x) VALUES (1)`)
	require.NoError(t, err)

	other, err := sql.Open("sqlite3", sqliteDSN(path))
	require.NoError(t, err)
	other.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = other.Close() })
	conn, err := other.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return db, conn
}

func TestBeginWriteTxAcquiresWriteLockBeforeRead(t *testing.T) {
	db, otherConn := openLockedFileDB(t)
	ctx := context.Background()

	// A deferred read-then-write transaction that read a snapshot before a
	// competing commit fails instantly on its upgrade.
	readTx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	var x int
	require.NoError(t, readTx.sqlTx.QueryRow(`SELECT x FROM t LIMIT 1`).Scan(&x))
	_, err = otherConn.ExecContext(ctx, `BEGIN IMMEDIATE`)
	require.NoError(t, err)
	_, err = otherConn.ExecContext(ctx, `INSERT INTO t (x) VALUES (2)`)
	require.NoError(t, err)
	_, err = otherConn.ExecContext(ctx, `COMMIT`)
	require.NoError(t, err)
	_, err = readTx.sqlTx.Exec(`INSERT INTO t (x) VALUES (3)`)
	require.Error(t, err)
	require.True(t, IsBusy(err), "deferred upgrade must surface SQLITE_BUSY, got %v", err)
	require.NoError(t, readTx.Rollback())

	// BEGIN IMMEDIATE waits on _busy_timeout for the competing writer and
	// then commits.
	_, err = otherConn.ExecContext(ctx, `BEGIN IMMEDIATE`)
	require.NoError(t, err)
	_, err = otherConn.ExecContext(ctx, `INSERT INTO t (x) VALUES (4)`)
	require.NoError(t, err)
	go func() {
		time.Sleep(150 * time.Millisecond)
		_, _ = otherConn.ExecContext(ctx, `COMMIT`)
	}()
	start := time.Now()
	writeTx, err := db.BeginWriteTx(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond,
		"BeginWriteTx must wait for the competing writer")
	_, err = writeTx.sqlTx.Exec(`INSERT INTO t (x) VALUES (5)`)
	require.NoError(t, err)
	require.NoError(t, writeTx.Commit())

	var n int
	require.NoError(t, db.sqlDB.QueryRow(`SELECT COUNT(*) FROM t`).Scan(&n))
	require.Equal(t, 4, n)
}

func TestRetryWriteRetriesBusyAndStopsOnContextCancel(t *testing.T) {
	db, _ := openLockedFileDB(t)

	// A busy failure is retried; the second attempt succeeds.
	attempts := 0
	err := RetryWrite(context.Background(), db, func(tx Tx) error {
		attempts++
		if attempts == 1 {
			return sqlite3.Error{Code: sqlite3.ErrBusy}
		}
		_, err := tx.sqlTx.Exec(`INSERT INTO t (x) VALUES (10)`)
		return err
	})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	var n int
	require.NoError(t, db.sqlDB.QueryRow(`SELECT COUNT(*) FROM t WHERE x = 10`).Scan(&n))
	require.Equal(t, 1, n)

	// Canceling the context stops the backoff loop.
	ctx, cancel := context.WithCancel(context.Background())
	attempts = 0
	err = RetryWrite(ctx, db, func(tx Tx) error {
		attempts++
		if attempts == 2 {
			cancel()
		}
		return sqlite3.Error{Code: sqlite3.ErrBusy}
	})
	require.Error(t, err)
	require.True(t, IsBusy(err))
	require.Equal(t, 2, attempts)
}

func TestRetryWriteDoesNotRetryNonBusyError(t *testing.T) {
	db, _ := openLockedFileDB(t)
	sentinel := errors.New("boom")
	attempts := 0
	err := RetryWrite(context.Background(), db, func(tx Tx) error {
		attempts++
		return sentinel
	})
	require.ErrorIs(t, err, sentinel)
	require.Equal(t, 1, attempts)
}

func TestBeginWriteTxOnMemoryDatabase(t *testing.T) {
	sqlDB, err := OpenSQL(":memory:")
	require.NoError(t, err)
	db, err := InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.Equal(t, db.sqlDB, db.writeDB, "in-memory DB must reuse its single handle")

	tx, err := db.BeginWriteTx(context.Background())
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(`CREATE TABLE t (x INTEGER)`)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(`INSERT INTO t (x) VALUES (7)`)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	var x int
	require.NoError(t, db.sqlDB.QueryRow(`SELECT x FROM t`).Scan(&x))
	require.Equal(t, 7, x)
}

func TestBeginTxCanceledContext(t *testing.T) {
	sqlDB, err := OpenSQL(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := InitDB(sqlDB)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = db.BeginTx(ctx)
	require.Error(t, err)

	tx, err := db.BeginTx(context.Background())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx, err = db.BeginTx(context.Background())
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())

	// The pool must not have leaked a connection on the failed begin.
	// A fresh transaction still works.
	tx, err = db.BeginTx(context.Background())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
}
