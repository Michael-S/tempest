# M10-03 - SQLite WAL, connection-pool bounds, and context-aware transactions

Milestone: M10 - Best-practices review
Plan item: M10.3 (review finding 3)
Depends on: nothing
Blocks: nothing
Size: 1-2 days
Status: implemented

## Context

`internal/server/database/database.go` (commit `a39ffae`):

```go
func sqliteDSN(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "_foreign_keys=on&_busy_timeout=5000"
}

func OpenSQL(path string) (*sql.DB, error) {
	return sql.Open("sqlite3", sqliteDSN(path))
}
```

`OpenPath` → `OpenSQL` → `InitDB` (migrations). `OpenSQL` is also used directly
by the backup/restore paths, the migrate CLI, offline/cert/install-package CLIs,
and the legacy importer:
`internal/server/backup/backup.go:467,480`, `restore.go:171,373`,
`internal/server/database/legacy/import.go:117,122`,
`cmd/tempest/migrate.go:31`, `offline.go:31`, `update.go:290`,
`install_package.go:58`, `cert.go:52`, `internal/e2e/harness.go:193`.

Observations:

- The DSN sets `_foreign_keys=on` and `_busy_timeout=5000` but **not** WAL.
  The default rollback journal serializes readers with a writer; this server
  runs a background grain resource sampler, scheduled jobs, and CLI processes
  against the same file. `legacy/import.go:119` calls
  `sqlDB.SetMaxOpenConns(1)` for its `:memory:`/snapshot connection, but the
  production `OpenSQL` leaves `database/sql` defaults (unbounded open
  connections; idle=2). SQLite allows one writer at a time; an unbounded pool
  plus rollback journal increases `SQLITE_BUSY` and lock-wait failures.
- Backups use `VACUUM INTO` (`database/backup.go:19`,
  `database/migrations.go:348-366`, `backup/backup.go:221`), which is
  WAL-safe and remains correct when WAL is enabled. `scripts/collect-ci-artifacts.sh`
  uses Python's sqlite3 backup API, also WAL-safe. Do not replace those with
  file copies.
- `DB.Begin` (`database.go:77`) wraps `db.sqlDB.Begin()` with no context; there
  are ~174 `.Begin()` call sites (including tests), many in request handlers
  that have `req.Context()` available. A shutdown or client disconnect cannot
  cancel a transaction/lock wait.

## Goal

File-backed Tempest databases run in WAL mode with bounded connection pools;
in-memory databases still work; new transaction code can use a context-aware
begin; existing behavior and backup/restore paths remain intact.

## Requirements

R1. In `internal/server/database/database.go`:

   - Add `_journal_mode=WAL&_synchronous=NORMAL` to the DSN for **file** paths
     only. Detect in-memory forms (`path == ":memory:"` or paths containing
     `mode=memory=` / a `:memory:` parameter) and leave those with the current
     settings (WAL is meaningless/unsupported for `:memory:`; it can also
     create `-wal`/`-shm` side files). Implement a small helper
     `isMemorySQLitePath(path string) bool` and unit-test it.
   - After `sql.Open`, configure the pool in one helper used by `OpenSQL`:
     - for in-memory paths: `SetMaxOpenConns(1)` (each connection to
       `:memory:` is a separate database; this is why `legacy/import.go` sets
       it manually today);
     - for file paths: a documented bound such as `SetMaxOpenConns(8)` (or a
       named constant), `SetMaxIdleConns(4)`, and
       `SetConnMaxLifetime(0)` unless there is a reason to recycle; keep the
       values as package constants with a comment explaining SQLite's
       single-writer model and WAL's read concurrency.
     - Do not override a caller's later `SetMaxOpenConns` (the legacy importer
       call stays valid).
   - Update the `sqliteDSN` doc comment: mention WAL/synchronous, foreign keys
     and busy timeout; keep the explanation of why DSN options are per
     connection.
   - Add `func (db DB) BeginTx(ctx context.Context) (Tx, error)` wrapping
     `db.sqlDB.BeginTx(ctx, nil)`. Keep `Begin()` for compatibility as a thin
     `BeginTx(context.Background())` wrapper with a comment that new code
     should pass a context. Do **not** silently change semantics of `Begin()`.

R2. Migrate non-test call sites that already have a `context.Context`
   (`req.Context()` in HTTP handlers, an explicit `ctx` parameter elsewhere)
   from `Begin()` to `BeginTx(ctx)`. Find them with:

   ```sh
   grep -rn --include='*.go' '\.Begin()' internal cmd pkg | grep -v _test.go
   ```

   Prioritize `internal/server/main` request handlers (`auth.go`,
   `sandstorm-api.go`, `sessions.go`, `invites.go`, `orgs.go`, etc.) and
   `internal/server/container/container.go` where a context is in scope.
   Packages with no context in scope (e.g. `database` internals, migrations,
   the legacy importer) may keep `Begin()` and say so in the commit message.
   If a handler's helper has no context parameter, pass `req.Context()` down
   only where it is a small change; do not perform a giant signature refactor
   in this step.

R3. Tests in `internal/server/database`:
   - `TestSQLiteDSNEnablesWALAndSync`: `sqliteDSN("/tmp/x.sqlite3")` contains
     `_journal_mode=WAL` and `_synchronous=NORMAL`, still contains
     `_foreign_keys=on` and `_busy_timeout=5000`, and uses `&` when the path
     already has `?`.
   - `TestSQLiteDSNMemoryDisablesWAL`: `:memory:` and
     `file:foo?mode=memory&cache=shared` do not get `_journal_mode=WAL`; check
     `isMemorySQLitePath` cases.
   - `TestOpenPathUsesWALAndBoundedPool`: open a temp file via `OpenPath` (or
     `OpenSQL`), query `PRAGMA journal_mode` -> `"wal"`, check
     `sqlDB.Stats().MaxOpenConnections == <bound>`; close and remove any
     `-wal`/`-shm` files (t.TempDir handles cleanup).
   - `TestOpenSQLMemorySingleConnection`: `OpenSQL(":memory:")` usable and
     `MaxOpenConnections == 1`; a create + query on `:memory:` succeeds.
   - `TestBeginTxCanceledContext`: `BeginTx` with an already-canceled context
     returns an error (no panic, no leaked connection); a normal `BeginTx`
     still commits/rolls back.
   - Assert existing backup tests (`VACUUM INTO` paths) still pass with WAL.

R4. Update the stale foreign-key comments? No — leave the comment cleanup to
   `M10-04`; do not touch them here beyond what is in `database.go`.

## Design

`go-sqlite3` honors DSN parameters on every pooled connection, which is why
the existing design puts `_foreign_keys`/`_busy_timeout` there. The same applies
to `_journal_mode=WAL` and `_synchronous=NORMAL`. Note that SQLite's
`journal_mode` is persistent in the database file: setting it on each new
connection is harmless and makes the intent explicit (and ensures a fresh file
gets WAL). `_busy_timeout=5000` remains the lock wait bound.

Pool guidance: SQLite supports many concurrent readers under WAL but one
writer. A pool bound of 8 with 4 idle is enough for the server's handlers and
background loops while capping file descriptors; `:memory:` must be 1.
Keep the constants unexported unless tests need them
(`maxOpenConnsFile`, `maxIdleConnsFile`), and test via `sql.DB.Stats()`.

`BeginTx` with a nil `*sql.TxOptions` is plain deferred begin. With SQLite,
`PRAGMA`/`busy_timeout` handles write-lock waits; a context cancellation
interrupts the wait in modern `go-sqlite3`. A canceled context test should not
depend on acquiring the write lock from a second connection (slow/flaky);
canceling before the call is deterministic.

## Steps

1. `internal/server/database/database.go`: add memory-path detection, extend
   the DSN, add pool configuration, add `BeginTx`, keep `Begin` compatible.
2. Update non-test call sites with contexts in scope from `Begin()` to
   `BeginTx(ctx)`; run `gofmt`.
3. Add tests in `internal/server/database/database_test.go` (create if absent)
   and confirm existing `TestForeignKeysEnforced`, backup, migration, and
   legacy importer tests pass.
4. Run the Definition of done checks; commit on
   `step/M10-03-sqlite-wal-context` as
   `M10-03: enable SQLite WAL, bound the pool, add context-aware transactions`.

## Tests

- `TestSQLiteDSNEnablesWALAndSync`
- `TestSQLiteDSNMemoryDisablesWAL`
- `TestOpenPathUsesWALAndBoundedPool`
- `TestOpenSQLMemorySingleConnection`
- `TestBeginTxCanceledContext`
- Existing database/backup/migration/legacy tests must pass unchanged.

## Legacy import parity

No schema or column change. The legacy importer opens the same DSN via
`database.OpenSQL` and already handles `:memory:` with one connection; its
tests must pass. `internal/server/database/legacy/import.go` and the `M7-05a`
parity table are otherwise untouched.

## Definition of done

- `make build` passes.
- `./scripts/run-tests.sh -count=1` passes (database, main handlers, backup,
  legacy importer, e2e).
- `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass.
- Manual check: opening a file DB creates `sandstorm.sqlite3-wal`/`-shm` while
  the server runs; `tempest backup` (or the backup unit tests) still produces
  a consistent `VACUUM INTO` snapshot; no stray `-wal` file ends up inside a
  backup archive.
- Branch `step/M10-03-sqlite-wal-context` merged to `main`; update `Status:`
  and the `M10-03` row in `00-index.md`.

## Pitfalls

- Do not enable WAL for `:memory:`; also do not call `SetMaxOpenConns(>1)` on a
  `:memory:` DB or every connection sees a different empty database. The
  legacy importer's explicit `SetMaxOpenConns(1)` at `import.go:119` must keep
  working (putting the bound inside `OpenSQL` before returning is fine; do not
  reset it later).
- `_journal_mode=WAL` can fail or be ignored on read-only/open-in-memory/network
  filesystems; `OpenSQL` should not turn that into an error at open time
  (DSN options are applied lazily by go-sqlite3). Don't add a startup query
  that fails hard.
- Tests that open a file DB and then copy the raw file without checkpointing
  can miss WAL contents. Existing code uses `VACUUM INTO`/sqlite backup API;
  do not add raw file copies.
- The 174 `.Begin()` call sites include tests; changing the signature of
  `Begin` would churn every test. Keep `Begin()` and add `BeginTx` instead.
- Avoid adding a global timeout to `BeginTx` (e.g. `context.WithTimeout` inside
  `BeginTx`); the caller owns deadlines.
- The existing `database.go` comment says "Tempest uses SQLite" — keep the
  package doc accurate about WAL and pool bounds.

## Implementation notes

Status: implemented. Branch `step/M10-03-sqlite-wal-context`, merged to `main`.

Post-step `internal/server/database/database.go` line map:
`isMemorySQLitePath` 42, `sqliteDSN` 72, `OpenSQL` 91, `BeginTx` 133,
`Begin` 141. `M10-04`'s context line range was updated to 57-82 (the
`sqliteDSN` function and its doc comment) and its quoted return line to the new `dsn :=`
form.

What changed:
- `sqliteDSN` appends `_journal_mode=WAL&_synchronous=NORMAL` for file paths
  only. `isMemorySQLitePath` recognises `:memory:`, `file::memory:`,
  `mode=memory` and `=:memory:` values (the last two extend R1's examples; no
  WAL parameters are emitted for any of them).
- `OpenSQL` configures the pool in one place: `SetMaxOpenConns(1)` for
  in-memory paths (also covering the importer's own `SetMaxOpenConns(1)` call)
  and `maxOpenConnsFile = 8`, `maxIdleConnsFile = 4`,
  `SetConnMaxLifetime(0)` for files. A caller's later bound still overrides it.
- `DB.BeginTx(ctx)` wraps `sqlDB.BeginTx(ctx, nil)`; `DB.Begin()` is a
  `BeginTx(context.Background())` wrapper with no added deadline.

R2 deviation (scope, not behavior): ~100 non-test call sites with `ctx` or
`req` already in scope were switched to `BeginTx(ctx)`/`BeginTx(req.Context())`
across `internal/server/main` and `internal/server/container/container.go`.
Three RPC methods whose context parameter was named `_` (`StayAwake`,
`BackgroundActivity`, `DismissNotification`) were renamed to `ctx` so they
could migrate. Helpers with no context parameter keep `Begin()`: the
database package internals (`migrations.go`, `queries.go` DB-level wrappers),
the legacy importer, background loops without a context (`demo.go`,
`diskquota.go`, `purge.go`, `schedule.go`, `stayawake.go`, `notify.go`,
`permwatch.go`, `tied.go`, `powerbox.go` helpers, `ipnetwork.go` audit,
`email.go` audit), the CLI commands, e2e harness, backup/restore helpers, and
pre-existing contextless helpers in `main` (`listAccounts`, `lookupSession`,
`revokeCurrentSession`, `csrfToken`, `inviteListData`, `resolveOrgHint`,
`restoreAccountID`, `packageForRestore`, `uniqueRestoreTitle`,
`restoreGrainData`, `publishedSite`, `installedAppVersions`, server profile
lookups, `admin_ops` delete helpers, `attachView`). Passing contexts down to
those would be a signature refactor, which R2 rules out.

Tests added in `internal/server/database/database_test.go`:
`TestSQLiteDSNEnablesWALAndSync`, `TestSQLiteDSNMemoryDisablesWAL`,
`TestOpenPathUsesWALAndBoundedPool`, `TestOpenSQLMemorySingleConnection`,
`TestBeginTxCanceledContext`. RED was proven by three mutations: removing the
memory guard from the WAL append failed the memory DSN test, changing the
in-memory pool to 2 failed the memory connection test, and replacing
`BeginTx(ctx, nil)` with `Begin()` failed the canceled-context test.

Verification: `make build`, `./scripts/run-tests.sh -count=1`,
`scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass. Baseline
`./scripts/run-tests.sh -count=1` failed on a flake in `TestConnectProxiesBytes`
(`t.TempDir` `directory not empty` cleanup; that test opens a raw `sql.Open`
file DSN without `OpenSQL`, so it did not exercise the WAL change and reproduced
intermittently on the pre-change tree too; the audit-write/DB-close race was
fixed later). The final
full run passed. The manual WAL side-file check is covered by
`TestOpenPathUsesWALAndBoundedPool`, and the backup suite's exact archive entry
list confirms no `-wal`/`-shm` file enters a backup archive.
