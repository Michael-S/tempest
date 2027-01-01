# Database

Tempest keeps all platform metadata in one embedded SQLite database. Grain
application data lives on disk under `<localstatedir>/sandstorm/grains/`; the
database is the metadata and control plane, not an application data store.

## Architecture

- One SQLite file at `<localstatedir>/sandstorm/sandstorm.sqlite3`
  (`database.DBPath()`). The schema is created and upgraded by the ordered
  migration list in `internal/server/database/migrations.go` (`Migrate`,
  `InitDB`); migrations are append-only and each runs in its own transaction.
- File-backed databases run in WAL mode with `synchronous=NORMAL`. Readers
  proceed while a single writer commits; WAL is persistent in the file, and
  the DSN sets it on every connection so a fresh database starts in WAL.
- The reader connection pool is bounded to 8 open / 4 idle connections
  (`OpenSQL`). Write transactions use a second, single-connection handle
  (`openWriteHandle`) opened with `_txlock=immediate`, so `BEGIN IMMEDIATE`
  takes the write lock up front and waits on `busy_timeout` instead of failing
  a deferred transaction's read-to-write upgrade.
- In-memory databases (`:memory:` and the `file:` URI variants recognised by
  `isMemorySQLitePath`) use one connection and no WAL parameters, because each
  pooled connection to `:memory:` is a separate database.
- Foreign keys are enforced on every connection through `_foreign_keys=on` in
  the DSN, and `busy_timeout` is 5 seconds.

The SQL lives in `internal/server/database/` (`queries_*.go`, `admin.go`,
`convert.go`, `orgs.go`, `transfers.go`, `migrations.go`, `backup.go`, and the
legacy importer under `legacy/`). Other packages talk to the database only
through methods on `database.DB`, `database.Tx` and the exported helpers.

## Transaction rules

- Reads use `db.BeginTx(ctx)` / `db.Begin()`. Pass the request or operation
  context where one exists; `BeginTx` adds no deadline of its own.
- Writes use `db.BeginWriteTx(ctx)` / `db.BeginWrite()`. Do not write in a
  read transaction: a deferred read that later upgrades can fail immediately
  with `SQLITE_BUSY` even with `busy_timeout` set.
- Use `database.RetryWrite(ctx, db, fn)` for a write that may contend with
  another connection (the server and a CLI, a migration backup). It retries
  only `database.IsBusy` failures, up to 5 attempts with 10/20/40/80 ms
  backoff, aborting if the context is cancelled. Non-busy errors return
  immediately.
- One transaction, one connection. Never read settings, or open a second
  database connection, while a transaction is open: the layered settings
  source queries the `settings` table on its own connection, which deadlocks
  on a file-backed database and panics on an in-memory one. Snapshot settings
  values before `BeginTx`, or close the transaction first. A transaction-scoped
  helper takes a `database.Tx` parameter instead of opening `db.Begin()`
  itself.
- Transaction granularity: externally visible mutations stay one atomic
  transaction (the legacy importer, account conversion). Periodic, repeatable
  maintenance work (retention deletes, disk-usage updates) writes in bounded
  batches, each in its own short write transaction, so the single writer lock
  is released between batches and partial progress survives a failure.
- `database.IsBusy` is the single SQLite lock-contention predicate
  (`SQLITE_BUSY` / `SQLITE_LOCKED`); it is used by `RetryWrite` and the
  contention counters. Put the write first in a transaction, or use one of the
  two mechanisms above, rather than retrying after a busy read-upgrade.

## Dialect inventory

Tempest targets SQLite through `github.com/mattn/go-sqlite3` (cgo). The
SQLite-specific surface is confined to `internal/server/database/`:

- Driver registration: the only non-test import of `go-sqlite3` is
  `internal/server/database/database.go`. `IsBusy` also uses `sqlite3.Error`
  to classify lock failures.
- DSN parameters and connection setup: `sqliteDSN`, `sqliteDSNMode`,
  `sqliteDSNWith`, `isMemorySQLitePath`, `OpenSQL`, `OpenPath`/`Open` in
  `database.go`. Parameters in use: `_foreign_keys=on`, `_busy_timeout=5000`,
  `_journal_mode=WAL`, `_synchronous=NORMAL`, and `_txlock=immediate` for the
  writer handle.
- Schema introspection pragmas, each behind a named helper:
  - `PRAGMA database_list` in `databaseFilePath` (`migrations.go`) discovers
    the on-disk main database path for the pre-migration backup and the writer
    handle.
  - `PRAGMA table_info(<table>)` in `addColumnIfMissing` (`migrations.go`)
    guards the in-place column migrations.
  - `PRAGMA integrity_check` in `IntegrityCheck` (`backup.go`) validates a
    restore before the live tree is swapped.
  - `sqlite_master` queries live in `hasTable` (`migrations.go`) and
    `internal/server/database/importtarget.go` (table listing for the import
    gate).
- Backups and snapshots: `VacuumInto(sqlDB, path)` (`backup.go`) is the one
  implementation of `VACUUM INTO`; both the whole-server backup
  (`snapshotDatabase` in `internal/server/backup/backup.go`) and the pre-migration backup
  (`backupBeforeMigration` in `migrations.go`) call it. It writes a consistent
  snapshot of a live database and requires a destination that does not exist
  and no open transaction.
- `AUTOINCREMENT`: integer primary keys on `auditLog`, `activity` and
  `scheduledJobs` in the v1 schema (`initialSchemaStatements` in
  `migrations.go`).
- Partial indexes: `sturdyrefs_grain_object`,
  `keyringentries_account_grain_object`, `mailboxes_one_active`, and
  `grains_deletedAt` (added by migration 27) rely on SQLite's `WHERE` clause
  on `CREATE INDEX`.
- Upsert / conflict clauses: `ON CONFLICT ... DO NOTHING` / `DO UPDATE` in
  `queries_*.go`, `orgs.go`, `publish.go`, and `INSERT OR IGNORE` in
  `ldap.go`.
- Placeholders: the query layer uses `?` positional placeholders throughout.
- Conventions stored in SQLite types: booleans are `INTEGER` columns
  (0/1), and timestamps are Unix seconds (`INTEGER`), converted in Go.
- Error-code classification: `database.IsBusy` maps `sqlite3.Error` codes to
  the busy predicate; `DB.Stats()` (M18-05) reports pool counters, transaction
  counts/durations, busy errors, and the `-wal` file size.

`dialect_gate_test.go` enforces the boundary: no non-test `.go` file outside
`internal/server/database/` may import `go-sqlite3` or contain SQLite-only SQL
tokens in string literals. The token list is
`PRAGMA `, `VACUUM INTO`, `AUTOINCREMENT`, `INSERT OR `, `_journal_mode`,
`_txlock`, `_busy_timeout`, and `sqlite_master`. Comments and documentation are
not scanned; a file that needs a legitimate non-SQL match must add an entry to
the test's commented allowlist.

## Using the database in tests

Package tests normally open an in-memory database through the database
package's helpers. Remember that each pooled connection to `:memory:` is a
separate database, so tests that exercise background goroutines, a second
handle, or `PRAGMA database_list` path discovery need a file-backed database
in `t.TempDir()` instead. See [Testing](testing.md) for the suite layout and
commands.

## Porting to another SQL engine

The query wrapper layer, transaction call sites, and most handler code do not
need to change; the work is concentrated in `internal/server/database/`:

1. Replace the driver import and `database/sql` driver name, and add a
   server-engine configuration and install/connection story (DSN, credentials,
   pool sizing) to settings and operator docs.
2. Rewrite the DSN/pool setup (`sqliteDSN*`, `OpenSQL`, `openWriteHandle`) and
   move pool tuning (max open/idle connections, timeouts) to the new engine.
3. Map `?` placeholders to the engine's form (`$n` for PostgreSQL) across the
   query files and the migration DDL.
4. Replace the `PRAGMA` introspection helpers (`databaseFilePath`,
   `addColumnIfMissing`, `IntegrityCheck`, the `sqlite_master` lookups) with
   the engine's catalog queries or a migration-tool equivalent.
5. Reimplement `VacuumInto` and the backup/restore snapshot strategy (for
   example `pg_dump` or a snapshot-capable connection), keeping the guarantee
   that a snapshot is consistent on a live database and needs no open
   transaction.
6. Migrate the DDL: `AUTOINCREMENT` primary keys, partial-index `WHERE`
   clauses, `ON CONFLICT` / `INSERT OR` forms, boolean-in-`INTEGER` and
   Unix-seconds timestamp conventions, and SQLite's type affinity.
7. Adapt migrations and test fixtures that assume `:memory:` or a single
   local connection, and replace `IsBusy`'s SQLite error-code mapping with the
   new engine's transient-contention errors. `RetryWrite` and the transaction
   APIs stay as they are.
8. Update the dialect gate's token list and allowlist to match the new
   engine's dialect markers.
