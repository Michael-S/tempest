# M1-09 - Uninstall an app

Status: implemented (2026-12-12); see Implementation notes.

Milestone: M1 - Grain and app lifecycle
Plan item: M1.9
Depends on: M1-07 (ownership), M1-06
Blocks: M6-01b
Size: 1-2 days

## Context

There is no package deletion. `packages` rows and
`config.PackagesDir/<id>` directories accumulate forever. `grains.packageId`
references `packages(id)`, so deleting a package that grains use must be
prevented (or would orphan them).

## Goal

An owner can uninstall an app they installed, provided no grains reference it.
The UI explains why it is blocked and how many grains are in the way. Global
apps can only be uninstalled by an admin.

## Requirements

R1. `database` methods:
   - `CountGrainsForPackage(pkgID) (int, error)` - counts live (non-trashed)
     grains **and** trashed grains separately; both block deletion.
   - `DeletePackage(pkgID) error` - deletes the row; returns
     `ErrPackageInUse` if any grain references it (check inside the same
     transaction, do not rely on FK errors).
R2. `UserSession` gains `uninstallPackage @2 (id :Text) -> (ok :Bool, reason :Text);`
   (after `listPackages @1`). Rules:
   - package must exist and be visible to the caller (own or global); use
     `packageAccessibleTo(role, accountID, pkg)` (`M1-07`)
   - own package: allowed
   - global package: admin only
   - if grains reference it: `ok=false` with `reason` naming the count
R3. Filesystem: after the row is gone, `os.RemoveAll(config.PackagesDir/<id>)`.
   If removal fails, log an error and leave the row deleted (the directory is
   inert); do not resurrect the row.
R4. Refuse to uninstall the package of a grain that is currently running: the
   grain count check covers it, since a running grain exists in the DB.
R5. Shell: an uninstall button on the app list with a confirmation naming the
   app; on failure show the reason inline.
R6. No cascade to grains. Ever. If the user wants to remove the app, they trash
   the grains first.

## Design

```go
func (tx Tx) DeletePackage(pkgID types.ID[Package]) error {
    var n int
    if err := tx.sqlTx.QueryRow(`SELECT count(*) FROM grains WHERE packageId = ?`, pkgID).Scan(&n); err != nil { return err }
    if n > 0 { return fmt.Errorf("%w: %d grain(s)", ErrPackageInUse, n) }
    res, err := tx.sqlTx.Exec(`DELETE FROM packages WHERE id = ?`, pkgID)
    ...
}
```

## Steps

1. `queries.go`: sentinel, count, delete.
2. `capnp/external.capnp`: `uninstallPackage @2` on `UserSession`.
3. `external-api.go`: implementation (role + visibility checks via
   `packageAccessibleTo` or a direct owner lookup).
4. Shell: button + confirmation.
5. `make build`.

## Tests

- `TestUninstallRemovesRowAndDir`.
- `TestUninstallBlockedByGrains`: one live grain -> `ok=false`, row intact.
- `TestUninstallBlockedByTrashedGrain`.
- `TestUninstallForeignPackageRejected`.
- `TestUninstallGlobalRequiresAdmin`.
- `TestUninstallMissingPackage`: idempotent `ok=false` with reason, no panic.

## Legacy import parity

Imported packages are global (`ownerAccountId IS NULL`), so only an admin can
uninstall them - which is the correct rule. Add an import test that a
non-admin's uninstall of an imported package is refused.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: install an app, create a grain, try to uninstall -> blocked with a
  count; trash and permanently delete the grain, uninstall -> succeeds and the
  directory is gone.

## Pitfalls

- Trashed grains still reference the package; counting only live grains would
  let you delete a package that a restorable grain needs. Count both.
- `packages.id` is referenced by `grains.packageId` without `ON DELETE`; with
  foreign keys off (the default for this driver unless configured) the delete
  would succeed and orphan grains. The explicit count check is the real
  protection - keep it.
- Deleting the directory while a container from that package is running will
  not stop the container (it has the image bind-mounted). The grain count check
  prevents this in practice; if you add force-uninstall later, kill containers
  first.

## Implementation notes

Implemented 2026-12-12 on `step/M1-09-app-uninstall`; merged to `main` with this
doc commit. No database schema change, so no new import mapping is needed; the
legacy cases are covered by tests (see deviations).

### Post-step line map

- `internal/server/database/queries.go`: `ErrPackageInUse` at `:166-170`;
  `CredentialPackages` at `:261-290`; `CountGrainsForPackage` at `:291-308`;
  `DeletePackage` (comment included) at `:299-357`. Everything after
  `CredentialPackages` moved down by the new block.
- `capnp/external.capnp`: `uninstallPackage @2` at `:121`. The generated
  `capnp/external/external.capnp.go` is gitignored; `make build` regenerates it.
- `internal/server/main/external-api.go`: `ListPackages` at `:351-387`,
  `UninstallPackage` at `:389-477`; `InstallPackage` moved to `:584-610` and
  `pkgController.Create` to `:488-582`.
- `internal/browser/main/message.go`: `UninstallPackage`,
  `PackageUninstalled` and `PackageUninstallFailed` messages at `:54-75`;
  handlers at `:361-424`. `SpawnGrain`'s handler moved to `:438-499`.
- `internal/browser/main/model.go`: `Model.PackageErrors` at `:32-34`,
  initialised at `:223`.
- `internal/browser/main/view.go`: `viewApps` still starts at `:216`; the
  uninstall button and inline refusal render at `:276-306`.

### Tests added

- `internal/server/main/uninstall_test.go`: `TestUninstallRemovesRowAndDir`,
  `TestUninstallBlockedByGrains`, `TestUninstallBlockedByTrashedGrain`,
  `TestUninstallForeignPackageRejected`, `TestUninstallGlobalRequiresAdmin`,
  `TestUninstallMissingPackage`. They drive the `uninstallPackage` RPC through
  a real `UserSession` client.
- `internal/server/database/package_test.go`:
  `TestCountGrainsForPackageCountsTrashed`, `TestDeletePackageRefusesInUse`,
  `TestDeletePackageRemovesRow`, `TestDeletePackageMissing`.
- `internal/server/database/legacy/import_test.go`:
  `TestImportPackageDeletionBlockedWhileGrainExists`.

Each enforcement test was proved RED by disabling both layers at once (the
`n > 0` refusal in `UninstallPackage`, the count check in `DeletePackage`, the
`packageAccessibleTo` check and the global-package admin check): all four
refusal tests failed, then passed after restore.

### Deviations

1. **R1's "counts live and trashed separately" is one total.** The mandated
   signature is `CountGrainsForPackage(pkgID) (int, error)`, so the method
   returns a single count that includes both live and trashed grains (the
   comment says so). Nothing needs the split; the refusal reason reports the
   combined number. If a future UI wants "N live, M trashed", the query can
   grow a second count without changing callers' meaning.
2. **The legacy-parity import test cannot exercise the role check.** The
   admin/owner rule lives in `servermain` (`userSessionImpl.UninstallPackage`);
   the `legacy` package cannot reach it. Two tests cover the parity case instead:
   `TestImportPackageDeletionBlockedWhileGrainExists` proves an imported grain
   blocks deletion through the new database methods and that the imported
   package is global (`Owner == ""`), and `TestUninstallGlobalRequiresAdmin`
   seeds a row exactly as the importer leaves it (owner NULL) and proves a
   non-admin is refused while an admin succeeds. Imported packages therefore
   behave as the section requires.
3. **An admin may uninstall another account's private package.** R2 names the
   owner rule and the global-package rule; visibility is `packageAccessibleTo`,
   which admits admins to every package. This is the intended admin divergence
   (`M3-09`) and matches `Package.controller`'s existing behaviour.
4. **The manual DoD was not run.** The automated tests perform the same
   sequence at the RPC seam (install-equivalent row + directory, blocked with a
   count while a live or trashed grain exists, succeeds after the grain rows are
   gone) and additionally stat the directory. `make build` type-checks the wasm
   shell, which has no unit tests.

### Behaviour notes for later steps

- Deletion order is: commit the row delete, then `os.RemoveAll` the package
  directory. A failed removal is logged and the row stays deleted; the
  directory is inert without a row.
- `grains.packageId` has no `ON DELETE` and foreign keys are off by default, so
  the explicit count check (not the FK) is the protection. Do not remove it
  when adding force-uninstall; a force path must kill running containers before
  deleting the directory.
- The shell keeps per-package refusal text in `Model.PackageErrors`, cleared by
  a successful uninstall, by `RemovePackage`, and by a full `ClearPackages`
  resync.
