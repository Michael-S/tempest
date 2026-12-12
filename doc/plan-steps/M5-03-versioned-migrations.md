# M5-03 - Versioned database migrations

Milestone: M5 - Deployment and operations
Plan item: M5.3
Depends on: M0-04 (the ad-hoc helper), M1-06, M1-02a, M2-04, M3-01, M3-02, M3-07a
Blocks: M5-04, M7-05a
Size: 4-5 days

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
