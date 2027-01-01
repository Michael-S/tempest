package database

import (
	"os"
	"sync/atomic"
	"time"
)

// DBStats is a point-in-time snapshot of the database pool and transaction
// counters for `tempest stats` (M18-05). Field names are the stable JSON
// contract; internal/server/resourcemon mirrors this struct with the same
// tags so the pure resourcemon package need not import the cgo driver.
type DBStats struct {
	// Available is true when the snapshot came from an open database. A zero
	// DB (no database configured) or a closed handle reports false.
	Available bool `json:"available"`

	PoolOpenConnections     int     `json:"poolOpenConnections"`
	PoolIdleConnections     int     `json:"poolIdleConnections"`
	PoolInUseConnections    int     `json:"poolInUseConnections"`
	PoolWaitCount           int64   `json:"poolWaitCount"`
	PoolWaitDurationSeconds float64 `json:"poolWaitDurationSeconds"`

	// BusyErrors counts SQLite lock-contention failures observed by the
	// transaction paths (begin, commit, rollback, or the function inside
	// RetryWrite).
	BusyErrors int64 `json:"busyErrors"`

	WriteTxCommitted          int64   `json:"writeTxCommitted"`
	WriteTxRolledBack         int64   `json:"writeTxRolledBack"`
	WriteTxDurationSecondsSum float64 `json:"writeTxDurationSecondsSum"`
	WriteTxDurationSecondsMax float64 `json:"writeTxDurationSecondsMax"`

	ReadTxCount              int64   `json:"readTxCount"`
	ReadTxDurationSecondsSum float64 `json:"readTxDurationSecondsSum"`

	// WALBytes is the size of the database's -wal file at call time.
	// WALAvailable is false for in-memory databases or when the file could
	// not be stat'ed; WALBytes is then 0.
	WALBytes     int64 `json:"walBytes"`
	WALAvailable bool  `json:"walAvailable"`
}

// dbStats holds the per-DB counters. It is allocated once in InitDB (or
// OpenExistingSQL) and shared by pointer across copies of the DB value, so
// every handle derived from one open database reports the same counters and
// separate DBs never bleed into each other. The hot paths only do atomics.
type dbStats struct {
	// path is the database file path, or "" for in-memory/unknown databases
	// (WAL size is not reported for those).
	path string

	busyErrors           atomic.Int64
	writeTxCommitted     atomic.Int64
	writeTxRolledBack    atomic.Int64
	writeTxDurationNanos atomic.Int64
	writeTxMaxNanos      atomic.Int64
	readTxCount          atomic.Int64
	readTxDurationNanos  atomic.Int64
}

// recordBusy increments the busy-error counter when err is SQLite lock
// contention. A nil stats pointer (a zero DB value) is a no-op.
func (s *dbStats) recordBusy(err error) {
	if s != nil && err != nil && IsBusy(err) {
		s.busyErrors.Add(1)
	}
}

// recordMax updates dst to v when v is larger, using a CAS loop so concurrent
// transactions cannot lose the maximum.
func recordMax(dst *atomic.Int64, v int64) {
	for {
		cur := dst.Load()
		if v <= cur {
			return
		}
		if dst.CompareAndSwap(cur, v) {
			return
		}
	}
}

func nanosToSeconds(n int64) float64 {
	return float64(n) / float64(time.Second)
}

// Stats returns a point-in-time snapshot of the database pool and transaction
// counters combined with the current WAL file size. It is safe to call on a
// zero DB value and on a closed database: both report Available=false with
// zero counters rather than panicking or failing.
//
// The WAL size is the only filesystem read, and it happens here rather than
// per commit; a missing -wal file, an in-memory database or a stat error
// leaves WALBytes at 0 with WALAvailable=false.
func (db DB) Stats() DBStats {
	if db.stats == nil || db.sqlDB == nil {
		return DBStats{}
	}
	pool := db.sqlDB.Stats()
	open, idle, inUse := pool.OpenConnections, pool.Idle, pool.InUse
	waitCount, waitDur := pool.WaitCount, pool.WaitDuration
	// The writer handle is a second *sql.DB for file-backed databases; its
	// single connection and any pool waits belong in the totals too.
	if db.writeDB != nil && db.writeDB != db.sqlDB {
		ws := db.writeDB.Stats()
		open += ws.OpenConnections
		idle += ws.Idle
		inUse += ws.InUse
		waitCount += ws.WaitCount
		waitDur += ws.WaitDuration
	}
	st := db.stats
	out := DBStats{
		Available:                 true,
		PoolOpenConnections:       open,
		PoolIdleConnections:       idle,
		PoolInUseConnections:      inUse,
		PoolWaitCount:             waitCount,
		PoolWaitDurationSeconds:   waitDur.Seconds(),
		BusyErrors:                st.busyErrors.Load(),
		WriteTxCommitted:          st.writeTxCommitted.Load(),
		WriteTxRolledBack:         st.writeTxRolledBack.Load(),
		WriteTxDurationSecondsSum: nanosToSeconds(st.writeTxDurationNanos.Load()),
		WriteTxDurationSecondsMax: nanosToSeconds(st.writeTxMaxNanos.Load()),
		ReadTxCount:               st.readTxCount.Load(),
		ReadTxDurationSecondsSum:  nanosToSeconds(st.readTxDurationNanos.Load()),
	}
	if st.path != "" {
		if fi, err := os.Stat(st.path + "-wal"); err == nil {
			out.WALBytes = fi.Size()
			out.WALAvailable = true
		}
	}
	return out
}
