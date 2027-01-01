# M18-06 - SQLite dialect quarantine and portability notes

Milestone: M18 - Database concurrency and observability
Plan item: M18.6
Depends on: M18-01, M18-05
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

Tempest's SQL is centralized under `internal/server/database/` (~15k lines of
Go across `queries_*.go`, `admin.go`, `convert.go`, `orgs.go`, `transfers.go`,
`migrations.go`, `backup.go`, `legacy/import.go`), but SQLite-specific details
are not fully quarantined yet:

- Driver import: `internal/server/database/database.go:19` registers
  go-sqlite3; `internal/server/database/legacy/import.go:18` has a redundant
  blank import; `internal/server/main/sandstorm-api.go:14` imported it for
  `isSQLiteBusy` (M18-01 moves that predicate to `database.IsBusy` and
  removes the import).
- Connection/DSN specifics: `sqliteDSN` (`database.go:57-85`) sets
  `_foreign_keys`, `_busy_timeout`, `_journal_mode=WAL`, `_synchronous=NORMAL`,
  and M18-01 adds `_txlock=immediate` for the writer handle; `OpenSQL`,
  `OpenPath`/`Open` (`database.go:91-118`) and `isMemorySQLitePath`
  (`database.go:42-55`) encode SQLite-only behavior.
- SQLite-only SQL and pragmas: `PRAGMA database_list` (`migrations.go:701`),
  `PRAGMA table_info` in `addColumnIfMissing` (`migrations.go:1124`),
  `PRAGMA integrity_check` (`database/backup.go:31`), `VACUUM INTO`
  (`migrations.go:691`, `database/backup.go:19`), `AUTOINCREMENT` (`auditLog`,
  `activity`, `scheduledJobs` in the v1 DDL), partial indexes
  (`sturdyrefs_grain_object`, `keyringentries_account_grain_object`,
  `mailboxes_one_active`, `grains_deletedAt` added by M18-03), upserts/OR
  clauses in query files, boolean columns stored as INTEGER, and `?`
  placeholders throughout `queries_*.go`.
- Error-code classification lives in `database.IsBusy` after M18-01, and
  SQLite lock behavior (`SQLITE_BUSY` on deferred upgrades, busy timeout) is
  explained only in code comments.

There is no `doc/develop/database.md` (the `doc/develop/` pages are
accessibility, api-compat, ci, debugging, i18n, packaging, sandbox,
shell-bridge, testing; `mkdocs.yml:21-28` lists them). A future move to
PostgreSQL would otherwise require rediscovering the dialect inventory and
which helpers must change.

Line numbers are as of commit `09a73b8`.

## Goal

The SQLite dependency surface is documented and mechanically gated: a
developer doc explains the database architecture, transaction rules and
dialect inventory, the few SQLite-specific helpers live behind named
functions in `internal/server/database`, and a test fails when a package
outside the database layer imports go-sqlite3 or embeds SQLite-only SQL
tokens. Behavior and schema are unchanged.

## Requirements

R1. Add `doc/develop/database.md` (linked from `mkdocs.yml` under
   `Develop`, next to the other develop pages) covering:
   - architecture: one SQLite file at `<localstatedir>/sandstorm/sandstorm.sqlite3`,
     WAL + `synchronous=NORMAL`, connection pool bounds, single writer,
     WAL reader concurrency; grain app data lives on disk (not in SQLite),
     so SQLite is the metadata/control plane;
   - transaction rules from M18-01/M18-02: reads use `BeginTx`/`Begin`,
     writes use `BeginWriteTx`/`BeginWrite`, `RetryWrite` for contention,
     never read settings or open a second connection inside a transaction,
     periodic maintenance batches while interactive mutations stay atomic;
   - dialect inventory with file references: DSN parameters and
     `isMemorySQLitePath`, `_txlock` writer handle, `PRAGMA database_list` /
     `table_info` / `integrity_check`, `VACUUM INTO` backup/restore snapshot
     model, `AUTOINCREMENT`, partial indexes, upsert/`INSERT OR` forms,
     placeholders (`?`), boolean-as-INTEGER and time-as-Unix-seconds
     conventions, error-code mapping in `database.IsBusy`;
   - porting checklist for another SQL engine (e.g. PostgreSQL): replace the
     driver and DSN, map `?` placeholders to `$n`, rewrite `PRAGMA` helpers
     and `VACUUM INTO`/backup strategy, migrate `AUTOINCREMENT`, partial-index
     and upsert syntax, adapt migrations and test fixtures that assume
     `:memory:` or one connection, move connection-pool tuning, add a
     server-engine configuration/install story; and state what does NOT
     need to change (the query wrapper layer, transaction call sites, most
     handler code).
   Keep commands as copy-pasteable `sh` blocks without `$` prompts if any are
   included.

R2. Quarantine SQLite-specific mechanisms behind `internal/server/database`
   helpers without changing behavior:
   - Ensure the only go-sqlite3 imports are the driver registration in
     `internal/server/database/database.go`; remove the blank import in
     `legacy/import.go` if it is unnecessary because callers use
     `database.OpenSQL`/`InitDB` (verify; if the importer opens driver
     directly, route it through `database` instead).
   - Route both `VACUUM INTO` sites through one database helper (e.g.
     `Database.VacuumInto(ctx, dest)` or an unexported helper used by
     `Migrate` backup and `database/backup.go:19`) so backup strategy has one
     implementation to port.
   - Keep schema-introspection pragmas (`database_list`, `table_info`,
     `integrity_check`) inside named helpers in `database`, not inline in
     handlers; consolidate any duplicate path discovery added in M18-01 so
     there is one `databasePath` helper.
   - Leave query SQL in `queries_*.go` (moving every query behind an abstract
     dialect interface is out of scope; the doc inventories it instead).

R3. Add a static gate test in `internal/server/database` (e.g.
   `dialect_gate_test.go`, an ordinary host test run by `go test
   ./internal/server/database/...`):
   - walk the repo's non-test `.go` files (respecting `.gitignore`, skipping
     `vendor`/generated dirs); fail if any file outside
     `internal/server/database` imports `github.com/mattn/go-sqlite3`;
   - fail if any non-test `.go` file outside `internal/server/database`
     contains SQLite-specific SQL tokens in string literals relevant to the
     dialect inventory (`PRAGMA `, `VACUUM INTO`, `AUTOINCREMENT`, `INSERT OR
     `, `_journal_mode`, `_txlock`, `_busy_timeout`, `sqlite_master`), with
     an explicit, commented allowlist in the test for legitimate non-SQL
     matches (e.g. filename `"sandstorm.sqlite3"` in CLI/backup paths,
     comments/doc references). Keep the allowlist minimal and explain each
     entry.
   - test itself against a small synthetic list/helper function so the
     matcher is unit-tested (matching and non-matching samples), and RED by
     adding a temporary sqlite3 import to a package outside database.

R4. Update `internal/server/database` package doc comment to point at
   `doc/develop/database.md` and state the transaction/dialect rules; update
   `doc/develop/testing.md` or other develop docs only where they describe
   test DB setup and need a pointer. Run `./scripts/doc-check.sh` (it
   validates links/commands on operator docs; ensure new doc does not
   advertise nonexistent commands or settings).

R5. No schema change, no query result change, and no dependency change (no
   new packages, no engine swap). This step makes the current engine's
   assumptions explicit and gated, not replaceable by itself.

## Design

The gate is a source-text test rather than a build-tag or linter because the
repo has no custom linter and `go test` runs on the host: a `filepath.WalkDir`
over the repo from the package's working directory (resolve repo root by
walking up to `go.mod`) collecting `.go` files, skipping `*_test.go`,
`_build/`, `.git/`, generated capnp dirs if needed. Token matching should be
whole-string checks against source content (including comments would flag
explanatory references; restrict to Go string literal contents or allowlist
comment lines). Prefer parsing each file with `go/parser` and inspecting
`*ast.BasicLit` string literals for the SQLite token list — that avoids
comments and doc prose and makes the allowlist explicit for the handful of
filename literals. Import check can use `go/parser` import specs.

This step depends on M18-01 (IsBusy/DSN/txlock helpers and removal of the
servermain driver import) and M18-05 (which added `database/dbstats.go` and
reuses the `PRAGMA database_list` path discovery for the per-DB WAL path), so
the gate does not fight in-flight code from those steps and should allowlist
the new `dbstats.go` (no SQLite tokens beyond `os.Stat` on `-wal`).

## Steps

1. Write `doc/develop/database.md` and add it to `mkdocs.yml`.
2. Remove the unnecessary driver import in `legacy/import.go`; consolidate
   path discovery and `VACUUM INTO` into database helpers; verify no
   behavior change.
3. Add `dialect_gate_test.go` with `go/parser`-based literal/import scan,
   allowlist with comments, and matcher unit tests; prove RED by temporarily
   importing go-sqlite3 in a non-database package, then restore.
4. Update package doc comments and cross-links; run doc-check and the test
   suites.

## Tests

- `TestSQLiteDriverImportedOnlyByDatabasePackage`: scans repo `.go` files
  and fails on any go-sqlite3 import outside `internal/server/database`
  (the test file itself and test files excluded).
- `TestSQLiteOnlyTokensStayInsideDatabasePackage`: scans string literals of
  non-test `.go` files and fails on the dialect token list outside the
  database package, except the documented allowlist.
- `TestDialectTokenMatcherUsesAllowlist`: unit-tests the matcher against
  synthetic positive/negative samples.
- Existing database, backup, migration and import tests stay green
  (`VACUUM INTO` and `PRAGMA` behavior unchanged).

## Legacy import parity

No database schema change; no import mapping. The legacy importer keeps its
transaction and mapping behavior; only its driver import and begin helper are
cleaned up. `doc/migrate-from-sandstorm.md` is unchanged.

## Definition of done

```
go test ./internal/server/database/... -count=1
go test ./internal/server/backup/... -count=1
make build
./scripts/run-tests.sh
./scripts/doc-check.sh
```

- `doc/develop/database.md` exists, is linked from `mkdocs.yml`, and the
  inventory/porting checklist covers R1.
- Gate tests pass and were shown RED by a temporary out-of-package sqlite3
  import (restored before commit).
- No behavior, schema, or dependency change.

## Pitfalls

- Do not move query construction into an abstraction layer in this step;
  that is a large refactor with no behavior payoff now. The deliverable is
  the documented inventory, a few shared helpers, and the gate.
- The gate must not flag filename strings such as `"sandstorm.sqlite3"` or
  descriptive comments; parse string literals via `go/parser` and allowlist
  the filenames explicitly, with a comment explaining why each is not SQL.
- Do not let the gate scan `doc/` or markdown as Go source; restrict to
  `.go` files and skip `_build`, `.git`, and generated `*.capnp.go`
  directories as appropriate.
- `VACUUM INTO` cannot run inside a transaction; when consolidating the two
  call sites keep the existing guarantee that the destination is a consistent
  snapshot of a live database and that no transaction is open.
- `legacy/import.go` opens its own `*sql.DB` for dry-run `:memory:` and the
  target path; removing its blank driver import is only safe if every path
  still goes through `database.OpenSQL` (which imports the driver). Check
  imports and run the legacy import tests.
- If the repo root is not the current working directory under some test
  runner, the gate test must locate `go.mod` by walking up from the package
  directory; do not hard-code an absolute path.
- Adding `doc/develop/database.md` requires a `mkdocs.yml` nav entry and a
  passing `./scripts/doc-check.sh`; check doc-check's page list rules before
  finalizing.

## Implementation notes

- `doc/develop/database.md` documents the architecture, transaction rules
  (`BeginTx` reads, `BeginWriteTx` writes, `RetryWrite`, no settings/second
  connection inside a transaction, batched maintenance vs atomic mutations),
  the SQLite dialect inventory with file/helper references, the testing
  guidance for `:memory:` vs file-backed databases, and the porting checklist.
  It is linked from `mkdocs.yml` under `Developer guide` and from
  `doc/develop/testing.md`. The `database` package doc comment in
  `internal/server/database/database.go` now states the transaction rules and
  points at the doc and the gate.
- Helper consolidation (R2): the legacy importer already had no blank
  `go-sqlite3` import (M18-01 removed it) and opens its databases through
  `database.OpenSQL`/`InitDB`, so it needed no change. Both `VACUUM INTO`
  sites now go through `database.VacuumInto`: `backupBeforeMigration`
  (`migrations.go`) calls the helper instead of an inline `Exec`. Path
  discovery already has the single `databaseFilePath` helper (`PRAGMA
  database_list`, used by `migrations.go` and `schema.go`), and the
  introspection pragmas stay inside their named helpers (`databaseFilePath`,
  `addColumnIfMissing`, `IntegrityCheck`). Behavior is unchanged: the
  destination naming, error wrapping and no-open-transaction guarantee are
  identical.
- Gate (R3): `internal/server/database/dialect_gate_test.go` parses non-test
  `.go` files with `go/parser` (imports and unquoted string literals only),
  walking up to `go.mod` and skipping `.git`, `_build`, `vendor`,
  `node_modules`, `testdata` and `*.capnp.go`. It enforces the three named
  tests: `TestSQLiteDriverImportedOnlyByDatabasePackage`,
  `TestSQLiteOnlyTokensStayInsideDatabasePackage` (case-insensitive token
  list) and `TestDialectTokenMatcherUsesAllowlist`. The only allowlist entry
  is `internal/make/make.go`'s generated C-header literal containing
  `#pragma once` (matched case-insensitively by `PRAGMA `; it is C, not SQL).
  Non-SQL filename literals such as `sandstorm.sqlite3` do not match any
  dialect token and need no entry. RED was proven by temporarily adding a
  `zz_red_gate.go` in `internal/server/main` with a `go-sqlite3` import and a
  `PRAGMA table_info(grains)` literal: both gate tests failed, and passed again
  after deleting the file.
- Verification: `go test ./internal/server/database/... -count=1` and
  `go test ./internal/server/backup/... -count=1` pass; `make build` passes;
  `./scripts/doc-check.sh` passes; `./scripts/run-tests.sh -count=1 -timeout
  30m` passes. No schema, query-result or dependency change; this was the last
  planned step in the plan.
