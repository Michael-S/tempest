# M18-05 - Database contention metrics in the server snapshot

Milestone: M18 - Database concurrency and observability
Plan item: M18.5
Depends on: M18-01
Blocks: M18-06
Size: 2-3 days
Status: implemented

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

## Implementation notes

- `internal/server/database/dbstats.go` adds the exported `DBStats` snapshot
  struct and the unexported per-DB `dbStats` counters (typed `atomic.Int64`s;
  max duration via a CAS loop). `DB.Stats()` reads `sqlDB.Stats()` plus the
  writer handle's when it is a distinct `*sql.DB`, merges the counters and
  `os.Stat`s `<path>-wal`; a nil `stats`/`sqlDB` (zero DB) returns zero
  `DBStats{}` with `Available=false`, and a closed handle stays callable.
- `internal/server/database/database.go`: `DB` gains a `stats *dbStats`
  pointer (allocated once in `InitDB`, shared across DB copies; `DB` stays
  comparable for the existing `== DB{}` checks). `Tx` carries `stats`,
  `write` and `start`; `BeginTx`/`BeginWriteTx` record a busy begin failure and
  start the timer, `Commit`/`Rollback` call one `finish` helper that updates
  counts, duration sum and max, and treats `sql.ErrTxDone` as already finished
  so a rollback after a failed commit is not counted twice. Busy errors are
  counted at the deciding site (begin failure, commit failure, or the function
  error inside `runWriteAttempt`) once each.
- `internal/server/database/schema.go`: `InitDB` discovers the file path once
  with `databaseFilePath` and passes it to `openWriteHandle`; the stats value
  records the path for file databases and `""` for in-memory ones (so
  `WALAvailable=false`). `OpenExistingSQL` (`backup.go`) allocates an empty
  stats value so `Stats()` works for backup readers without a WAL path.
- `internal/server/resourcemon/snapshot.go` mirrors the struct as
  `resourcemon.DBStats` (identical JSON tags; no `database` import) and adds
  top-level `Database DBStats` (`json:"database"`) to `Snapshot`, appended
  after `interfaces` so existing JSON keys/order are unchanged.
  `internal/server/main/resources.go` maps `s.db.Stats()` in `Snapshot()`; a
  zero server/closed DB gives `available:false`.
- `internal/server/resourcemon/prometheus.go`: `emitDatabaseMetrics` appends one
  block after `emitInterfaceMetrics`, omitted entirely when `Available=false`.
  Metrics: `tempest_db_pool_open_connections`, `_idle_connections`,
  `_in_use_connections`, `_wait_count_total`, `_wait_seconds_total`,
  `tempest_db_busy_errors_total`, `tempest_db_write_tx_total`,
  `tempest_db_write_tx_rollbacks_total`,
  `tempest_db_write_tx_duration_seconds_sum`, `tempest_db_write_tx_duration_seconds_max`,
  `tempest_db_read_tx_total`, `tempest_db_read_tx_duration_seconds_sum`,
  `tempest_db_wal_bytes`. Seconds are formatted with
  `strconv.FormatFloat(..., 'f', -1, 64)` so values are plain decimals.
- `cmd/tempest/stats.go`: `printStatsTable` adds a `Database:` section (pool
  open/in-use/idle, pool waits, write committed/rolled back with average and
  max duration, read count/total, busy errors, WAL size via `humanBytes`), a
  `humanSeconds` helper, and `unavailable` labels for a missing DB snapshot or
  WAL file.
- `doc/troubleshoot.md` gains a "Database contention metrics" subsection under
  "Server resource snapshot" with the field/Prometheus table and interpretation
  guidance.
- Tests added: `TestDBStatsTracksWriteAndReadTransactions`,
  `TestDBStatsCountsBusyErrors`, `TestDBStatsWALBytesFromFileDatabase`,
  `TestDBStatsPerDatabase`, `TestOpenExistingSQLStatsSafe`
  (`internal/server/database/dbstats_test.go`);
  `TestPrometheusEmitsDatabaseMetrics` (`resourcemon_test.go`);
  `TestCLIStatsTablePrintsDatabaseSection` (`cmd/tempest/stats_test.go`, plus
  the existing snapshot/JSON tests extended);
  `TestSnapshotIncludesDatabaseSection` (servermain `resources_test.go`). RED
  proven by six mutations (write-tx count branch, busy recording, WAL stat,
  Prometheus emit, table `Available` branch, server mapping). `go test -race
  ./internal/server/database/...` passes.

### Deviations

1. `DBStats` carries two flags beyond R1's list: `available` (an open DB was
   snapshotted; zero server/closed DB is false) and `walAvailable` (the `-wal`
   stat succeeded). R1/R2/Pitfalls ask for an `Available`-style flag and
   "0/available=false" for memory/missing WAL; the second flag separates "WAL
   is 0 bytes right now" from "no WAL file can exist".
2. Busy errors are counted at the transaction sites, not inside `IsBusy`
   itself: `IsBusy(err)` is a package function with no DB receiver, so it
   cannot attribute an error to a database. Begin/commit failures and the
   `RetryWrite` function error are counted once each; an `IsBusy` call made
   elsewhere (e.g. a handler inspecting an error) does not increment the
   counter.
3. Pool numbers sum `sqlDB.Stats()` and, for file databases, the writer
   handle's `writeDB.Stats()`, so a fully used writer connection counts toward
   open/idle/in-use (up to 9 total). Writer-handle pool waits therefore appear
   as pool waits as well as write-transaction duration.
4. Write-transaction duration sum/max cover every completed write transaction
   (committed and rolled back); the table's average divides by committed count
   only, and a rolled-back write is counted in `writeTxRolledBack` separately.
5. The Prometheus block adds series beyond R4's example list (idle connections,
   write rollbacks, read duration sum) and is omitted when `available` is
   false, matching the process/cgroup sections' no-false-zero rule.
   `tempest_db_pool_wait_count_total` is emitted with `TYPE gauge` (it mirrors
   `sql.DBStats.WaitCount`); the other `_total` database series are counters.
6. `database.DBStats` and the resourcemon mirror are two structs mapped in
   `resources.go` (the Design's suggested no-import-cycle option); JSON tags
   are kept identical and a test asserts the keys in the server snapshot JSON.
