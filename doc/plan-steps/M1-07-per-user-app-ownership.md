# M1-07 - Per-user app ownership

Milestone: M1 - Grain and app lifecycle
Plan item: M1.7
Depends on: M1-06
Blocks: M1-08, M1-09, M6-01b
Size: 1 day
Status: implemented (branch `step/M1-07-per-user-app-ownership`)

## Context

`CredentialPackages` (`queries.go:246-283` after `M1-06`) has this comment and
behaviour:

```go
// Note: we don't yet handle app installation, so we behave as if all
// packages are installed for all users. When that changes, we will
// have to actually filter by account.
rows, err := tx.sqlTx.Query("SELECT " + packageColumns + " FROM packages")
```

So any user sees every package anyone installed, and can create grains from
them. Sandstorm scopes installed apps per user (an admin can install globally).

`M1-06` added `ownerAccountId` (nullable) and set it for new installs; legacy
imports and rows installed before `M1-06` leave it NULL.

## Goal

A user sees and can use the apps they installed, plus any legacy/global apps.
Admins can install for everyone. Nobody can create a grain from another user's
app unless it was installed globally.

## Requirements

R1. `CredentialPackages(cred)` resolves the account (via `CredentialAccount`),
   then selects packages where `ownerAccountId = ? OR ownerAccountId IS NULL`.
   A `NULL` owner means "installed globally / legacy" and stays visible to
   everyone - this is the documented backward-compatibility rule.
R2. Admin installs are global: `installStream` sets `ownerAccountId = NULL` when
   the installer's role encompasses admin **and** the request asks for a global
   install. Add a boolean `global :Bool` to the `installPackage` call chain:
   `UserSession.installPackage` params gain `global @0 :Bool` (append to the
   params struct; the method currently has no params).
   Non-admins requesting `global = true` get a permission error.
R3. `pkgController.Create` re-checks access: the caller must own the package or
   the package must be global or the caller must be admin. Do not rely on the
   list having filtered it - the controller capability can be held from an
   earlier session.
R4. `ListPackages` (`external-api.go:291-327` as of M0-02; `:287-323` before it)
   naturally follows
   `CredentialPackages`; no extra filtering.
R5. Install of a package that already exists globally by the same user is a
   no-op returning the existing package (idempotence from `M0-05`).
R6. Shell: an "Install for everyone" checkbox visible only to admins; the app
   list groups by app id and shows the version (`M1-10` does the presentation,
   this step only passes the flag).

## Design

```go
func (tx Tx) CredentialPackages(cred types.Credential) ([]Package, error) {
    account, err := tx.CredentialAccount(cred)
    if err != nil { return nil, err }
    rows, err := tx.sqlTx.Query(`
        SELECT id, appId, appVersion, minUpgradableAppVersion, ownerAccountId, installTime, manifest
        FROM packages
        WHERE ownerAccountId IS NULL OR ownerAccountId = ?
        ORDER BY appId, appVersion DESC`, account)
    ...
}
```

## Steps

1. `queries.go`: filter + scan new columns.
2. `capnp/external.capnp`: `installPackage` params gain `global @0 :Bool`.
3. `external-api.go` / `install-app.go`: thread the flag, role check, set owner.
4. `external-api.go` `pkgController.Create`: access check.
5. `internal/browser/main/message.go`: pass `Global: m.IsAdmin` from a checkbox.
6. `make build`.

## Tests

- `TestCredentialPackagesFiltersByOwner`: user A's package invisible to B.
- `TestCredentialPackagesIncludesGlobal`: `ownerAccountId IS NULL` visible to B.
- `TestAdminGlobalInstall`: admin installs with `global=true` -> NULL owner,
  visible to a fresh user.
- `TestNonAdminGlobalInstallRejected`.
- `TestCreateGrainFromForeignPackageRejected`: construct a `pkgController` for
  another user's package and call `Create` -> permission error.

## Legacy import parity

`importPackages` must set `ownerAccountId = NULL` so imported apps behave as
global, matching Sandstorm (where apps are server-wide). Add the assertion to
the import test: every imported package has a NULL owner and is visible to a
newly created visitor account.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: two dev users; user A installs an app, user B does not see it; admin
  installs globally, B sees it.

## Pitfalls

- `CredentialAccount` creates a visitor account on first sight of an unknown
  credential (side effect inside a read path). Calling it from
  `CredentialPackages` means listing packages can create an account. That is
  existing behaviour (`viewsPuller.Sync` does the same) - do not change it here,
  but note it for `M3-02`.
- Do not filter admins' view to their own packages: admins should see
  everything for administration (`M3-07`). `CredentialPackages` is the user
  view; add a separate admin query rather than special-casing here.
- The `global` flag must be on the *stream creation* params, not on
  `getPackage`, because the row is written before `getPackage` is called.

## Implementation notes

Implemented 2026-12-12. Tests and `make build` pass; the manual two-user check
was not run, and is covered by `TestCredentialPackagesFiltersByOwner`,
`TestCredentialPackagesIncludesGlobal`, `TestAdminGlobalInstall` and
`TestNonAdminGlobalInstallRejected`.

### Post-step line map (commit `3e4c833`)

`internal/server/database/queries.go`:

- `AddPackage`: 39-84 (the `ON CONFLICT` owner clause is at 64-72)
- `PackagesByAppId`: 168-192
- `NewestPackageForApp`: 193-213
- `CredentialPackages`: 256-299

`internal/server/main/install-app.go`:

- `installStream` struct: 57-76 (`global bool` at 62-67)
- `newInstallStream`: 84-91; `startInstallStream`: 92-108
- `install`: 110-201; `GetPackage`: 203-219

`internal/server/main/external-api.go`:

- `GetSessions`: 38-70 (`SetIsAdmin` at 66)
- `ListPackages`: 334-375
- `pkgController.Create`: 386-480 (access check at 411-416)
- `InstallPackage`: 482-508

`internal/server/main/permissions.go`: `packageAccessibleTo`: 29-46.
`internal/server/main/restore.go`: `restoreAccountID`: 150-173;
`packageForRestore`: 280-347.

Shell: `internal/browser/main/model.go` `Model.IsAdmin`: 94-103;
`message.go` `EditInstallGlobal`: 463-466, `NewAppPkgFile.Update`: 468;
`main.go` copies `Sessions.isAdmin` at 114; `view.go` `viewApps`: 215-340.

### Deviations and additions

1. **`Sessions.isAdmin @2 :Bool` was added to `external.capnp`.** R6 needs the
   shell to know whether the account is an admin, and `Sessions` carried only
   capability validity. It is presentation state; every privileged operation
   re-checks the role. Because ordinal 2 is now `isAdmin`, `M3-09`'s
   `AdminSession` must be appended as `admin @3`.
2. **`AddPackage` keeps a global row global on reinstall.** The old
   `COALESCE(excluded.ownerAccountId, packages.ownerAccountId)` let any user
   claim a global package by reinstalling it, which would hide it from everyone
   else and break R5's "exists globally" no-op. The conflict clause now
   preserves `NULL`.
3. **The restore path enforces the same package accessibility rule.** R3 names
   only `pkgController.Create`, but restoring a backup creates a grain from an
   app named by `metadata.appId`; without the check, a backup could make another
   user's private app run. `restoreAccountID` now returns the role and
   `packageForRestore` filters candidates with `packageAccessibleTo`, returning
   409 when the app is installed only for someone else. Covered by
   `TestRestoreForeignAppRejected`.
4. **Install UI ordering.** The existing file input starts the install on
   selection, so the admin checkbox state must be set before the file is
   chosen. The checkbox is hidden from non-admins, and `NewAppPkgFile.Update`
   also masks the flag with `m.IsAdmin()` before sending it.
5. **Signature change.** `startInstallStream` and `newInstallStream` take a
   `global bool`. The step's test helper in `install_e2e_test.go` drives the
   real `installPackage` RPC and writes the archive into the returned
   `ByteStream`, so the flag and both role checks are exercised end to end.
6. `TestImportPackagesCarryAppIdentity` gained the parity assertion: an
   account created after import sees both imported packages (NULL owner).

