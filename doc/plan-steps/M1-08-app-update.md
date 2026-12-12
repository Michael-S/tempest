# M1-08 - Update an app and migrate its grains

Milestone: M1 - Grain and app lifecycle
Plan item: M1.8
Depends on: M1-06, M1-07, M1-03a (backup before update), M1-04
Blocks: M6-01b
Size: 3-4 days

## Context

With `M1-06` every package records its `appId` and `appVersion` (legacy rows
whose `appId` could not be recovered keep it empty; see its Legacy import
parity section), and
`grains.packageId` points at the package the grain was created from. There is no
code that moves a grain to a newer package, and no UI for it.

Sandstorm's rule: a grain may be upgraded to a new package version only if
`newPkg.minUpgradableAppVersion <= grain.appVersion`. The grain keeps its
`var/` directory; only `packageId` changes and the container is restarted.

## Goal

The owner sees "Update available" for a grain when a newer version of the same
app is installed, can click Update, and the grain runs the new version with its
data intact. If the new version cannot upgrade from the old one, the UI says so
and refuses.

## Requirements

R1. `database` methods:
   - `GrainAppInfo(grainID) (appId string, appVersion uint32, packageId types.ID[Package], error)`
     (join `grains` -> `packages`)
   - `SetGrainPackage(grainID, packageId) error`
   - `UpdatableGrains(accountID) ([]GrainUpdate, error)` where
     `GrainUpdate{GrainID, Title, AppID, FromVersion, ToVersion, ToPackageID, Upgradable bool}`
     computed by joining each grain to the newest package of the same `appId`
     visible to the account. Visibility was made per-user by `M1-07`: use
     `PackagesByAppId` plus `packageAccessibleTo(role, accountID, pkg)` from
     `permissions.go`, not the unfiltered `NewestPackageForApp`. An admin sees
     every package; a user sees their own plus global (`NULL` owner) rows.
   R2. Upgradability: `to.MinUpgradableAppVersion <= from.AppVersion`. When false,
   `Upgradable=false` and the UI shows "cannot upgrade from vX to vY".
R3. `uiViewControllerImpl` gains
   `updateApp @9 () -> (ok :Bool, message :Text);`
   - authorise owner/admin
   - resolve target package (newest visible of same app id)
   - refuse if not upgradable, returning the reason
   - back up the grain first (call `M1-03`'s writer into
     `config.Localstatedir + "/sandstorm/backups/" + grainID + "-" + timestamp + ".zip"`,
     a new directory created at startup), so a failed upgrade is recoverable
   - `dropGrainRuntime` (stops container, drops sessions)
   - `SetGrainPackage`
   - do not touch `var/`
R4. Ordering: backup -> stop -> DB update -> (lazy start on next request). If the
   backup fails, abort before any state change.
R5. The update must be atomic with respect to requests: stop the container and
   drop sessions *before* changing `packageId`, so no request can start the new
   package while the DB still says old (or vice versa).
R6. Shell: an "Update" badge/button on the grain list and grain page; a bulk
   "Update all" is out of scope.
R7. On first start after update, the app may run its own migrations. Nothing to
   do server-side; the backup is the safety net.
R8. Log at info: grain id, from/to version, package ids.

## Design

```go
func (c uiViewControllerImpl) UpdateApp(ctx, p) error {
    tx := ...; defer rollback
    if err := c.authorize(tx); err != nil { return err }
    from, err := tx.GrainAppInfo(c.GrainID)
    // PackagesByAppId + packageAccessibleTo (M1-07), newest first:
    to, err := newestVisiblePackage(tx, accountID, role, from.AppID)
    if to.ID == from.PackageID { return ok, "already up to date" }
    if to.MinUpgradableAppVersion > from.AppVersion { return !ok, reason }
    // backup outside the tx
    if err := writeGrainBackupToFile(c.Server, c.GrainID, backupPath); err != nil { return err }
    killed, had := c.Server.dropGrainRuntime(c.GrainID)
    if had { killed.Wait() }   // outside the state lock, before switching packages
    if err := tx.SetGrainPackage(c.GrainID, to.ID); err != nil { return err }
    return tx.Commit()
}
```

Note: `dropGrainRuntime` inside a DB transaction is fine (it does not touch the
DB), but the `Wait()` must happen outside the state lock (the call already
returns the container for that) and the backup should be done before opening
the transaction to keep it short.

## Steps

1. `queries.go`: the three methods.
2. `internal/server/main/backup.go`: expose `writeGrainBackupToFile` (refactor
   from `M1-03`).
3. `capnp/external.capnp`: `updateApp @9` + result struct.
4. `viewcontroller.go`: implementation.
5. `main.go`/`init-storage.go`: create the backups directory.
6. Shell: badge + button.
7. `make build`.

## Tests

- `TestUpdatableGrains`: install v1 and v2 of the same app (two test packages
  with the same `appId` - build them with the same key in the test fixture),
  grain on v1 -> one update with `ToVersion=2`.
- `TestUpdateRefusesWhenMinUpgradableTooHigh`.
- `TestUpdateKeepsVarData`: write a file into the sandbox, update, assert the
  file is still there.
- `TestUpdateWritesBackupBeforeSwitch`: backup file exists and contains the old
  `metadata.appVersion`.
- `TestUpdateStopsContainerFirst`: fake container killed before
  `SetGrainPackage` (assert call ordering with a recording fake).
- `TestUpdateNotOwner`.

## Legacy import parity

Imported grains reference imported packages; `appId` may be empty for imported
packages (see `M1-06`). Such grains must simply never show an update, and
`UpdatableGrains` must skip rows with empty `appId` rather than matching all
empty-app-id packages to each other. Add that guard and an import test with two
legacy packages that have no appId: no spurious updates.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: install test-app v1, create a grain, install v2 (same key, bumped
  `appVersion`), see the update badge, update, confirm the app starts and data
  survives.

## Pitfalls

- Building two versions of the test app needs the same signing key:
  `cmd/test-app/sandstorm-keyring` holds it; change `appVersion` in
  `sandstorm-pkgdef.capnp` and rebuild to `_build/test-app-v2.spk`.
- `grains.packageId` has `REFERENCES packages(id)`; never delete the old package
  before updating grains (`M1-09` enforces that).
- The backup directory needs the same ownership/permissions as the grains dir
  (0700, server user).
- Do not update a trashed grain; skip it in `UpdatableGrains` and refuse in
  `UpdateApp`.
- Version numbers are `uint32`; `minUpgradableAppVersion` defaults to 0 in
  manifests that omit it, which means "any version can upgrade". Do not treat 0
  as "unknown".
