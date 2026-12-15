# M1-06 - App identity and version in the packages table

Status: implemented (2026-12-12); see Implementation notes.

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

## Implementation notes

Implemented in commit `M1-06: record app identity and version ...` (2026-12-12).

Post-step locations (line numbers in the current tree):

- `database.Package` with the new fields: `schema.go:13-37`.
- `packages` CREATE TABLE and the five `addColumnIfMissing` calls:
  `schema.go:51-96` and `schema.go:99-103`.
- `AddPackage`: `queries.go:39-79`; `scanPackage`: `queries.go:103-143`;
  `PackageByID`: `queries.go:144-162`; `PackagesByAppId`:
  `queries.go:163-187`; `NewestPackageForApp`: `queries.go:188-208`;
  `PackagesWithoutAppId`: `queries.go:209-231`; `SetPackageVersions`:
  `queries.go:232-245`; `CredentialPackages`: `queries.go:246-283`.
- `SupportedApiVersion`/`checkApiVersion`: `install-app.go:31-69`;
  `installStream.install`: `install-app.go:97-177`.
- `backfillPackageMetadata`: `package-metadata.go:27-77`, called at
  `main.go:25`.
- `encodeGrainBackupMetadata`: `backup.go:174-242`.
- `importPackages`: `legacy/import.go:267-308`; `appsDir`:
  `legacy/import.go:261-265`.

Tests added:

- `internal/server/database/package_test.go`: `TestAddPackageStoresAppMetadata`,
  `TestAddPackageReinstallFillsAppId`, `TestAddPackageZeroInstallTime`,
  `TestPackagesByAppIdAndNewest`, `TestPackagesWithoutAppId`.
- `internal/server/main/package_metadata_test.go`:
  `TestInstallStoresPackageAppMetadata` (real `test-app.spk` install: appId,
  owner, install time), `TestInstallRejectsIncompatibleApiVersion`,
  `TestBackfillFillsVersions` (legacy row + manifest on disk + warning).
- `internal/server/database/legacy/import_test.go`:
  `TestImportPackagesCarryAppIdentity` (two packages, distinct appIds,
  versions from the manifest, `createdAt` becomes install time, owner NULL).
- `backup_test.go`: the appId assertion is now `app123` (the package row's
  value).

RED was verified by (a) making `checkApiVersion`'s condition `false && ...`
(`TestInstallRejectsIncompatibleApiVersion` then passed, failing the test) and
(b) restoring `SetAppId("")` in `encodeGrainBackupMetadata`
(`TestBackupZipLayout` then failed). Both mutations were reverted before the
commit; the final `./scripts/run-tests.sh` and `make build` pass on the clean
tree.

Deviations:

1. **`SupportedApiVersion` is 0, not 1.** R5 said to copy Sandstorm's current
   API version and named 1. Sandstorm pins `MAX_DEFINED_APIVERSION = 0`
   (`sandstorm_code/src/sandstorm/spk.c++:71`), and `cmd/test-app`, EtherCalc
   and Wekan all declare `minApiVersion = 0` / `maxApiVersion = 0`. With 1,
   `maxApiVersion < 1` rejects every one of them, including the test app used
   by the e2e tests. The constant is 0 and the check is `min > 0 || max < 0`.
2. **`appId` is base32, not hex.** The Context called `AppID.String()` a hex
   app id; `pkg/exp/spk/appId.go:19-21` uses Sandstorm's base32 alphabet
   (`0123456789acdefghjkmnpqrstuvwxyz`). The exact string is stored and
   compared with `==`, which also matches the `appId` string a Sandstorm
   snapshot's package document carries.
3. **The new columns are nullable in `CREATE TABLE`, not `NOT NULL`.** R1
   requires `NOT NULL` for `appId`/`appVersion`/`installTime` while also
   admitting that `ALTER TABLE ADD COLUMN` cannot produce that on an existing
   database. Keeping one shape (nullable in both fresh and migrated DBs) means
   one scan path: `scanPackage` reads them through `sql.Null*` and reports
   empty/0 as "unknown". `M5-03` did **not** tighten them (see its
   Implementation notes, deviation 4): `appId` has no truthful value for old
   rows, and `ALTER COLUMN` does not exist in SQLite, so tightening needs a
   table rebuild. A later migration appended after version 15 may do that for
   the version columns once a manifest backfill exists; it must not edit
   migration 1.
4. **`AddPackage` derives `appVersion`/`minUpgradableAppVersion` from the
   manifest.** The struct fields are populated by reads, but on write the
   manifest is the single source of truth, so a caller cannot store a version
   that disagrees with the blob. `AppID`, `Owner` and `InstallTime` come from
   the caller because only the install path knows them.
5. **A zero `InstallTime` is stored as NULL, not "now".** Imported rows have
   no timestamp and must not be given one; `installStream` passes
   `time.Now()` explicitly instead. `scanPackage` reports both NULL and 0 as
   the zero time.
6. **`AddPackage` now upserts metadata instead of `DO NOTHING`.** R4's
   remediation is "reinstall", but with `DO NOTHING` a reinstall of the same
   `.spk` (same content hash, same id) could never fill `appId`. The
   `ON CONFLICT` branch now updates `appId` (when non-empty), the version
   columns and a missing owner, and keeps the original install time.
7. **`appId` in backup metadata is filled here.** This closes `M1-03a`
   deviation 3: `encodeGrainBackupMetadata` writes `pkg.AppID`/`pkg.AppVersion`
   from the package row, and `TestBackupZipLayout` asserts the id. Legacy
   packages whose `appId` could not be recovered write an empty appId, which
   `M1-03b` is told to reject.
8. **The importer's apps directory is a variable.** `importPackages` previously
   hard-coded `config.Localstatedir + "/sandstorm/apps"`, so no test could
   exercise it. It is now the package-level `appsDir` (same pattern as
   `tempDir`/`packagesDir`/`grainsDir` in `internal/server/main`), overridden
   by `TestImportPackagesCarryAppIdentity`.
9. **Backfill failures are warnings, not startup failures.** An unreadable or
   unparsable `sandstorm-manifest` skips that package with a warning; a
   database error is logged by `Main` and the server still serves. The
   alternative (refuse to start) would take the whole instance down because of
   one broken package directory.

Legacy import parity: `importPackages` now reads the Mongo document's `appId`,
takes `appVersion`/`minUpgradableAppVersion` from the manifest it already
parsed, uses `createdAt`/`updatedAt` as `installTime` when present (NULL
otherwise), and leaves `ownerAccountId` NULL because Sandstorm packages are
global. `import_test.go` covers two packages with distinct appIds. The
`M7-05a` parity-table rows for `appId` and `appVersion` are marked done.

Manual DoD not run (no installed dev server in this environment). The two
observations it asks for are covered by tests: a freshly installed package has
non-empty `appId`/`appVersion` (`TestInstallStoresPackageAppMetadata`) and a
pre-M1-06 row backfills its versions on startup (`TestBackfillFillsVersions`).

