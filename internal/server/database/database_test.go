package database

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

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
