package database

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestDBStatsTracksWriteAndReadTransactions covers M18-05 R1: committed and
// rolled-back write transactions, read transactions and their durations are
// counted per DB.
func TestDBStatsTracksWriteAndReadTransactions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stats.sqlite3")
	db, err := OpenPath(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()

	// A read transaction.
	readTx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	require.NoError(t, readTx.Commit())

	// A committed write transaction, with a little work so its duration is
	// measurably non-zero.
	err = RetryWrite(ctx, db, func(tx Tx) error {
		time.Sleep(2 * time.Millisecond)
		_, err := tx.sqlTx.Exec(`INSERT INTO settings (name, value, updatedAt) VALUES ('stats.test', '1', 0)`)
		return err
	})
	require.NoError(t, err)

	// A rolled-back write transaction.
	rollTx, err := db.BeginWriteTx(ctx)
	require.NoError(t, err)
	_, err = rollTx.sqlTx.Exec(`INSERT INTO settings (name, value, updatedAt) VALUES ('stats.test2', '2', 0)`)
	require.NoError(t, err)
	require.NoError(t, rollTx.Rollback())

	st := db.Stats()
	require.True(t, st.Available)
	require.Equal(t, int64(1), st.WriteTxCommitted)
	require.Equal(t, int64(1), st.WriteTxRolledBack)
	require.Equal(t, int64(1), st.ReadTxCount)
	require.Greater(t, st.WriteTxDurationSecondsSum, 0.0)
	require.GreaterOrEqual(t, st.WriteTxDurationSecondsMax, st.WriteTxDurationSecondsSum/2,
		"the max is at least the average of the two completed writes")
	require.GreaterOrEqual(t, st.ReadTxDurationSecondsSum, 0.0)
	require.Equal(t, int64(0), st.BusyErrors)
	require.GreaterOrEqual(t, st.PoolOpenConnections, 1)
	require.GreaterOrEqual(t, st.PoolOpenConnections, st.PoolInUseConnections)
}

// TestDBStatsCountsBusyErrors covers the RetryWrite/IsBusy path: a busy error
// returned by the transaction function increments BusyErrors once and is
// retried.
func TestDBStatsCountsBusyErrors(t *testing.T) {
	db, _ := openLockedFileDB(t)
	ctx := context.Background()

	attempts := 0
	err := RetryWrite(ctx, db, func(tx Tx) error {
		attempts++
		if attempts == 1 {
			return sqlite3.Error{Code: sqlite3.ErrBusy}
		}
		_, err := tx.sqlTx.Exec(`INSERT INTO t (x) VALUES (10)`)
		return err
	})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)

	st := db.Stats()
	require.Equal(t, int64(1), st.BusyErrors, "one busy attempt counted once")
	require.Equal(t, int64(1), st.WriteTxRolledBack)
	require.Equal(t, int64(1), st.WriteTxCommitted)
}

// TestDBStatsWALBytesFromFileDatabase covers the WAL gauge: > 0 on a written
// file database, 0/available=false for in-memory and zero DBs.
func TestDBStatsWALBytesFromFileDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal-stats.sqlite3")
	db, err := OpenPath(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	ctx := context.Background()
	tx, err := db.BeginWriteTx(ctx)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(`INSERT INTO settings (name, value, updatedAt) VALUES ('stats.wal', 'payload', 0)`)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	st := db.Stats()
	require.True(t, st.WALAvailable)
	require.Greater(t, st.WALBytes, int64(0))
	// The writer's WAL is a real file next to the database.
	require.NotEmpty(t, db.stats.path)
	require.Equal(t, path, db.stats.path)

	// In-memory: no WAL file, never an error.
	sqlDB, err := OpenSQL(":memory:")
	require.NoError(t, err)
	mem, err := InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = mem.Close() })
	mst := mem.Stats()
	require.True(t, mst.Available)
	require.False(t, mst.WALAvailable)
	require.Equal(t, int64(0), mst.WALBytes)

	// Zero DB value: zero snapshot, no panic.
	var zero DB
	zst := zero.Stats()
	require.False(t, zst.Available)
	require.Equal(t, DBStats{}, zst)
}

// TestDBStatsPerDatabase ensures counters are per-DB values and close is safe.
func TestDBStatsPerDatabase(t *testing.T) {
	open := func(name string) DB {
		db, err := OpenPath(filepath.Join(t.TempDir(), name))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	a, b := open("a.sqlite3"), open("b.sqlite3")
	tx, err := a.BeginWriteTx(context.Background())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.Equal(t, int64(1), a.Stats().WriteTxCommitted)
	require.Equal(t, int64(0), b.Stats().WriteTxCommitted)

	// A closed database keeps Stats() callable without panicking.
	closed, err := OpenPath(filepath.Join(t.TempDir(), "closed.sqlite3"))
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	st := closed.Stats()
	require.True(t, st.Available, "the handle is still a snapshot source; pool numbers read 0")
	require.Equal(t, int64(0), st.WriteTxCommitted)
}

// TestOpenExistingSQLStatsSafe checks the backup helper's DB value reports a
// snapshot (pool numbers, no WAL path) instead of panicking.
func TestOpenExistingSQLStatsSafe(t *testing.T) {
	sqlDB, err := OpenSQL(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db := OpenExistingSQL(sqlDB)
	st := db.Stats()
	require.True(t, st.Available)
	require.False(t, st.WALAvailable)
	require.Equal(t, int64(0), st.WALBytes)
}
