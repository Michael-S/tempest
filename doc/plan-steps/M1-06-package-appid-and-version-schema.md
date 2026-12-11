# M1-06 - App identity and version in the packages table

Milestone: M1 - Grain and app lifecycle
Plan item: M1.6
Depends on: M0-05 (install path)
Blocks: M1-03a (backup metadata), M1-07, M1-08, M1-09, M6-01a
Size: 2-3 days

## Context

`packages` (`schema.go:29-43`) has only `id` (128-bit sha256 prefix, hex),
`manifest` (capnp blob) and `ready`. There is no app id, no version, no owner,
no install time.

Consequences: two versions of the same app are indistinguishable; updates cannot
be detected; uninstall cannot warn about dependent grains; the backup metadata
format (`grain.GrainInfo.appId/appVersion`) cannot be filled.

What is available at install time: `spk.Unpack` returns
`ExtractedPackageMetadata{Dir, AppID, Hash, Manifest}`
(`pkg/exp/spk/unpack.go:41-46`); `AppID` comes from the verified signature
(`unpack.go:82`). The manifest (`capnp/package.capnp:75-111`) has
`appVersion @4 :UInt32`, `minUpgradableAppVersion @5 :UInt32`,
`appMarketingVersion @6`, `minApiVersion @0`, `maxApiVersion @1`.

`installStream.install` (`install-app.go:50-88`) currently throws away `AppID`.

## Goal

Every installed package records which app it is, which version, the minimum
version it can be upgraded from, who installed it, and when. Installing a
package whose API version range excludes Tempest's supported API version is
refused with a clear message.

## Requirements

R1. Schema additions to `packages` (all nullable except `appId`):
   - `appId TEXT NOT NULL` - `AppID.String()` (hex app id)
   - `appVersion INTEGER NOT NULL` - `manifest.AppVersion()`
   - `minUpgradableAppVersion INTEGER NOT NULL DEFAULT 0`
   - `ownerAccountId TEXT` - nullable; see `M1-07`
   - `installTime INTEGER NOT NULL` - Unix seconds
   Add to the `CREATE TABLE` and to the idempotent migration helper. For
   existing databases, rows have no values: `ALTER TABLE ... ADD COLUMN appId
   TEXT` cannot be `NOT NULL` without a default, so add them nullable, backfill
   in Go, then rely on the code treating empty as "unknown". Do **not** rebuild
   the table in this step; `M5-03` can tighten it later.
R2. `database.Package` gains the fields; `AddPackage` writes them.
R3. `install-app.go` passes `meta.AppID`, `meta.Manifest.AppVersion()`,
   `meta.Manifest.MinUpgradableAppVersion()`, and the installing account.
R4. Backfill on startup: for any package row with empty `appId`, read
   `config.PackagesDir/<id>/sandstorm-manifest`, parse the manifest, and fill
   `appVersion`/`minUpgradableAppVersion`. `appId` cannot be recovered from the
   manifest (it is the signing key) - leave it empty and log a warning naming
   the package id. Document that such packages cannot be updated and must be
   reinstalled.
R5. API version check: define `const SupportedApiVersion = 1` in
   `internal/server/main` (match Sandstorm's current API version; check
   `sandstorm_code/src/sandstorm/` for the constant and copy the value, not the
   mechanism). At install, reject when
   `manifest.MinApiVersion() > SupportedApiVersion ||
    manifest.MaxApiVersion() < SupportedApiVersion`
   with an error naming the app's range and Tempest's version.
R6. `CredentialPackages` keeps its current "all packages" behaviour until
   `M1-07`; this step only changes the data.
R7. Queries needed by later steps: `PackagesByAppId(appId) ([]Package, error)`,
   `NewestPackageForApp(appId) (Package, error)` (highest `appVersion`).

## Design

```go
type Package struct {
    ID       types.ID[Package]
    AppID    string
    AppVersion, MinUpgradableAppVersion uint32
    Owner    types.AccountID // "" = legacy/global
    InstallTime time.Time
    Manifest spk.Manifest
}
```

`AddPackage` SQL grows to match. `CredentialPackages` scans the new columns;
keep the `SELECT` explicit (no `SELECT *`).

## Steps

1. `schema.go`: columns + migration calls.
2. `queries.go`: `Package` struct, `AddPackage`, scan sites
   (`CredentialPackages` at :51-77), new queries.
3. `install-app.go`: pass metadata through; API version check.
4. `main.go` (server startup): call `backfillPackageMetadata(db)` before serving.
5. `make build`.

## Tests

- `TestAddPackageStoresAppMetadata`: install the test app; row has non-empty
  `appId`, `appVersion` from the manifest, `installTime` ~ now.
- `TestInstallRejectsIncompatibleApiVersion`: build a manifest with
  `minApiVersion = SupportedApiVersion+1` in a test helper (construct the capnp
  struct directly, no need for a real spk) and assert rejection.
- `TestBackfillFillsVersions`: insert a row with empty `appId`/`appVersion` and a
  manifest on disk; run backfill; versions filled, `appId` still empty, warning
  logged.
- `TestPackagesByAppId` / `TestNewestPackageForApp`: two versions -> newest wins.

## Legacy import parity

**Required in this commit.** `importPackages` (`legacy/import.go:261-290`) reads
the manifest from `apps/<id>/sandstorm-manifest` and inserts. Extend it to:

1. read the Mongo `packages` document's `appId` field if present (inspect a real
   snapshot; Sandstorm's `Packages` collection stores `appId` on the document),
2. set `appVersion`/`minUpgradableAppVersion` from the manifest it already
   parses,
3. set `installTime` to the Mongo document's `createdAt`/`updatedAt` if present,
   else 0,
4. set `ownerAccountId` to NULL (Sandstorm packages are global).

If `appId` is genuinely absent from the snapshot, leave it empty and add a row
to `M7-05`'s parity table recording the gap plus the user-visible consequence
(no update path for imported packages). Add an import test with a two-package
snapshot fixture asserting both rows carry distinct `appId`s.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: `sqlite3 sandstorm.sqlite3 'select id, appId, appVersion from packages'`
  shows values for a freshly installed app; an old database backfills versions
  on startup.

## Pitfalls

- `AppID.String()` may not be hex; check `pkg/exp/spk/appId.go:19-45`. Store the
  exact string it produces and compare with `==`; do not normalise case.
- `Manifest.AppVersion()` returns `uint32`; SQLite stores it as INTEGER, and
  scanning into `*uint32` works with `mattn/go-sqlite3` but scanning into
  `uint32` from a NULL fails. Use `sql.NullInt64` for the nullable migration
  window.
- The package `id` is a hash of the *file*, so two builds of the same app
  version have different ids. Never key updates on package id.
- `SupportedApiVersion` must match what the real apps declare. EtherCalc and
  Wekan both declare `minApiVersion = 0`; a wrong constant will reject
  everything. Verify against `sandstorm_code` before hardcoding.
