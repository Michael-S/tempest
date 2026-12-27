# M17-17 - Multi-view keyring model

Milestone: M17 - Sandstorm parity completion
Plan item: M17.17
Depends on: M4-02b, M1-02a
Blocks: M17-18
Size: 2-3 days
Status: implemented (2026-12-26); see Implementation notes.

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
   permissions at that moment; sharing a grain shares its root view, and M17-18
   keeps sharing grain-level (labeled in the shell, documented as a
   limitation). A grain delete/trash cascades all views; dropping one view does
   not delete the grain.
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

## Implementation notes

- **Design choice: additive columns on `keyringEntries`.** Migration 25
  (`upgradeKeyringViews`, `internal/server/database/migrations.go`) adds
  `grainId`, `objectId`, `viewTitle`, `isRoot`, `createdAt` and `updatedAt` to
  the existing join table rather than creating a separate `grainViews` table.
  `sturdyRefs` remains the authority for `grainId`, `objectId` and the root
  marker (a NULL `objectId` is the grain's root UiView); queries use
  `COALESCE(keyringEntries.grainId, sturdyRefs.grainId)` so rows written before
  the migration (or directly by tests) stay readable. `viewTitle` falls back to
  `grains.title` in SQL. A partial unique index
  `keyringentries_account_grain_object` on `(accountId, grainId, objectId)`
  where `objectId IS NOT NULL` enforces the per-view idempotence alongside the
  existing derived `(account, grain, object)` keyring id; root rows have NULL
  object ids and keep their `UNIQUE(id, accountId)` guarantee (deviation from
  R1's wording only in that root rows are outside the partial index).
- **Backfill and migration 25.** The migration fills the new columns from each
  entry's sturdyRef (timestamp falls back to the sturdyRef's `createdAt` or the
  migration time), creates one fresh `userkeyring` sturdyRef plus root
  keyring row for any grain whose **owner** has no root row (never for another
  account), and is safe to rerun (column guards, `COALESCE`, missing-only
  insert). Existing restored backups run the same pending migration through
  `Migrate`. Next free migration version is **26**.
- **Queries and DTOs (`internal/server/database/queries_keyring.go`).**
  `KeyringView` gained `AccountID`, `GrainOwner`, `Title`, `IsRoot`,
  `CreatedAt` and `UpdatedAt`; one shared `listViews` query backs:
  `ViewsForAccount()` (root + non-root rows for live grains, ordered per grain
  with the root row first), `ViewsForGrain(grainID)`, `View(id)` (resolves one
  view's grain owner and permission set for the account; false for unknown,
  foreign or trashed), and `RenameView(id, title)` (non-root only:
  `ErrCannotRenameRootView`/`ErrNoSuchView`). `Views()` keeps returning only
  non-root views; `AllUiViews`/`AllTrashedViews` are wrappers over the same
  query filtered to root rows, then merged with named grants exactly as before,
  so the shell's one-row-per-grain summary is unchanged. No handler contains
  keyring SQL; `shell_bridge_grains.go` still consumes `AllUiViews` for its
  `grains` array; `M17-18` keeps that array and adds a `views` array built
  from `ViewsForAccount` (plus synthetic roots for grant-only grains).
- **Ownership semantics (R3).** `AttachGrain` writes the root row (`isRoot=1`,
  NULL `objectId`), `AddView` writes a non-root saved view (`isRoot=0`) with
  its own `viewTitle` (empty until renamed, so the grain title is the
  fallback), and opening/re-opening a view unions the caller's live permission
  set at that moment. Dropping a saved view deletes only its keyring row and
  sturdyRef; `PermanentlyDeleteGrain` still removes every account's views and
  refs, and trashing hides all views from `ViewsForAccount` while the trash
  summary lists the grain's root row. Sharing remains grain/root-level;
  `M17-18` keeps sharing grain-level and labels that scope in the shell share
  dialog, as documented in `doc/sharing.md`.
- **Legacy import parity.** Sandstorm has no per-view keyring rows to import
  (shares map to grants, saved capabilities are opaque). `import.go` documents
  that `AddGrain` creates only the owner's root row, and the new
  `M7-05a-import-fixtures-and-mappings.md` row + `doc/migrate-from-sandstorm.md`
  row say no view rows are imported. `TestImportedKeyringRowsMapOrRecordNoMapping`
  proves an imported grain has its owner root view with the new columns and no
  non-root views.
- **Tests and RED proof.** `internal/server/database/view_test.go`:
  `TestViewKeyringRoundTripAndIdempotentAttach` (columns, fallback title,
  idempotent attach without a second sturdyRef, resolution by id for own vs
  other account, rename errors), `TestGrainListPreservesRootAndShowsMultipleViews`
  (root summary unchanged while per-view listing shows all views, per-grain
  scoping, trash visibility), and `TestDeleteGrainCascadesAllViewsButDropViewKeepsGrain`.
  `migrations_test.go` adds `TestMigrationBackfillsRootViewsForExistingGrains`
  (old-shape root/non-root rows, missing owner root entry, no non-owner grant,
  index, rerun idempotence). RED proven by four compiling mutations: disabling
  the missing-root insert, altering the backfilled timestamp, writing
  `isRoot=1` for non-root entries at both insert/upsert sites, and making
  `AllUiViews` include non-root rows; each failed its named test and the tree
  was restored. `TestImportedKeyringRowsMapOrRecordNoMapping` covers the import
  mapping. `make build`, `./scripts/run-tests.sh` and `./scripts/doc-check.sh`
  pass; the manual browser DoD was not run (covered by the database tests and
  `M17-18`'s shell work).
