# M8-01 - App ID replacements for app updates

Milestone: M8 - Post-baseline parity follow-ups
Plan item: M8.1 (added 2026-12-16 from the Sandstorm `dev` baseline review)
Depends on: M1-06, M1-08, M1-10
Blocks: nothing
Size: 1-2 days
Status: implemented (2026-12-16); see Implementation notes.

## Context

`M1-08` updates a grain to the newest installed package whose `appId` is
**exactly** the grain's package `appId` (`newestVisiblePackage` in
`internal/server/main/viewcontroller.go:488-517`, `PackagesByAppId` in
`internal/server/database/queries.go:176-200`, and `UpdatableGrains` in
`queries.go:407-506`). Sandstorm ships an app-ID replacement table
(`src/sandstorm/appid-replacements.capnp` at Sandstorm `dev` HEAD
`9e77f23f9`) for apps whose signing key changed: the updated package has a new
`appId`, so an exact-match update can never find it. Sandstorm added
MediaWiki, Dillinger and MediaGoblin entries on `dev`; the table also contains
older replacements.

Tempest imports packages and grains with their historical `appId`s. Without
the same alias notion, a user who installs a repackaged app sees the old and
new packages as two unrelated apps, and grains of the old package never get
the update offered.

## Goal

Grains and packages whose app IDs have a known replacement are treated as the
same app for listing, update detection and update application, while stored
package/grain rows keep their historical IDs (no destructive rewrite).

## Requirements

R1. Create a host-buildable, unit-tested `internal/common/appids` package with:
   - the replacement list copied from Sandstorm's `appid-replacements.capnp`
     at `dev` HEAD (each pair `original -> replacement`; include the MediaWiki,
     Dillinger and MediaGoblin entries);
   - `Resolve(appID string) string`: follow replacements until a fixed point,
     with cycle detection (a cycle or repeated edge returns the original/input
     rather than looping); unknown IDs return themselves;
   - `Aliases(appID string) []string`: the input ID plus every ID that resolves
     to the same canonical ID (deduplicated, stable order). This is what update
     queries need, because an old package and a replacement package can both
     be installed.
   Keep the data in Go (no database migration). Document the provenance of the
   list in a comment and in `doc/develop/packaging.md`.

R2. Database/inspection APIs used by update detection must match aliases:
   - `PackagesByAppId` (or a new `PackagesByAppIDs(ids []string)`) must be able
     to return packages for every alias in `Aliases(appID)`, preserving the
     newest-first ordering. Do not interpolate IDs into SQL; use placeholders.
   - `UpdatableGrains` must key its `newestVisible` map by canonical ID (via
     `appids.Resolve`) so old and replacement packages compete by `appVersion`
     and the newest visible one wins. A grain whose package app ID is old finds
     a replacement package through the canonical key.
   - `newestVisiblePackage` must consider alias packages and still filter by
     `packageAccessibleTo` (M1-07), readiness, and `minUpgradableAppVersion`
     (M1-08). A package that is not ready never becomes the target.

R3. `UiView.Controller.updateApp @9` (M1-08) uses the alias-aware target
   selection. After a successful update, `grains.packageId` points at the
   replacement package; keep the grain's `var/` directory, stop/backup behavior
   and failure semantics of M1-08. The legacy/empty-`appId` refusal stays.

R4. Shell/package grouping (`internal/common/appinfo`, M1-10) groups packages
   whose app IDs are aliases under the canonical replacement ID so the app list
   shows one app with the newest package's metadata/icon. The package list
   still lets the user see/uninstall individual package versions; do not hide
   the old package from admin/uninstall surfaces.

R5. Uninstall (M1-09) and per-user ownership (M1-07) rules apply unchanged to
   the replacement package. Uninstalling the old package while a grain still
   references it must still be refused.

R6. Legacy import: do not rewrite imported `appId` values. Add a note/row to
   the `M7-05a` parity table explaining that Sandstorm app-ID replacement pairs
   are applied at read time, and add an import test proving an imported grain
   with an old app ID is offered an update once a replacement package is
   installed. No schema change, so `import.go` needs no mapping.

R7. Tests (table-driven where practical):
   - `TestResolveAppID`: direct replacement, chain, unknown, cycle;
   - `TestAliases`;
   - `TestUpdatableGrainsUsesAppIdReplacement` (old grain + replacement package);
   - `TestUpdateAppSwitchesToReplacementPackage` (integration-style, using the
     existing fake server pattern in `viewcontroller` tests);
   - `TestUpdateAppRespectsReplacementVisibility` (other user's private
     replacement package not offered; global/admin visible);
   - `TestAppInfoGroupsReplacementAppIds`.

R8. Docs: `doc/develop/packaging.md` explains app-ID replacement and how to add
   an entry (and that the table is a compatibility exception, not a general
   rename mechanism); `doc/migrate-from-sandstorm.md` mentions that imported
   grains of repackaged apps become updatable.

## Steps

1. Add `internal/common/appids` and tests.
2. Extend database queries/`UpdatableGrains` for aliases; keep existing exact
   behavior for IDs with no alias.
3. Wire `newestVisiblePackage`/`UpdateApp` and `appinfo` grouping.
4. Update the `M7-05a` parity table note and docs; add import fixture test.
5. `make build`; `./scripts/run-tests.sh -count=1`.

## Tests

- `TestResolveAppID`, `TestAliases`.
- `TestUpdatableGrainsUsesAppIdReplacement`, `TestUpdateAppSwitchesToReplacementPackage`,
  `TestUpdateAppRespectsReplacementVisibility`, `TestAppInfoGroupsReplacementAppIds`.
- Import parity: `TestImportOldAppIdBecomesUpdatable`.

## Definition of done

- A grain running a package with an old app ID is listed as updatable when a
  visible package with the replacement app ID is installed, and
  `updateApp` switches it after the M1-08 backup/stop sequence.
- A grain whose app ID has no replacement behaves exactly as before.
- `./scripts/run-tests.sh -count=1` and `make build` pass.
- `M7-05a` parity table has the alias note/row and docs are updated.

## Pitfalls

- App IDs are 52-character base32 signing keys; never fuzzy-match or truncate
  them. Only exact entries in the replacement table are aliases.
- Do not rewrite `packages.appId` or `grains` rows; old packages may still be
  in use by running grains, and imported data must keep its provenance.
- Replacement chains can exist; resolve to a fixed point and detect cycles.
- Don't let one user's private replacement package leak through alias lookup:
  apply `packageAccessibleTo` after collecting candidates.
- The app index/market may advertise a replacement version under a new ID; do
  not assume the index is aware of the replacement table.

## Implementation notes

- **Status/summary.** Implemented 2026-12-16. New host-buildable
  `internal/common/appids` carries a verbatim copy of Sandstorm's
  `appIdReplacementList` from `src/sandstorm/appid-replacements.capnp` at
  `dev` HEAD `9e77f23f96ae69d138028c62b9456aaba3415e01`, including MediaWiki,
  Dillinger, MediaGoblin and the older entries (and Sandstorm's "example entry"
  for My Cool Example App, which is an active list entry in that file).
  `Resolve` follows chains to a fixed point, returns the input on a cycle or
  repeated edge, and returns unknown IDs unchanged; `Aliases` returns the input
  first then every table ID resolving to the same canonical ID, deduplicated
  and sorted after the input so the order is stable.
- **Database/update detection (R2).** `internal/server/database/queries.go`
  adds `PackagesByAppIDs(appIDs []string)` (one `IN (?,...)` placeholder query,
  newest `appVersion` first) and leaves `PackagesByAppId` exact.
  `UpdatableGrains` keys its `newestVisible` map by `appids.Resolve(appID)` and
  looks up grains under `appids.Resolve(update.AppID)`; `GrainUpdate.AppID`
  still reports the grain package's stored app ID. `newestVisiblePackage`
  (`internal/server/main/viewcontroller.go`) now queries
  `PackagesByAppIDs(appids.Aliases(appID))` and still filters through
  `packageAccessibleTo`, readiness and `minUpgradableAppVersion`, so a private
  replacement package cannot leak and an unready one is never a target.
- **UpdateApp (R3).** `UpdateApp` already delegates target selection to
  `newestVisiblePackage`, so aliases work without changing its backup/stop
  sequence. After a successful update `grains.packageId` points at the
  replacement package; neither package row's `appId` is rewritten. The
  legacy/empty-`appId` refusal is unchanged, as is restore's exact lookup
  (not part of this step).
- **Shell grouping (R4).** `internal/common/appinfo.Group` keys non-empty
  packages by `appids.Resolve(AppID)`, so old and replacement packages appear as
  one app under the canonical replacement ID with the newest metadata/icon,
  while all package versions remain in `Packages` (and admin/uninstall
  surfaces still see every package row).
- **Legacy import parity (R6).** `import.go` is unchanged (no schema change and
  no mapping: stored `appId` values are not rewritten). The `M7-05a` parity
  table has a new `done` row for Sandstorm app-ID replacement pairs, and
  `doc/migrate-from-sandstorm.md` carries the matching row plus a sentence that
  imported grains of repackaged apps become updatable.
- **Docs (R8).** `doc/develop/packaging.md` gains an "App-ID replacements
  (repackaged apps)" section: provenance, read-time behaviour, how to add an
  entry, and that the table is a compatibility exception, not a general rename.
- **Tests.** `TestResolveAppID`, `TestAliases`
  (`internal/common/appids/appids_test.go`); `TestUpdatableGrainsUsesAppIdReplacement`
  (`internal/server/database/update_test.go`); `TestUpdateAppSwitchesToReplacementPackage`,
  `TestUpdateAppRespectsReplacementVisibility`
  (`internal/server/main/update_test.go`); `TestAppInfoGroupsReplacementAppIds`
  (`internal/common/appinfo/appinfo_test.go`); `TestImportOldAppIdBecomesUpdatable`
  (`internal/server/database/legacy/import_test.go`). RED proven by three
  compiling mutations (canonical map key in `UpdatableGrains`, alias candidate
  list in `newestVisiblePackage`, appinfo grouping key): each named test failed
  and the tree was restored.
- **No schema change** (no migration; next free migration version stays **20**).
  No new capnp ordinals. `make build`, `./scripts/run-tests.sh -count=1` and
  `scripts/doc-check.sh` pass. Next unimplemented step in plan order is
  `M8-02` (`M8-02` has all dependencies merged, and `M8-03` is also unblocked
  but higher-numbered).
