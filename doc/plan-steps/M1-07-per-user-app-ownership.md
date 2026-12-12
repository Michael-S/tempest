# M1-07 - Per-user app ownership

Milestone: M1 - Grain and app lifecycle
Plan item: M1.7
Depends on: M1-06
Blocks: M1-08, M1-09, M6-01b
Size: 1 day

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
