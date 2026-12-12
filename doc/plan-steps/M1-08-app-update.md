# M1-08 - Update an app and migrate its grains

Milestone: M1 - Grain and app lifecycle
Plan item: M1.8
Depends on: M1-06, M1-07, M1-03a (backup before update), M1-04
Blocks: M6-01b
Size: 3-4 days
Status: implemented (merged to `main`; branch deleted)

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

## Implementation notes

Implemented 2026-12-12. `./scripts/run-tests.sh` and `make build` pass. The
manual two-version check was not run on this machine (it needs an installed,
privileged sandbox layout and a second `.spk`); the semantics are covered by
the tests below, which drive a real keyring sync and the real `updateApp` RPC
through a capnp client with a fake container.

Tests added:

- `internal/server/database/update_test.go`:
  `TestUpdatableGrainsFindsNewerVersion`, `TestUpdatableGrainsIgnoresSameVersion`,
  `TestUpdatableGrainsReflectsMinUpgradable`,
  `TestUpdatableGrainsSkipsEmptyAppID`, `TestUpdatableGrainsSkipsTrashed`,
  `TestUpdatableGrainsPackageVisibility`, `TestUpdatableGrainsScopedToKeyring`,
  `TestGrainAppInfo`, `TestSetGrainPackage`.
- `internal/server/main/update_test.go`: `TestUpdatableGrains`,
  `TestUpdateRefusesWhenMinUpgradableTooHigh`, `TestUpdateKeepsVarData`,
  `TestUpdateWritesBackupBeforeSwitch`, `TestUpdateStopsContainerFirst`,
  `TestUpdateNotOwner`, `TestKeyringSyncCarriesUpdateState`.
- `internal/server/database/legacy/import_test.go`:
  `TestImportPackagesWithoutAppIdNeverUpdate` (two legacy packages with no
  `appId`, one grain: no spurious update).

### Post-step line map (commit `fe51440`)

`internal/server/database/queries.go`:

- `GrainUpdate` struct: 284; `UpdatableGrains`: 309-440 (visibility rule at
  319-332, keyring-scoped grain query at 375-392, empty-appId guard at 414-417)
- `GrainAppInfo`: 520-548; `SetGrainPackage`: 550-580

`capnp/external.capnp`:

- `UiView.appVersion @5`: 149; `updateAvailable @6`: 153;
  `updateAppVersion @7`: 158; `updateUpgradable @8`: 162
- `UiView.Controller.updateApp @9`: 251-261

`internal/server/main/`:

- `viewcontroller.go`: `grainPackageSwitcher` seam 415-418;
  `newestVisiblePackage` 424-461; `UpdateApp` 465-571 (refusal paths
  485-522, backup + switch 533-560)
- `backup.go`: `writeGrainBackupToFile` 298-330 (temp file + rename)
- `external-api.go`: `viewsPuller.Sync` fetches `UpdatableGrains` at 273 and
  sets the four `UiView` fields at 291-296
- `init-storage.go`: `BackupsDir` creation at 15
- `install-app.go`: `backupsDir` test seam at 32
- `internal/config/derived.go`: `BackupsDir` at 13

Shell:

- `internal/browser/main/model.go` `Grain` update fields: 145-158
- `internal/browser/main/grainpusher.go` `uiViewToGrain` copies them: 72-84
- `internal/browser/main/message.go` `UpdateGrainApp` 165, `GrainAppUpdated`
  171, handlers 956-1002
- `internal/browser/main/view.go` `viewOpenGrainMenu` 572-594,
  `viewUpdateGrainMenuItem` 596-628, `viewGrain`/`viewGrainUpdateBadge`
  757-805

### Deviations and additions

1. **The shell needs update state, so `external.UiView` grew four fields.**
   R6 requires a badge, but the step only specified `updateApp`. Adding
   `appVersion @5`, `updateAvailable @6`, `updateAppVersion @7` and
   `updateUpgradable @8` lets the keyring sync carry it without a capability
   call per grain. `UpdatableGrains` is queried once per sync; the package
   comparison reads only `id, appId, appVersion, minUpgradableAppVersion` so
   a sync does not decode every manifest. `updateApp @9` is unchanged.
2. **Ordering differs from R4: the container is stopped before the backup.**
   A running app may be writing `var/`, so a backup taken first is not a
   consistent snapshot. Authorization and metadata reads happen in a short
   read transaction; then the container is stopped and waited for, the backup
   is written, and only then is `packageId` changed. A failed backup leaves
   the grain on the old package (stopped; the next request restarts it), so no
   durable state has changed before the backup succeeds.
3. **`UpdatableGrains` is scoped to the caller's keyring.** The step says
   "each grain"; the shell lists keyring grains, so the query joins
   `keyringEntries`/`sturdyRefs` exactly as `AllUiViews` does. Shared grains
   appear; another account's private grain does not. Admins see every
   *package*, but only grains in their own keyring, matching what the grain
   list shows them.
4. **Target selection skips non-ready packages.** `PackagesByAppId` does not
   return `ready`; `newestVisiblePackage` re-reads the candidate via
   `PackageByID`, so a package whose install is still unpacking is never an
   update target. `UpdatableGrains` filters `ready = true` in SQL. A target
   whose version is not greater than the grain's is not an update (a rebuild
   at the same version is ignored).
5. **`SetGrainPackage` validates the target package exists.** Foreign keys are
   not enforced by `database.Open`, so a typo would otherwise point a grain at
   a missing package. It returns `ErrNoSuchPackage` or `ErrNoSuchGrain`.
6. **The backup is written atomically.** `writeGrainBackupToFile` creates a
   0600 temp file in the destination directory, writes the same zip the
   download endpoint produces, fsyncs and renames it into place. Names are
   `<grainID>-<UTC timestamp>.zip`; the directory
   (`<localstatedir>/sandstorm/backups`) is created at startup with 0700, like
   the grains directory. `backupsDir` is a variable so tests redirect it.
7. **`grainPackageSwitcher` is a test seam.** `TestUpdateStopsContainerFirst`
   swaps the method value for one that asserts the grain's container is
   already gone when `packageId` changes. Production always uses
   `database.Tx.SetGrainPackage`.
8. **Refusals are in-band, not exceptions.** The caller not being owner/admin
   and a trashed grain throw (same as `restart`); "already up to date", "no
   recorded app identity (legacy import)" and "cannot upgrade from vX to vY"
   return `ok = false` with a message. The shell shows that message as an
   ordinary error notice. A successful update bumps an open grain's iframe
   reload counter and resyncs the keyring; "Update all" remains out of scope
   per R6.
9. **No schema change, so no `M7-05a` mapping change beyond one row.** The
   Legacy import parity work is the empty-`appId` guard in `UpdatableGrains`
   plus `TestImportPackagesWithoutAppIdNeverUpdate`; `import.go` itself needed
   no change, and the parity table gained one row describing the guard.
10. **The backup inherits `M1-03a`'s known race.** Dropping the container and
    cached sessions narrows it, but another request can still start the grain
    between the `Wait` and the directory walk; there is no per-grain backup
    latch yet (closing that was out of scope for `M1-03a`). The backup is a
    safety net for a failed upgrade, not a strict point-in-time snapshot.
    `make install`/`initStorage` creates the backups directory 0700, and
    nothing prunes it yet: operators own retention for now.
