# M1-09 - Uninstall an app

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
