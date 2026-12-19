# M11-02a - Market version metadata and up-to-date UI

Milestone: M11 - Sandstorm app market compatibility
Plan item: M11.2a (follow-up to M11-01; added 2026-12-18)
Depends on: M11-01, M6-01a, M6-01b
Blocks: M11-02b, M11-02c
Size: 1-2 days
Status: implemented

## Context

Read this section before touching code; it describes the tree as of commit
`70426c1` (after M11-01 and the concurrent-install fix). The repository is
`/home/mswierczek/Documents/projects/tempest`.

Today the Market page cannot tell whether an installed app is already current:

- `internal/server/market/market.go` defines `IndexApp` (the normalised index
  entry) and `Listing` (the JSON shape served by `GET /account/apps/index`).
  `IndexApp` has only `AppID`, `Name`, `Tagline`, `Description`, `Categories`,
  `Version` (display string), `PackageURL`, `IconURL`. `Listing` has
  `LatestVersion` (the display string) and `InstalledVersion` (a decimal
  `packages.appVersion`, filled by `internal/server/main/market.go`).
- `parseSandstormIndex` reads the legacy `sandstorm-market` document. It uses
  `packageId` only to build `<origin>/packages/<packageId>` and ignores
  `versionNumber` (see `sandstormIndexDoc` and the `M11-01` notes).
- `internal/server/main/market.go` has `serveAppIndex` and
  `installedAppVersions`, which returns only the highest `packages.appVersion`
  per `appId` among packages visible to the account (`tx.AccountPackages`,
  which includes global rows and the account's own rows).
- `internal/browser/main/market.go` has `MarketEntry` and
  `viewMarketInstallButton`: any entry with a non-empty `InstalledVersion`
  shows **Update**, and clicking it always re-fetches and reinstalls the
  package. The comment there explains that `latestVersion` and
  `installedVersion` were not comparable.

Two facts make detection possible without downloading the SPK again:

- The legacy market's `packageId` is the same identifier Tempest derives from
  the package hash: `spk.PackageHash.ID()` returns the first 128 bits of the
  SPK hash, hex-encoded (`pkg/exp/spk/unpack.go:32-39`; its doc comment says it
  is used "as part of the package's URL in the app market"). The installed
  package ID is `packages.id` (`types.ID[database.Package]`).
- The legacy market's `versionNumber` is the package's numeric
  `manifest.appVersion`: Sandstorm's own updater compares
  `app.versionNumber > oldApp.versionNumber`
  (`sandstorm_code/shell/imports/sandstorm-db/db.js:2147`), and its install
  code compares `manifest.appVersion < appIndexData.versionNumber`
  (`sandstorm_code/shell/imports/server/demo-server.js:178-182`).
- `appVersion` 0 is a valid version (the test app uses it), so an absent
  numeric version must be distinguishable from zero. Use a pointer, not 0 as
  "unknown".

The signed index format has neither field yet; `M11-02c` adds optional signed
fields. This step only parses the legacy fields and surfaces metadata so the
shell can stop offering **Update** when the installed package is already
current. Server-side refusal/reinstall handling is `M11-02b`.

Relevant tests and helpers:

- `internal/server/market/market_test.go`: `testSettings`, `signedIndex`,
  `legacyMarketApp`, `legacyMarketBody`, `TestSandstormMarketIndexNormalized`,
  `TestIndexSignatureVerified`.
- `internal/server/main/market_test.go`: `signedAppIndexEntry`,
  `signedAppIndex`, `marketUser`, `jsonPostRequest`, `newTestServer`,
  `openTestDB`, `testManifest`, `TestAppIndexSandstormMarketListing`,
  `TestMarketMarksInstalledVersion`.
- `internal/browser/main/shell_pure_test.go` (wasm-only build tag, run with
  `./scripts/run-wasm-tests.sh`): `TestMarketCategories`,
  `TestFilterMarketEntries`, `TestMarketAllowsConcurrentInstalls`.
- `internal/browser/intl/locales/en.json` and `doc/develop/i18n.md`: new shell
  strings must be catalog keys, and `go generate ./internal/browser/intl/...`
  plus the catalog check gate run in `scripts/ci-lint.sh`.

## Goal

The legacy Market listing carries the index entry's package ID and numeric
version, and the server marks an installed entry as up to date when the
visible installed package matches that package ID or has an equal-or-higher
`appVersion`. The Market UI shows an up-to-date status instead of **Update**
for those entries. Signed-index entries without the metadata keep the existing
"installed -> Update" behaviour. `M11-02b` adds the server-side install guards
and an explicit Reinstall override.

## Requirements

R1. Parse legacy metadata in `internal/server/market/market.go`:

   - Keep the validated legacy `packageId` on the parsed `IndexApp`
     (`PackageID`), in addition to deriving `PackageURL` from it.
   - Parse legacy `versionNumber` when present into a `*uint32` on `IndexApp`.
     A missing `versionNumber` leaves it nil (not zero). A negative number,
     non-integer, or value outside `uint32` must reject the document with a
     clear `parsing app index` error (same fail-closed treatment as invalid
     `packageId`/`imageId`); do not silently ignore a malformed value.
   - Validate `packageId` with the existing `legacyID(packageId, false)` helper
     (do not add a second path-character check).
   - Existing legacy tests/fixtures with `versionNumber: 1359` must still parse.

R2. Extend the normalised structs:

   ```go
   // in internal/server/market/market.go
   type IndexApp struct {
       // existing fields...
       PackageID  string  `json:"packageId,omitempty"`
       AppVersion *uint32 `json:"appVersion,omitempty"` // legacy versionNumber; signed optional in M11-02c
   }

   type Listing struct {
       // existing fields...
       PackageID       string  `json:"packageId,omitempty"`
       LatestAppVersion *uint32 `json:"latestAppVersion,omitempty"`
       UpToDate        bool    `json:"upToDate,omitempty"`
   }
   ```

   `BuildListing` copies `IndexApp.PackageID` and `IndexApp.AppVersion` into
   the listing (`LatestAppVersion`). Use `omitempty` on the pointer so a
   zero `appVersion` is still emitted when present (a non-nil pointer to 0 is
   not omitted). A nil pointer means "metadata unavailable".

R3. Compute `UpToDate` server-side in
   `internal/server/main/market.go`'s `serveAppIndex`. Replace or extend
   `installedAppVersions` with a helper that returns, per `appId`, both the
   highest installed `appVersion` and the set of visible installed package IDs
   (read `tx.AccountPackages(accountID)`; it already includes global rows and
   the account's own rows). Keep `InstalledVersion` as the decimal highest
   `appVersion` string, unchanged for existing clients. Set `UpToDate` true
   for an installed entry when **either**:

   - `entry.PackageID != ""` and that package ID is in the account's visible
     installed package IDs, or
   - `entry.AppVersion != nil` and the highest visible installed `appVersion`
     for that `appId` is `>= *entry.AppVersion`.

   If neither metadata field is present, leave `UpToDate` false (unknown ->
   existing Update behaviour). If the app is not installed, leave it false.
   Keep the comparison in one small host-testable helper in the server package
   (e.g. `marketEntryUpToDate(entry market.IndexApp, installed installedAppInfo) bool`)
   so listing and the later install guard in `M11-02b` share the same rule.

R4. Update the shell in `internal/browser/main/market.go`:

   - Add `PackageID`, `LatestAppVersion *uint32`, and `UpToDate bool` to
     `MarketEntry` with matching JSON tags (`packageId`,
     `latestAppVersion`, `upToDate`).
   - In `viewMarketInstallButton`, keep the existing **Installing...**
     disabled state for `m.Market.Installing[entry.AppID]` (multiple installs
     may already be in flight; do not regress `TestMarketAllowsConcurrentInstalls`).
   - If `entry.UpToDate` is true, render a disabled status/label
     `market.up_to_date` ("Up to date") instead of an active **Update**
     button. Do not send `MarketInstall` for it.
   - Otherwise preserve current labels: installed -> `market.update`, not
     installed -> `market.install`.
   - Put the action decision in a pure helper (e.g.
     `func marketInstallAction(entry MarketEntry, installing bool) string`
     returning constants for installing/up-to-date/update/install) so
     `shell_pure_test.go` can test it without constructing a DOM.
   - Add the new catalog key(s) to `internal/browser/intl/locales/en.json`,
     run `go generate ./internal/browser/intl/...`, and keep `TestNoHardcodedStringsInShell`
     and `intlgen -check` green.

R5. Preserve the signed-index contract in this step: signed documents without
   `packageId`/`appVersion` must still parse and list exactly as before, with
   `LatestAppVersion` omitted/nil and `UpToDate` false. Do not change the
   signed signature verification or require new fields in this step (that is
   `M11-02c`). Do not change the legacy integrity checks, cache/mirror logic,
   icon handling, or install-by-URL routes in this step.

R6. Document the new listing fields in `doc/develop/api-compat.md`'s Market
   bullet (or the closest existing Market section) and update the
   `M6-01b`/`M11-01` notes/index only in the step's documentation commit per
   the plan conventions. No operator setting is added, so `doc/configure.md`
   needs no new row.

## Design

- `IndexApp` as the single normalised internal shape; both parsers fill
  the same fields. Legacy fills `PackageID` and `AppVersion`; this step leaves
  signed-index handling otherwise unchanged (`M11-02c` makes signed
  `packageId`/`appVersion` validation and documentation official).
- `BuildListing` remains a pure conversion with no database access. The
  server's `serveAppIndex` is the only place that knows installed packages and
  sets `InstalledVersion` and `UpToDate`.
- The up-to-date rule is an OR: exact package identity (same bytes/package
  ID) OR numeric version at least as high as the market's `appVersion`. A
  package ID match is meaningful even when the index has no numeric version;
  a numeric match is meaningful when the index has no package ID. Unknown
  metadata falls back to offering Update, never to hiding an update.
- `UpToDate` is presentation metadata and a pre-check hint. It is not an
  authorization decision; `M11-02b` enforces the same rule on the server and
  adds an explicit force/reinstall override.

## Steps

1. Edit `internal/server/market/market.go`:
   - Add `PackageID`/`AppVersion` to `IndexApp` and
     `PackageID`/`LatestAppVersion`/`UpToDate` to `Listing`.
   - Extend `sandstormIndexDoc` with `versionNumber` (use a JSON type that
     can distinguish absent from invalid, e.g. `json.RawMessage` or `*int64`,
     then validate the range and convert to `*uint32`). Set `PackageID` from
     the already-validated `packageID`.
   - Extend `BuildListing` to copy the metadata.
2. Edit `internal/server/main/market.go`:
   - Replace/augment `installedAppVersions` with the package-ID + max-version
     summary; set `UpToDate` in `serveAppIndex` via the shared helper.
   - Keep `installedAppVersions`'s visibility semantics (`tx.AccountPackages`).
3. Edit `internal/browser/main/market.go` and
   `internal/browser/intl/locales/en.json`: add fields, pure action helper,
   up-to-date rendering, and catalog key. Run the intl generator.
4. Add tests in `internal/server/market/market_test.go`,
   `internal/server/main/market_test.go`, and
   `internal/browser/main/shell_pure_test.go`.
5. Update `doc/develop/api-compat.md` (and any other operator doc that
   enumerates the Market listing fields) with the new optional fields.
6. Run the Definition of done commands.

## Tests

- `internal/server/market`:
  - Extend `TestSandstormMarketIndexNormalized` (or add a sibling) to assert
    `PackageID == "pkg1"` and `AppVersion != nil && *AppVersion == 1359`;
    assert a legacy entry with no `versionNumber` yields nil `AppVersion`.
  - `TestSandstormMarketRejectsBadVersionNumber`: negative, non-integer
    (string/float), and overflow values reject the whole document; missing
    stays accepted.
  - `TestBuildListingCarriesMarketMetadata`: copies `PackageID` and
    `LatestAppVersion` (including non-nil pointer to 0), leaves nil when
    absent.
- `internal/server/main`:
  - Extend `TestAppIndexSandstormMarketListing` to assert `PackageID` and
    `LatestAppVersion` are present and `UpToDate` is false for the existing
    installed-version-7 fixture vs `versionNumber: 1359`.
  - `TestAppIndexMarksUpToDateEntry`: seed a package with `appId`/`appVersion`
    matching the legacy entry (via `AddPackage` + `ReadyPackage`) and assert
    `UpToDate` true; test each of the two OR branches separately (same
    package ID, and higher/equal numeric version), plus the not-installed and
    signed-without-metadata cases (false).
  - Keep `TestMarketMarksInstalledVersion` green (signed listing still reports
    installed version, now without up-to-date metadata).
- `internal/browser/main` (`./scripts/run-wasm-tests.sh`):
  - `TestMarketUpToDateAction` over `marketInstallAction`: installing ->
    "Installing...", up-to-date -> no update action, installed+not-up-to-date
    -> Update, not installed -> Install. Ensure `TestMarketAllowsConcurrentInstalls`
    still compiles and passes after the `MarketEntry`/payload change.

## Legacy import parity

No database schema or importer change: `packageId` and `versionNumber` are
read from the index document, and the listing gains JSON fields only.
`internal/server/database/legacy/import.go` and the `M7-05a` parity table are
unchanged.

## Definition of done

- `make build` passes (this also type-checks the wasm shell).
- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-wasm-tests.sh -count=1` passes (requires Node with `??=`
  support; if the shell's default `node` is too old, put a newer Node first on
  `PATH` for this command).
- `go generate ./internal/browser/intl/...` then
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `./scripts/doc-check.sh` passes.
- `git diff --check` is clean.
- Manual check (or code-reading note if no browser is available): legacy
  Market listing for an installed up-to-date app shows **Up to date**, an
  older installed app shows **Update**, and a signed index without metadata
  still shows the old behaviour.

## Pitfalls

- Do not use `uint32` 0 as "version absent": `appVersion = 0` is real. Use
  `*uint32` and preserve nil through JSON (`omitempty` on a pointer only omits
  nil).
- Do not compare `LatestVersion` (human string such as
  `13.59~2026-12-15`) with `InstalledVersion` (decimal `appVersion`). Compare
  the new numeric `LatestAppVersion` and/or package IDs.
- `installedAppVersions` uses `tx.AccountPackages`, which includes global and
  own packages. Do not switch to `PackagesByAppId` (it includes other users'
  private packages) or to only owned packages; both would make visibility and
  up-to-date markers wrong.
- Legacy `versionNumber` arrives as a JSON number; unmarshalling directly into
  `*uint32` rejects some bad values with a generic JSON error. Validate range
  and non-integer/negative values clearly and reject the whole document
  rather than silently dropping a bad entry.
- `MarketEntry` is a plain-Go copy with JSON tags; adding fields means the
  shell's request/response tests still compile and the new fields survive
  `json.Unmarshal`.
- The shell is `GOOS=js`-only: `./scripts/run-tests.sh` does not run
  `internal/browser/main` tests; use `./scripts/run-wasm-tests.sh`, and keep
  `make build` as the whole-tree wasm type-check.
- New UI labels must be catalog keys (add to `en.json`, regenerate, and do not
  allowlist user-visible text in `string-allowlist.txt`).
- `M11-02b` will rely on the OR rule and metadata fields added here; do not
  change their names/shape without updating that step.

## Implementation notes

Implemented in `internal/server/market/market.go`,
`internal/server/main/market.go` and `internal/browser/main/market.go`.

- Legacy parsing: `parseSandstormIndex` validates `packageId` with the existing
  `legacyID` helper, keeps it on `IndexApp.PackageID`, and decodes
  `versionNumber` as `*int64` (so an absent value stays nil and 0 is
  preserved). Negative, non-integer (string or fractional, including `1359.0`),
  int64-overflow and `uint32`-overflow values reject the whole document with a
  `parsing app index` error. `IndexApp` gains `PackageID`/`AppVersion *uint32`
  and `Listing` gains `PackageID`/`LatestAppVersion`/`UpToDate`;
  `BuildListing` copies the metadata without touching `UpToDate`.
- Server rule: `serveAppIndex` uses the new `installedApps` summary per appId
  (highest visible `appVersion` plus the visible package ID set, still from
  `tx.AccountPackages`). `marketEntryUpToDate(entry market.IndexApp, installed
  installedAppInfo) bool` is the single OR rule (package ID in the visible set
  OR installed max version >= `*entry.AppVersion`). Deviation: the
  `installedAppInfo` struct also carries an `Installed` bool (not in the
  brief's sketch) so a zero-valued/not-installed summary cannot satisfy the
  numeric branch when the index version is 0; tests cover the zero-version
  and not-installed cases.
- Signed index: `parseIndex` still verifies the signature and requires no new
  fields; a signed document with `packageId`/`appVersion` now populates the
  shared `IndexApp` fields through `json.Unmarshal` (unvalidated until
  `M11-02c`), while documents without them list with nil/omitted metadata and
  `UpToDate` false (`TestMarketMarksInstalledVersion` asserts this).
- Shell: `MarketEntry` mirrors the three new JSON fields. `marketInstallAction`
  returns a typed `marketAction` enum (installing / up-to-date / update /
  install) so no new non-UI string literals trip
  `TestNoHardcodedStringsInShell`; the up-to-date case renders a disabled
  `market-install` button with the new catalog key `market.up_to_date`
  ("Up to date") and never sends `MarketInstall`. `en.json` gained the key and
  was normalized with `go generate ./internal/browser/intl/...`. The
  Installing... precedence and concurrent-install tracking are unchanged.
- Refactor (pre-existing gate failure): `internal/browser/main/view_apps.go`
  selected `apps.installed_version(s)` through a `versionKey` variable, which
  `intlgen -check` reported as unused on HEAD because its AST extractor only
  matches literal arguments to `t(...)`. The two branches now call `t()` with
  the literal keys; the rendered output is unchanged. `go generate`,
  `intlgen -root . -check` and the toml gate pass.
- Documentation: `doc/develop/api-compat.md`'s Market bullet documents the new
  optional listing fields and `upToDate`. No operator setting or database
  schema change, so the legacy importer and `M7-05a` parity table are
  unchanged. No capnp ordinal was consumed.
- Tests: `internal/server/market`: extended
  `TestSandstormMarketIndexNormalized`, added
  `TestSandstormMarketOptionalVersionNumber`,
  `TestSandstormMarketRejectsBadVersionNumber`,
  `TestBuildListingCarriesMarketMetadata`; `internal/server/main`: extended
  `TestAppIndexSandstormMarketListing` and `TestMarketMarksInstalledVersion`,
  added `TestAppIndexMarksUpToDateEntry` (package-ID branch, equal/higher/lower
  numeric versions, zero version, not installed, private owner visibility);
  `internal/browser/main`: `TestMarketUpToDateAction` (action table plus JSON
  round-trip of the new fields). RED proven by eight compiling mutations
  (version-number range guard, PackageID and AppVersion assignment,
  BuildListing PackageID copy, both up-to-date OR branches, the
  `serveAppIndex` UpToDate assignment, and the shell up-to-date action).
- Verification: `make build`, `./scripts/run-wasm-tests.sh -count=1`,
  `intlgen -check`, `./scripts/doc-check.sh` and `git diff --check` pass.
  `./scripts/run-tests.sh -count=1` passes except the pre-existing
  `cmd/tempest` `TestBackupAndRestoreCommands`/`TestBackupRestoreUsage`
  failures (this host has the `tempest` systemd unit active, same as the
  M11-01 baseline) and the documented intermittent
  `TestConnectProxiesBytes` TempDir-cleanup flake, which passed standalone and
  on the final full run. The manual browser check was not run (no browser or
  installed launcher); the Market rendering path was verified by reading the
  wasm shell code and the pure action helper is tested. `M11-02b` has since
  been implemented; `M11-02c` is the next step in plan order.
