# M18-03 - Missing indexes and query-plan gate

Milestone: M18 - Database concurrency and observability
Plan item: M18.3
Depends on: M18-01
Blocks: nothing
Size: 1-2 days
Status: implemented

## Context

The schema (`internal/server/database/migrations.go`, initial v1 DDL around
`migrations.go:773-1118` plus migrations 1-26) indexes most lookup paths, but
several maintenance and admin queries scan whole tables:

- `grains.ownerId` has no index, yet queries filter on it:
  `SELECT id FROM grains WHERE ownerId = ? ORDER BY id` (`admin.go:241`),
  `UPDATE grains SET ownerId = ? WHERE ownerId = ?` (`admin.go:262`,
  `convert.go:307`), and `SELECT COUNT(*) FROM grains WHERE ownerId = ?`
  (`admin.go:319`). `ListGrainsWithLimits` (`queries_grains.go:456-489`)
  also scans all grains and sorts by title for admin pages.
- Trash purge scans `SELECT id FROM grains WHERE deletedAt IS NOT NULL AND
  deletedAt < ?` (`queries_grains.go:367`); `grains.deletedAt` is unindexed.
- Grain deletion filters `activity` and `scheduledJobs` by `grainId`
  (`DELETE FROM activity WHERE grainId = ?`, `queries_grains.go:305`;
  `DELETE FROM scheduledJobs WHERE grainId = ?`, `queries_grains.go:321`).
  `activity` has indexes on `(accountId, id)` and `createdAt`, not `grainId`;
  `scheduledJobs` only has an index on `nextRunNs`.
- `sturdyRefs.grainId` is only covered by the partial unique index
  `sturdyrefs_grain_object` (`owner, grainId, objectId` WHERE `ownerType =
  'grain' AND objectId IS NOT NULL`), so deletes and joins that filter
  `grainId` without the partial predicate cannot use it
  (`queries_grains.go:296`).

The latest migration is version 26 (`migrations.go:64`); the next free
version is **27**. Migrations are append-only and `initialSchemaStatements`
is frozen (`migrations.go:770-775`), so indexes must be added by a new
migration.

Line numbers are as of commit `09a73b8`.

## Goal

A migration 27 adds the missing indexes for the owner, trash-purge, grain
deletion and admin queries. An EXPLAIN QUERY PLAN test locks in that the
named statements use index SEARCH rather than full SCAN, and existing query
results and ordering are unchanged.

## Requirements

R1. Append migration 27 (`Description` naming the new indexes) to
   `migrations` in `internal/server/database/migrations.go`, with an `Up`
   that creates the indexes idempotently (`CREATE INDEX IF NOT EXISTS`):
   - `grains_owner` on `grains(ownerId, id)` (covers owner filter and
     `ORDER BY id`; the count query uses the same prefix);
   - `grains_deletedAt` on `grains(deletedAt) WHERE deletedAt IS NOT NULL`
     (partial index for the trash-purge scan);
   - `activity_grain` on `activity(grainId)`;
   - `scheduledJobs_grain` on `scheduledJobs(grainId)`;
   - `sturdyRefs_grain` on `sturdyRefs(grainId)`.
   Do not edit the v1 DDL or earlier migrations; fresh databases get the
   indexes through the migration runner, upgraded databases get them when
   `Migrate` applies version 27.

R2. Verify the query plans with tests on a seeded database using
   `EXPLAIN QUERY PLAN`:
   - `SELECT id FROM grains WHERE ownerId = ? ORDER BY id` uses
     `grains_owner` (SEARCH, no temp B-tree for ordering);
   - `SELECT id FROM grains WHERE deletedAt IS NOT NULL AND deletedAt < ?`
     uses `grains_deletedAt`;
   - `DELETE`/`SELECT` on `activity` and `scheduledJobs` filtered by
     `grainId` use the new indexes;
   - `SELECT ... FROM sturdyRefs WHERE grainId = ?` uses `sturdyRefs_grain`
     (or, if the planner keeps the partial index for the grain-delete
     statement, record the observed plan and adjust the predicate wording in
     the assertion to match the real statement).
   The test should assert plan rows contain the index name and not a
   full-table `SCAN <table>` for the filtered table. Do not assert brittle
   multi-line plan text beyond the index/scan facts.

R3. Add a test that upgrading an existing v26 database applies migration 27
   exactly once and is idempotent on repeated `Migrate` calls, and that
   opening a fresh database yields a schema version of 27 with all five
   indexes present in `sqlite_master`.

R4. Update the schema comments for the new query patterns (why the indexes
   exist) and update the plan index/Implementation notes to state that after
   this step the next free migration version is **28**. Do not change any
   query results, sort order, or error text.

## Design

The owner index is `(ownerId, id)` rather than `ownerId` alone because all
three admin queries either select by owner ordered by id or count by owner;
SQLite uses the leading column for equality and the second for ordered
retrieval.

The trash index is partial (`WHERE deletedAt IS NOT NULL`) to keep live-grain
writes from maintaining a mostly-NULL index entry; the purge query includes
exactly that predicate so SQLite can use it.

Adding an index only changes query planning, not semantics. `CREATE INDEX`
on a populated table takes the write lock during migration; migrations
already run inside the single migration transaction at startup and the
tables on a self-hosted instance are small enough for this to be fast. No
data backfill is needed.

Line references for the existing queries live in Context; re-verify the line
numbers when implementing, as earlier M18 steps may shift lines in
`database.go` and `diskquota.go` but not in the query files.

## Steps

1. Add migration 27 and its `upgrade...` function in
   `internal/server/database/migrations.go`.
2. Add the plan tests in `internal/server/database/query_plan_test.go`
   (create the file if absent) using a seeded temp database and helper that
   collects `EXPLAIN QUERY PLAN` details.
3. Add the upgrade/fresh-schema tests in
   `internal/server/database/migrations_test.go`.
4. Update schema comments and Implementation notes (including the next free
   migration version).

## Tests

- `TestMigration27AddsIndexesOnFreshDatabase`.
- `TestMigration27UpgradesV26DatabaseAndIsIdempotent`.
- `TestQueryPlanUsesOwnerIndexForAdminGrainQueries`.
- `TestQueryPlanUsesDeletedAtIndexForTrashPurge`.
- `TestQueryPlanUsesGrainIndexesForGrainDeletion` (activity, scheduledJobs,
  sturdyRefs).
- Existing admin/convert/grain-delete tests remain green with unchanged
  results.

## Legacy import parity

The step adds indexes only: no imported column or table changes, so no
mapping is needed in `doc/migrate-from-sandstorm.md` or
`M7-05a-import-fixtures-and-mappings.md`. Imported databases opened after
upgrade receive migration 27 through the normal `Migrate` path; the existing
import parity fixtures are unaffected.

## Definition of done

```
go test ./internal/server/database/... -count=1
go test ./internal/server/main -run 'TestAdmin|TestConvert|TestGrain' -count=1
make build
./scripts/run-tests.sh
./scripts/doc-check.sh
```

- Migration 27 is the newest migration; schema version on fresh and upgraded
  databases is 27.
- Every R2 query plan assertion names an index rather than a full table
  scan.
- 00-index notes record next free migration version 28.

## Implementation notes

- Implemented as specified. Migration 27 (`migrations.go:65`,
  `upgradeQueryIndexes` at `migrations.go:67-102`) creates `grains_owner`,
  `grains_deletedAt`, `activity_grain`, `scheduledJobs_grain` and
  `sturdyRefs_grain` with `CREATE INDEX IF NOT EXISTS`. The v1 DDL and earlier
  migrations are untouched. Fresh databases reach version 27; a v26 database
  is upgraded once and repeated `Migrate` calls (and a direct rerun of
  `upgradeQueryIndexes`) are no-ops. Next free migration version is **28**.
- The schema comment for the new query patterns is the doc comment on
  `upgradeQueryIndexes` (`migrations.go:67-85`), which explains each index's
  owner query, partial predicate and why the partial `sturdyrefs_grain_object`
  index cannot serve the grain-deletion statements.
- Tests: `TestMigration27AddsIndexesOnFreshDatabase` and
  `TestMigration27UpgradesV26DatabaseAndIsIdempotent` in
  `migrations_test.go`; `TestQueryPlanUsesOwnerIndexForAdminGrainQueries`,
  `TestQueryPlanUsesDeletedAtIndexForTrashPurge` and
  `TestQueryPlanUsesGrainIndexesForGrainDeletion` in `query_plan_test.go`.
  The plan test seeds 600 rows per table, runs `ANALYZE` on the temp database
  only, and asserts the plan detail contains the index name and not a
  `SCAN <table>` or `TEMP B-TREE` for the filtered table. RED was proven for
  all five index DDL statements: removing each `CREATE INDEX` line in turn
  fails the migration tests and the matching plan test.
- Deviation 1 (sturdyRefs delete plan): the real grain-deletion statement
  `DELETE FROM sturdyRefs WHERE grainId = ? OR (ownerType = 'grain' AND
  owner = ?)` (`queries_grains.go:296`) still plans as `SCAN sturdyRefs`:
  SQLite cannot combine an indexed `grainId` branch with the unindexable
  `ownerType`/`owner` branch under one OR, and the partial
  `sturdyrefs_grain_object` index cannot serve the second branch because its
  `WHERE` clause requires `objectId IS NOT NULL`. Per R4 the query is left
  unchanged, and the R2 assertion uses the index-using sturdyRefs forms
  instead (`SELECT sha256 FROM sturdyRefs WHERE grainId = ?` and the keyring
  lookup `WHERE grainId = ? AND objectId = ?`), both of which plan with
  `SEARCH sturdyRefs USING INDEX sturdyRefs_grain`. The test subcase names
  reflect this (`sturdyRefs lookup by grain`, `keyring sturdyRefs lookup`).

## Pitfalls

- SQLite's planner may choose a full scan for a tiny table or when statistics
  are missing; seed enough rows (or run `ANALYZE` in the test database after
  seeding) so the optimizer has a reason to use the index, but do not
  hard-code `ANALYZE` behavior into production code.
- `CREATE INDEX IF NOT EXISTS` inside a migration must not use `CONCURRENTLY`
  (not supported by SQLite) and must stay inside the migration transaction.
- Existing databases that predate versioning are adopted as v1 and run
  migrations 2..N; the migration must be safe on a database where some
  `grains` columns (`deletedAt`) were added by earlier guarded migrations.
- Do not edit `initialSchemaStatements`; it is frozen and tests compare its
  table set.
- The `sturdyRefs` partial unique index cannot serve queries lacking its
  `WHERE` predicate; keep the new plain `sturdyRefs(grainId)` index and
  verify the actual statement plan.
- Re-check the index name spelling in both migration DDL and plan tests;
  SQLite silently plans a scan when an index name in a test lookup is typo'd
  only if the lookup uses names, so assert against actual `sqlite_master`
  presence and the plan output.
