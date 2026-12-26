# M17-17 - Multi-view keyring model

Milestone: M17 - Sandstorm parity completion
Plan item: M17.17
Depends on: M4-02b, M1-02a
Blocks: M17-18
Size: 2-3 days
Status: planned

## Context

`keyringEntries` and `sturdyRefs` support non-root view entries created by
`SessionContext.openView` (`internal/server/main/viewregistry.go`,
`internal/server/database/queries_keyring.go`). The grain list/UI still treats
one grain as one root entry and joins counts by grain; Sandstorm exposes each
view as its own keyring row and supports multiple UiViews for a grain. The
schema has view ids/object ids but no full per-view title/owner semantics.
Line numbers are as of commit `9e1fb85`. `M17-16` shipped a capability
revocation registry in `internal/server/main/capregistry.go`; this step may
reuse it for the view ids it adds.

## Goal

The data model and server queries expose each saved view as a first-class
keyring entry with its own title, permissions, object id, and sharing target,
without breaking existing root-view grains and migration from older rows.

## Requirements

R1. Audit and extend `keyringEntries`: ensure each row has stable view id,
   grain id, account id, object id, title (fallback grain title), permissions,
   created/updated, and a root flag. Add columns/indexes only via migration;
   never reuse ordinals. Keep `UNIQUE(account, grain, objectId)` idempotence.
R2. Make grain listing queries return per-view rows where appropriate while
   preserving one root summary for the shell's grain list; add a SQL method to
   list views for a grain/account and to resolve a view's grain owner and
   permission set. Do not duplicate keyring SQL in handlers.
R3. Define ownership semantics: a view entry belongs to the account's keyring;
   root view is the grain's primary entry; opening a view attaches the caller's
   permissions at that moment; sharing a grain currently shares its root view
   (document until M17-18 adds per-view sharing). A grain delete/trash cascades
   all views; dropping one view does not delete the grain.
R4. Add migration/backfill for existing grains with no keyring row or root rows
   with missing fields; keep existing restored backups working. Add import
   mapping notes for Sandstorm keyring/view rows if present.
R5. Update database tests and existing shell queries to use the new methods;
   keep the old API as a wrapper where possible.

## Design

Keep `keyringEntries` as the join table and add a `viewTitle`/`isRoot` (or a
separate `grainViews` table if the existing table's semantics are too
constrained; choose one in Design and document). Prefer additive columns and
a query method `ViewsForAccount` returning a DTO that the shell already expects,
so M17-18 only changes presentation. Migrations use the existing sequential
version mechanism.

## Steps

1. Add columns/table migration and backfill.
2. Add database DTO/queries and update import.go with mappings/notes.
3. Update existing callers and tests; remove root-only assumptions where safe.
4. Add migration/backfill tests.

## Tests

- `TestViewKeyringRoundTripAndIdempotentAttach`.
- `TestGrainListPreservesRootAndShowsMultipleViews`.
- `TestDeleteGrainCascadesAllViewsButDropViewKeepsGrain`.
- `TestMigrationBackfillsRootViewsForExistingGrains`.
- `TestImportedKeyringRowsMapOrRecordNoMapping`.

## Legacy import parity

Explicitly map Sandstorm grain/view sharing rows into keyring entries where
available; if Sandstorm stores views only as opaque saved capabilities, document
“no view rows imported” and add a fixture proving imported grains still get a
root view. Update `M7-05a-import-fixtures-and-mappings.md`.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Migration runs on both fresh and existing test DBs.

## Pitfalls

- Do not change a grain id into a view id in URLs; views need their own
  addressing while existing grain URLs keep working.
- Backfilling must not grant a user access they did not already have.
- A view drop must not cascade to the grain row.
