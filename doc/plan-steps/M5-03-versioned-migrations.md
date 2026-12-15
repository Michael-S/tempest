# M5-03 - Versioned database migrations

Milestone: M5 - Deployment and operations
Plan item: M5.3
Depends on: M0-04 (the ad-hoc helper), M1-06, M1-02a, M2-04, M3-01, M3-02, M3-07a
Blocks: M5-04, M7-05a
Size: 4-5 days
Status: implemented (2026-12-14)

## Context

`database.InitDB` (`schema.go:40-242` after `M1-06`) only runs `CREATE TABLE IF NOT EXISTS`.
Steps through M3 add columns and tables via the ad-hoc `addColumnIfMissing`
helper (`schema.go:245`), introduced by `M0-04` for `sturdyRefs.createdAt`; and
`M1-06` adds nullable columns that should eventually be `NOT NULL`.

There is no schema version, no ordered migration, no backup before change, and
no way to know whether a given database matches the binary.

## Goal

The database carries a schema version. Startup applies pending migrations in
order, each in a transaction, after taking a backup. A `tempest migrate` command
does the same explicitly and reports what it would do with `--dry-run`.

## Requirements

R1. Table `schemaVersion(version INTEGER PRIMARY KEY, appliedAt INTEGER NOT NULL,
   description TEXT NOT NULL)`.
R2. `internal/server/database/migrations.go`:

```go
type Migration struct {
    Version     int
    Description string
    Up          func(*sql.Tx) error
}
var migrations = []Migration{ ... }   // ordered, append-only
func Migrate(sqlDB *sql.DB, log *slog.Logger) error
```

   `Migrate`:
   - reads `MAX(version)` (0 if absent)
   - if `MAX(version) > latestKnown`, refuse to start: "database is newer than
     this binary"
   - for each pending migration: `BEGIN`, run `Up`, insert the version row,
     `COMMIT`; on error, roll back and stop with the version and description
R3. Convert the existing implicit schema into migration 1: the current
   `CREATE TABLE IF NOT EXISTS` statements become `Migration{1, "initial schema"}`
   verbatim (so existing databases are adopted: if all tables exist and
   `schemaVersion` is empty, record version 1 without running it - detect by
   checking for `packages`).
R4. Fold `M0-04`'s `addColumnIfMissing` and every later column addition into
   numbered migrations. Each migration must be idempotent-safe on a database
   that already has the column (because adopted databases may be ahead of the
   recorded version): use `PRAGMA table_info` guards as the existing helper
   does, or accept a one-time manual fix documented in the release notes.
   Prefer guards.
R5. `InitDB` becomes: open, `Migrate`, then return. `legacy.Import` calls
   `InitDB` then `Migrate` (it already calls `InitDB`).
R6. Backup before migrating: `Migrate` takes a path and, when there are pending
   migrations, copies the DB via `VACUUM INTO '<path>.pre-v<N>.bak'` before
   starting. If the copy fails, abort.
R7. CLI: `tempest migrate [--dry-run] [--db path]`; `--dry-run` prints pending
   versions and descriptions and exits non-zero if any are pending (useful in
   CI/deploy scripts).
R8. `PRAGMA foreign_keys=ON` must be set on every connection (see `M1-02`
   Pitfalls). Put it in the DSN (`database.Open`) or a `ConnectHook`, and add a
   test that proves cascades work.

## Design

```go
func Migrate(sqlDB *sql.DB, log *slog.Logger) error {
    cur, err := currentVersion(sqlDB)
    ...
    for _, m := range migrations {
        if m.Version <= cur { continue }
        tx, err := sqlDB.Begin()
        if err := m.Up(tx); err != nil { tx.Rollback(); return fmt.Errorf("migration %d (%s): %w", m.Version, m.Description, err) }
        if _, err := tx.Exec(`INSERT INTO schemaVersion(version, appliedAt, description) VALUES (?,?,?)`, m.Version, time.Now().Unix(), m.Description); err != nil { ... }
        tx.Commit()
    }
}
```

## Steps

1. `migrations.go`: framework + migration 1 (current schema) + migrations for
   every column/table added in M0-M3.
2. `schema.go`: `InitDB` calls `Migrate`; delete the ad-hoc helper.
3. `database.Open`: DSN with `_foreign_keys=on&_busy_timeout=5000`.
4. `cmd/tempest`: `migrate` subcommand.
5. `make build`.

## Tests

- `TestFreshDatabaseMigratesToLatest`.
- `TestExistingDatabaseAdoptedAsV1`: create the old schema by hand (or from a
  golden SQL file), run `Migrate`, assert version 1 recorded and no errors.
- `TestPendingMigrationAppliedInOrder`.
- `TestFailingMigrationRollsBack`: a migration that errors leaves the version
  unchanged and the schema untouched.
- `TestNewerDatabaseRefused`.
- `TestBackupCreatedBeforeMigration`.
- `TestForeignKeysEnforced`: insert a grain with a missing package -> error.
- `TestMigrateDryRunExitCode`.

## Legacy import parity

**Critical.** `legacy.Import` must run migrations before importing, so an
imported database has the same shape as a migrated one. Add an import test that
runs `Import` against a fresh SQLite file and asserts `MAX(version) == latest`.
Also: the importer must not rely on column order or `SELECT *`; it already uses
explicit column lists - keep it that way.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: take a DB created before this change, start the server, it migrates
  and records version N; `tempest migrate --dry-run` on the migrated DB exits 0.

## Pitfalls

- SQLite cannot drop or alter columns before 3.35 (`DROP COLUMN` is 3.35+;
  `ALTER COLUMN` still does not exist). To tighten `M1-06`'s nullable columns,
  create a new table, copy, drop, rename - and that must be a migration, not a
  startup hack.
- A migration running inside `BEGIN` cannot run `VACUUM`; do the backup before
  opening the transaction.
- `CREATE INDEX` inside a transaction is fine; `PRAGMA journal_mode=WAL` is not
  (it is a no-op inside a transaction). Set journal mode at open time.
- Do not renumber migrations after release. Append only; the version is
  persisted in user databases.
- The `schemaVersion` table itself must be created before reading the version,
  outside the migration loop.

## Implementation notes

Status: implemented on 2026-12-14 on `main` (commit `aef84c1`).

What exists now:

- `internal/server/database/migrations.go` holds the whole schema history.
  `Migration` is at :22, `migrations` (the ordered, append-only list) at :28,
  `LatestVersion` :52, `Migrate` :69, `PendingMigrations` :78,
  `ErrDatabaseNewer` :99, the loop `migrateList` :106, `applyMigration` :174,
  `ensureSchemaVersionTable` :199, `currentVersion` :211, `canAdoptAsV1` :240,
  `backupBeforeMigration` :259, `databaseFilePath` :281, the column-migration
  guard `addColumn` :307, `upgradeInitialSchema` :317, `initialSchemaTables`
  :330, `initialSchemaStatements` (the v1 DDL, verbatim from the old
  `InitDB`) :347, and `addColumnIfMissing` :698.
- Version numbering: **1 = the pre-M5-03 schema verbatim**; 2-15 are the
  column additions the old helper performed (`packages.appId`,
  `appVersion`, `minUpgradableAppVersion`, `ownerAccountId`, `installTime`;
  `accounts.disabledAt`, `emailNotifications`; `grains.deletedAt`;
  `sturdyRefs.createdAt`, `label`, `token`; `sessions.csrfToken`;
  `activity.actorId`, `mentioned`). A fresh database runs 1 then no-ops
  2-15 through the PRAGMA guards; an existing one is adopted (see below).
- `schema.go` is now just the `Package` type and `InitDB` (:45), which calls
  `Migrate` with `slog.Default()`. `database.go`: `sqliteDSN` :33,
  `OpenSQL` :44, `OpenPath` :50; `Open` uses `OpenPath(DBPath)`.
- DSN: `_foreign_keys=on&_busy_timeout=5000`, applied per connection.
  `legacy.Import` opens with `database.OpenSQL`, so imported databases get
  the same enforcement.
- CLI: `cmd/tempest/migrate.go` (`migrateCommand`), wired in `runCLI` and
  listed in the usage text. `tempest migrate [--dry-run] [--db PATH]`;
  `--dry-run` lists pending versions and exits 1 while any are pending, 0
  when current. `cliDeps` gained a `migrate` field for dispatch tests.

Deviations (numbered for the next session):

1. **`Migrate` keeps R2's `(sqlDB, log)` signature; R6's "takes a path" is
   satisfied by reading it from `PRAGMA database_list`.** The backup is
   `"<db path>.pre-v<N>.bak"` where N is the version being migrated *to*
   (the highest pending one). A stale file for the same target is removed
   first (a previous aborted attempt); a failure to copy aborts. In-memory
   databases log at debug and skip the backup. This keeps every caller
   (`InitDB`, the CLI) from threading a path through, and `--db` still puts
   the backup next to the chosen file.
2. **Adoption checks more than `packages`.** R3 says "detect by checking for
   `packages`"; a database from an older release may have `packages` but lack
   tables that migration 1 creates (`orgs`, `auditLog`, `settings`,
   `scheduledJobs`, ...). `canAdoptAsV1` therefore requires **all 16 v1
   tables**; if any is missing, migration 1 runs (its `CREATE ... IF NOT
   EXISTS` statements are safe on the tables that exist) and the version row
   is recorded. Adoption records version 1 *without replaying the DDL* and
   then runs 2-15, whose guards make them no-ops on a database that already
   has the columns.
3. **`addColumnIfMissing` survives.** Step 2 says to delete the ad-hoc
   helper, but R4 says the column migrations must use exactly its
   `PRAGMA table_info` guard. It is kept as the guard `addColumn` wraps
   (:698); it is no longer a migration mechanism on its own.
4. **The M1-06 nullable package columns are not tightened to `NOT NULL`.**
   `packages.appId` has no truthful value for rows installed before M1-06
   (empty means "unknown app", and `M1-06`'s own note says so), and tightening
   would need a table rebuild. Asked the user; the answer timed out, so the
   recommended option was taken: leave them nullable and record the
   follow-up here. A later step that backfills the version columns from
   manifests could rebuild the table with `appVersion`/`minUpgradable...`/
   `installTime` NOT NULL and keep `appId`/`ownerAccountId` nullable, as a new
   migration appended after 15. **Do not edit migration 1 to do it.**
5. **Foreign-key enforcement exposed invalid legacy-import test fixtures,
   not an importer bug.** Several fixtures imported grains whose `packageId`
   or `userId` had no row; with enforcement on, the import failed. They now
   seed the package (with a real manifest on disk, via `importTestPackage`) and
   the owner account, which is what a real export carries. A real export that
   names a missing owner or package still fails loudly - the importer does not
   drop rows silently.
6. **Most of the test suite still does not exercise FK enforcement.** The
   shared helpers (`openTestDB` in `internal/server/database` and
   `internal/server/main`, `openTestDBFile`) open plain `sqlite3` DSNs, so the
   foreign keys stay off there. Switching them over required seeding parent
   `accounts`/`packages` rows in dozens of fixtures that deliberately seed
   orphans; that is a separate cleanup. `TestForeignKeysEnforced` covers the
   production DSN, the refusal and the cascade; the legacy importer tests run
   with enforcement on because `Import` uses `OpenSQL`.
7. `TestBackupCreatedBeforeMigration` asserts the backup was taken *before*
   the pending migrations (it has no `packages` table and no version rows).
   The `schemaVersion` table itself is created before the backup, so the
   backup is a complete SQLite file.

Tests: `TestFreshDatabaseMigratesToLatest`,
`TestExistingDatabaseAdoptedAsV1`, `TestPendingMigrationAppliedInOrder`,
`TestFailingMigrationRollsBack`, `TestNewerDatabaseRefused`,
`TestBackupCreatedBeforeMigration`, `TestForeignKeysEnforced`
(`internal/server/database/migrations_test.go`); `TestImportMigratesToLatest`
(`internal/server/database/legacy/import_test.go`);
`TestMigrateDryRunExitCode`, `TestMigrateRejectsArguments`
(`cmd/tempest/migrate_test.go`). `TestCLIReservedSubcommandsReportNotImplemented`
no longer lists `migrate`. RED was proven by four mutations: dropping
`_foreign_keys=on` from the DSN, making the pre-migration backup a no-op, a
no-op "newer than binary" check (in `migrateList`), and swallowing `Up`'s
error in `applyMigration`; each made its named test fail, and every file was
restored byte-for-byte.

DoD: `./scripts/run-tests.sh` and `make build` pass. The CLI was run against a
fresh temp database: `--dry-run` listed 0 -> 15 and exited 1, `migrate` applied
all 15 and created `x.sqlite3.pre-v15.bak`, a second `--dry-run` printed
"up to date (version 15)" and exited 0. The "start the server against a
pre-M5-03 database" half was **not** run (it needs an installed tree/config);
the adoption path it exercises is covered by `TestExistingDatabaseAdoptedAsV1`,
which builds a full v1 database with data, deletes the version rows and
re-migrates.

`M5-04` implemented; next in plan order was **`M5-05a`** (release manifest and
`check-update`), whose `M5-02`/`M5-03` dependencies were merged — `M5-05a` has
since been implemented. R6 ("restore
must run migrations on the restored DB") is satisfied inside
`backup.Restore`, which opens the restored file through `database.OpenSQL` and
calls `database.Migrate`; `RestoreSummary.Migrated` reports whether the version
actually changed.
