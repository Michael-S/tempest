# M18-05 - Database contention metrics in the server snapshot

Milestone: M18 - Database concurrency and observability
Plan item: M18.5
Depends on: M18-01
Blocks: M18-06
Size: 2-3 days
Status: planned

## Context

The server already exposes its own resource counters through the M9-01
snapshot: `resourcemon.Snapshot` (`internal/server/resourcemon/snapshot.go:17-26`)
contains process, Go runtime, service cgroup, Tempest in-process counters
(`TempestStats`, `snapshot.go:7-12`) and interface counters; the server fills
it in `(*server).Snapshot` (`internal/server/main/resources.go:22-50`); the
control socket serves it as `tempest stats`, whose table/JSON/Prometheus
renderers live in `cmd/tempest/stats.go` (`statsCommand` at line 30,
`printStatsTable` at line 114) and `internal/server/resourcemon/prometheus.go`
(`Prometheus` at line 17); `doc/troubleshoot.md:36-110` documents the output.

None of these report database health, so an operator cannot see whether the
SQLite single-writer lock, WAL growth, or the connection pool is the cause of
latency. `database.DB` currently wraps only `*sql.DB`
(`internal/server/database/database.go:121-131`) and exposes no counters;
`database/sql` already tracks pool `DBStats` (`WaitCount`, `WaitDuration`,
`InUse`, `Idle`, `OpenConnections`), but nothing samples it. M18-01 adds the
write-transaction path and busy classification where counters can hook in
without extra locking.

Line numbers are as of commit `09a73b8`.

## Goal

`tempest stats` (table, JSON, and Prometheus) reports database pool
saturation, write-transaction counts and latency, busy/lock-contention
counts, and the current WAL file size, so an operator can diagnose lock
contention and pool waits. Collection never blocks request handling, requires
no new HTTP listener, and degrades cleanly for in-memory/missing WAL files.

## Requirements

R1. Add database metrics collection in `internal/server/database`:
   - A `DBStats` struct with stable JSON names covering: pool open
     connections, idle connections, in-use connections, pool wait count and
     cumulative wait duration, busy-error count (from `IsBusy`/retry path and
     write-transaction acquisition failures), committed/rolled-back write
     transactions count, cumulative and maximum write-transaction duration,
     read transaction count and cumulative duration, and WAL bytes.
   - Track write/read transaction counts and durations in `DB.BeginTx`,
     `DB.BeginWriteTx`, `Tx.Commit`, `Tx.Rollback` (or wrapper types) with
     atomics or a mutex-protected snapshot so the hot path stays cheap and
     race-free (`go test -race` must pass). Busy errors increment when
     `RetryWrite`/`IsBusy` observes one (including the M18-01 retry path).
   - `DB.Stats() DBStats` returns a point-in-time snapshot combining these
     counters with `sqlDB.Stats()`/`writeDB.Stats()` and the WAL size.
     Discover the database file path once (from the M18-01 path discovery or
     `PRAGMA database_list`) and `os.Stat(path + "-wal")` at call time; a
     missing file, memory database, or stat error yields `WALBytes = 0` (or an
     `Available` flag consistent with other sections) without failing.
   - Counters are per-`DB` value, not package globals, so tests running many
     servers do not bleed into each other.

R2. Extend the resource snapshot:
   - Add `Database database.DBStats` (or a `resourcemon`-owned mirror struct
     if importing `database` from `resourcemon` would create an import cycle;
     in that case keep the JSON/field names identical and map in
     `resources.go`) as a top-level `database` field in
     `resourcemon.Snapshot`, and keep existing JSON keys unchanged.
   - Fill it in `(*server).Snapshot` from `s.db.Stats()`; zero server value
     and closed/absent DB return zero/available=false rather than panicking.
   - `resourcemon.Collect` and its callers compile with the new field.

R3. Extend the CLI table output (`printStatsTable`) with a compact database
   section (pool open/in-use, wait count/duration, write tx count and
   average/max duration, busy errors, WAL bytes human-formatted), and keep
   JSON round-tripping through `tempest stats --format json`.

R4. Extend Prometheus output with stable gauge/counter names, e.g.:
   `tempest_db_pool_open_connections`, `tempest_db_pool_in_use_connections`,
   `tempest_db_pool_wait_seconds_total`,
   `tempest_db_pool_wait_count_total`, `tempest_db_write_tx_total`,
   `tempest_db_write_tx_duration_seconds_sum`,
   `tempest_db_write_tx_duration_seconds_max`,
   `tempest_db_read_tx_total`, `tempest_db_busy_errors_total`,
   `tempest_db_wal_bytes`. Values are plain decimal numbers; no grain or
   account identifiers.

R5. Document the new fields in `doc/troubleshoot.md`'s "Server resource
   snapshot" section (brief table of metric meanings and what high busy
   errors or pool waits indicate). No new settings and no new HTTP listener.

No database schema change in this step.

## Design

Instrument inside the `database` package only: every caller already goes
through `DB`/`Tx`, so no handler changes are needed. Keep timing cheap
(`time.Since(start)` at Commit/Rollback), and record cumulative seconds plus a
max in nanoseconds as int64 atomics; `Stats()` is expected to be called rarely
(control socket) and may lock a small mutex to copy counters consistently.

WAL size is the only filesystem read; do it in `Stats()`, not per commit.
For memory databases (`isMemorySQLitePath`) report WAL bytes as 0 and note
`available=false` if the snapshot uses availability flags elsewhere. Note
that WAL growth is a symptom of long readers or missing checkpoints, so the
metric is a diagnostic gauge, not a value to optimize by calling
`wal_checkpoint` from `Stats()`.

Avoid importing `internal/server/database` from `resourcemon` if that pulls
internal server dependencies into the pure package; simplest is a plain
`DBStats` struct in `resourcemon` with identical JSON tags and a mapping in
`resources.go`, or move the JSON-able struct to `resourcemon` and have
`database` keep its own and map at the server boundary. Either way the
control-socket JSON field is `database`.

## Steps

1. Add counters and `DB.Stats()` in `internal/server/database/database.go`
   (plus a small `dbstats.go` if clearer), with unit tests for counters,
   transaction durations, busy increments, and WAL bytes on a file DB.
2. Extend `resourcemon.Snapshot`/JSON and `resources.go` mapping; update
   `resourcemon` and server snapshot tests and Prometheus tests.
3. Extend `cmd/tempest/stats.go` table formatting and its tests; update
   `cmd/tempest` fake/CLI tests if the stats JSON fixture changes.
4. Update `doc/troubleshoot.md` and run `./scripts/doc-check.sh`.

## Tests

- `TestDBStatsTracksWriteAndReadTransactions`: run a read tx, a write tx,
  and a rolled-back tx on a file-backed temp DB; assert counts and
  durations are non-zero/non-negative and rollbacks counted separately.
- `TestDBStatsCountsBusyErrors`: force a busy error (competing connection
  holds write lock while writer busy timeout is short in a test DSN, or call
  the busy-recording path via a package test); assert busy counter
  increments.
- `TestDBStatsWALBytesFromFileDatabase`: write rows, assert `Stats().WALBytes`
  > 0 for the `-wal` file; assert 0 for `:memory:`.
- `TestSnapshotIncludesDatabaseSection`: server snapshot JSON contains
  `database` with the expected keys and zero-safe values on a zero server.
- `TestPrometheusEmitsDatabaseMetrics`: names present with numeric values.
- `TestCLIStatsTablePrintsDatabaseSection`: table output contains the
  database rows and formats bytes.
- `go test -race ./internal/server/database/... -count=1`.

## Legacy import parity

No database schema change; no import mapping. Metrics are runtime-only and
are not imported or persisted.

## Definition of done

```
go test ./internal/server/database/... -count=1
go test -race ./internal/server/database/... -count=1
go test ./internal/server/resourcemon/... ./cmd/tempest/... -count=1
go test ./internal/server/main -run 'TestSnapshot|TestControl|TestStats' -count=1
make build
./scripts/run-tests.sh
./scripts/doc-check.sh
```

- `tempest stats` prints database pool/transaction/busy/WAL data in table,
  JSON and Prometheus forms.
- No new HTTP listener or settings entry; existing snapshot fields and JSON
  keys unchanged.
- `doc-check` passes with the troubleshooting docs updated.

## Pitfalls

- `tempest stats` runs over the control socket in the server process; do
  not call `s.db.Stats()` while holding `serverState`'s lock or any DB
  transaction.
- `sql.DB.Stats()` is safe to call concurrently, but the server's own
  counters need atomics or a mutex; run the race detector on the database
  tests.
- In-memory test databases have no WAL file; assert 0/available=false rather
  than treating a missing `-wal` as an error.
- The go-sqlite3 driver pool for `:memory:` is one connection; tests that
  create concurrent transactions must use a file-backed temp database.
- Keep the Prometheus output order stable and append the new metric lines in
  one block; existing formatter tests may compare exact output, so update
  them deliberately rather than loosening assertions.
- Do not add a `/metrics` HTTP endpoint here (M9-01 explicitly kept stats on
  the control socket).
- If `resourcemon` cannot import `database` without a cycle, do not move
  `database` code into `resourcemon`; mirror the plain struct and map it in
  `resources.go`.
