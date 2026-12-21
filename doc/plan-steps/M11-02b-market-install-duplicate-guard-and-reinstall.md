# M11-02b - Server-side duplicate-install guard and explicit reinstall

Milestone: M11 - Sandstorm app market compatibility
Plan item: M11.2b (follow-up to M11-02a; added 2026-12-18)
Depends on: M11-02a, M6-01b
Blocks: M11-02c
Size: 2-3 days
Status: implemented

## Context

Read this section before touching code; it describes the tree after `M11-02a`
(and as of commit `70426c1` for everything else). The repository is
`/home/mswierczek/Documents/projects/tempest`.

`M11-02a` adds to `GET /account/apps/index`:

- `market.Listing.PackageID` and `LatestAppVersion *uint32` (from the legacy
  index's `packageId` and `versionNumber`; signed entries may carry them after
  `M11-02c`).
- `market.Listing.UpToDate bool`, computed by the server from the caller's
  visible installed packages with the rule: installed AND (`PackageID` is
  among the caller's visible installed package IDs OR the highest visible
  installed `appVersion` for the app is `>= *LatestAppVersion`). Missing
  metadata leaves it false.

The Market shell now renders an up-to-date status and does not send an
install for those entries. That is UI only: the install routes still fetch
and reinstall unconditionally.

Existing install code (`internal/server/main/`):

- `market.go`:
  - `installURLRequest {URL string; Global bool}`;
  - `installURLResponse {PackageID, AppID string; AppVersion uint32; Global bool}`;
  - `POST /account/apps/install-url` (`handleAccountInstallURL`) and the
    admin form `POST /admin/apps/install-url` (`handleAdminInstallURL`, CSRF,
    always `global=true`, writes an `app.install` audit row, redirects to
    `/admin/apps`) both call
    `installFromURL(ctx, sess, accountID, rawURL, global)`;
  - `installFromURL` validates role/global role, calls `fetchInstallPackage`
    (HTTPS-only, 200 MiB streamed to temp, 3-redirect limit), opens the temp
    file, and feeds it to `startInstallStream(us, nil, f, global)`;
  - it builds the response from `stream.pkg`/`stream.pkgID` and releases the
    package controller.
- `install-app.go`:
  - `installStream` holds `global`, `ready`, `installErr`, `pkgID`, `pkg`;
  - `startInstallStream(userSession, bs, r, global)` runs `install(ctx, r)`
    in a goroutine; `install` calls `spk.Unpack`, `checkApiVersion`, opens a
    DB tx, resolves the account from the credential, checks admin for
    global, calls `AddPackage`, moves `meta.Dir` into `packagesDir/<id>` if
    absent, then `ReadyPackage`;
  - `newInstallStream(userSession, global)` is the capnp upload path used by
    `external-api.go`'s `InstallPackage` RPC (Apps page `.spk` upload);
  - `InstallPackageFile` (offline CLI `tempest install-package`, `M5-07`) is a
    separate path and is intentionally left unchanged (an explicit local
    operator action).
- `AddPackage` (`internal/server/database/queries_packages.go`) is already
  idempotent by package ID (content hash) but still runs after the entire
  package was fetched, unpacked and verified.

Existing tests that constrain the change:

- `install_e2e_test.go`: `TestInstallPackageTwice` installs the same
  `testAppSPK` twice through `startInstallStream` and expects the same package
  ID, `ready == true`, and exactly one row; `TestInstallStreamCleansUpOnError`
  expects no `unpack-spk-*` temp directory left behind.
- `market_test.go`: `TestInstallByURLVerifiesPackageSignature` (valid `.spk`
  then a tampered one), `TestInstallByURLRoleChecks`,
  `TestInstallByURLSizeLimit`, `TestInstallByURLRedirectLimit`,
  `TestInstallByURLRejectsHTTP`, `TestInstallByURLNoCredentials`,
  `TestAdminInstallByURLForm`.
- `market_test.go` helpers: `jsonPostRequest`, `marketUser`,
  `marketPackages`, `testAppSPK`, `useTestTLSInstallTransport`,
  `overrideDataDirs`, `testManifest`, `newTestServer`, `openTestDB`.
- Shell tests: `internal/browser/main/shell_pure_test.go`
  (`TestMarketAllowsConcurrentInstalls`) and `./scripts/run-wasm-tests.sh`.

## Goal

A Market install/update request for an app that is already installed at the
same package or version does not download or reinstall the package: the
server detects it from the verified index entry before fetching when metadata
is available, and authoritatively from the unpacked package ID as a fallback.
An explicit Reinstall control (and the admin install-by-URL form) bypasses the
guard. Existing role checks, signature verification, API-version checks,
cleanup, audit rows, and install-by-URL limits are unchanged.

## Requirements

R1. Shared installed-package lookup on the server. Factor the package-summary
   computation from `serveAppIndex` (`internal/server/main/market.go`) into a
   helper that returns per `appId`: highest installed `appVersion`, the set of
   installed package IDs, and (for response construction) the package ID that
   supplied the highest version. It must accept the visibility scope:

   - private install/listing scope: global rows plus the caller's own rows
     (`tx.AccountPackages(accountID)`), existing behaviour;
   - global install scope: only global rows (`ownerAccountId IS NULL`). Add a
     small `Tx.GlobalPackages()` query in
     `internal/server/database/queries_packages.go` (or an equivalent
     transaction-scoped query) rather than passing `AccountPackages("")` and
     relying on `""` not matching a real account. Add a database-level test
     for the new query if added.

   Reuse the `marketEntryUpToDate` rule from `M11-02a` (package ID in the
   visible set OR installed max `appVersion >= *entry.AppVersion`) for both
   the listing and pre-download checks. Do not duplicate the comparison.

R2. Extend the account install request/response wire shape in
   `internal/server/main/market.go` (`installURLRequest` /
   `installURLResponse`):

   ```go
   type installURLRequest struct {
       URL    string `json:"url"`
       Global bool   `json:"global"`
       AppID  string `json:"appId,omitempty"`
       Force  bool   `json:"force,omitempty"`
   }

   type installURLResponse struct {
       PackageID  string `json:"packageId"`
       AppID      string `json:"appId"`
       AppVersion uint32 `json:"appVersion"`
       Global     bool   `json:"global"`
       Unchanged  bool   `json:"unchanged,omitempty"`
   }
   ```

   Existing clients that send only `url`/`global` must keep working (no
   `AppID` -> skip the pre-download index check; `Force` false -> the
   post-unpack guard still applies).

R3. Pre-download guard in `installFromURL` / `handleAccountInstallURL`:

   - Pass `body.AppID` and `body.Force` through `installFromURL`
     (extend the signature; the admin route passes `appID=""`, `force=true`).
   - When `!force && appID != ""`, read the current index through
     `s.market.Index(ctx)`. If the index is available and contains an entry
     with `entry.AppID == appID` **and** `entry.PackageURL == rawURL` (exact
     match, so a client cannot claim an index app while pointing at a
     different URL), compare the caller's installed summary for the requested
     scope (R1: global scope when `global`, else the caller's visible scope)
     using the `M11-02a` rule. If up-to-date, return HTTP 200 with
     `Unchanged: true` and the installed package's ID/appId/appVersion (do
     not call `fetchInstallPackage`).
   - If the index is unavailable, not configured, offline, or has no matching
     entry/URL, fall through to the normal download path; the post-unpack
     guard (R4) is authoritative. An index lookup error must not turn a valid
     explicit URL install into a failure.
   - `force=true` skips both the pre-download and post-unpack guards and always
     performs the fetch/install (the explicit Reinstall path).

R4. Authoritative post-unpack guard in `install-app.go`:

   - Thread a `force bool` through `startInstallStream(userSession, bs, r, global, force)`
     and `installStream.force`; add `installStream.unchanged bool`. Update
     every caller: `installFromURL` passes the request's force;
     `newInstallStream` passes `false` (existing Apps-page `.spk` upload
     stays non-forced); update the direct calls in
     `internal/server/main/install_e2e_test.go` to pass `false`. Leave
     `InstallPackageFile` (CLI) unchanged.
   - In `install()`, after `spk.Unpack` and `checkApiVersion` have succeeded
     and while the existing transaction has resolved the credential account
     and global-role check, check for the unpacked package ID
     `types.ID[external.Package](meta.Hash.ID())` among the installed
     packages for the requested scope (R1) **before any `AddPackage`,
     `ReadyPackage`, or filesystem rename**. Consider only ready rows. If
     `!force` and the exact package ID is already visible in that scope:
     - set `stream.unchanged = true` and `stream.pkgID = id`;
     - load the existing package row and construct `stream.pkg` with the same
       capability/manifest setup as the normal success path (extract a small
       helper for this if needed so `GetPackage` still returns a valid
       `external.Package`);
     - skip `AddPackage`/`ReadyPackage`/rename and let the existing deferred
       cleanup remove the fresh unpacked directory (`unpackedDir` is already
       set, matching `TestInstallStreamCleansUpOnError`);
     - return successfully so the RPC path reports the same ID and
       `TestInstallPackageTwice` still passes.
   - Do not use version-number comparison for arbitrary uploads/URLs in the
     post-unpack guard: exact package ID is the authoritative content test.
     Version-based detection belongs to the index metadata pre-check (R3) and
     listing. A different package with the same `appVersion` is still a
     different package unless an index metadata rule explicitly suppressed it.
   - `installFromURL` must copy `stream.unchanged` into
     `installURLResponse.Unchanged` and release the controller as today.
     The admin `/admin/apps/install-url` form passes `force=true`, so an admin
     can explicitly reinstall a package by URL; its audit row and 303
     redirect are unchanged.

R5. Shell changes in `internal/browser/main/market.go`:

   - Add `Force bool` to `MarketInstall`; include `"appId": msg.AppID` and
     `"force": msg.Force` in the JSON body posted to
     `/account/apps/install-url`.
   - `MarketInstall` for a normal Install/Update sends `Force: false`.
   - For an up-to-date entry (`entry.UpToDate`), replace the disabled-only
     status from `M11-02a` with the status plus an explicit **Reinstall**
     button (`market.reinstall`) that sends `MarketInstall` with
     `Force: true`. Keep the concurrency rules from
     `TestMarketAllowsConcurrentInstalls`: per-app in-flight tracking,
     duplicate clicks ignored, other apps unaffected.
   - Add any new catalog key to `internal/browser/intl/locales/en.json`, run
     `go generate ./internal/browser/intl/...`, and keep the intl gates
     green. `Unchanged: true` is a normal success: clear the in-flight marker
     and reload packages/market as today (the server already returns 200).

R6. Documentation: update `doc/develop/api-compat.md` (install-by-URL request
   `url`/`global`/`appId`/`force`, response `unchanged`) and
   `doc/plan-steps/M6-01b` / `00-index.md` only in the step's doc commit per
   plan conventions. No operator setting/schema change is required.

## Design

- **Layer 1 (pre-download)** is an optimization that avoids downloading a
  100+ MiB SPK when the verified index already says the visible package is
  current. It relies only on the server's verified/cached index and the
  installed DB rows; the client's `appId` is only a lookup key and is checked
  against both the index entry and the exact `PackageURL`.
- **Layer 2 (post-unpack)** is the authoritative fallback for signed indexes
  without metadata, explicit arbitrary URLs, and stale/missing index data. It
  still downloads and verifies the SPK (signature and API version remain
  mandatory), then stops before changing the database or package files when
  the exact package ID is already installed in scope.
- **Scope matters**: a global install checks global packages only (a private
  copy belonging to the admin does not make the app available to every user);
  a private install checks global + own packages. Use one shared summary
  helper with an explicit scope parameter to avoid divergence.
- **Explicit override**: `force=true` is only accepted through the
  authenticated account JSON route (no role escalation; the same user/admin
  role checks run first) and the CSRF-protected admin form. The shell exposes
  it as Reinstall on an up-to-date card. Installation from a URL is
  intentionally still an allowed reinstall path.

## Steps

1. `internal/server/database/queries_packages.go`: add a transaction-scoped
   global-package query (if needed by R1) and its test in
   `package_test.go`/`query_test.go`.
2. `internal/server/main/market.go`:
   - Add the shared installed-summary helper from `serveAppIndex` with scope
     support; reuse it in `serveAppIndex`.
   - Add `AppID`/`Force`/`Unchanged` fields and the pre-download guard in
     `installFromURL`; thread `appID`/`force` through both handlers (admin
     form passes `force=true`).
3. `internal/server/main/install-app.go`:
   - Add `force` to `installStream`/`startInstallStream`/`newInstallStream`
     and `unchanged` result; implement the post-unpack duplicate check and
     skip DB/filesystem mutation; factor package-construction helper if
     needed.
   - Update direct `startInstallStream` test callers.
4. `internal/browser/main/market.go` and `en.json`: add `Force` to
   `MarketInstall`, include `appId`/`force` in the request, render the
   Reinstall button for up-to-date entries, update pure helper/tests.
5. `internal/server/main/market_test.go` and
   `internal/browser/main/shell_pure_test.go`: add the tests below; update
   request assertions for existing tests if the JSON shape helper changes.
6. Update `doc/develop/api-compat.md` and run the Definition of done.

## Tests

- `internal/server/main`:
  - `TestInstallByURLSkipsUpToDateMarketPackage`: install a test package (or
    seed a ready package row/appId/appVersion matching a legacy index entry),
    configure a legacy index in `indexDir`/mirror, and POST
    `/account/apps/install-url` with `{"url": entry.PackageURL, "appId":
    entry.AppID}`. Use an `installURLTransport` that counts requests; assert
    HTTP 200, `Unchanged: true`, zero package HTTP requests, and the package
    row count/install time unchanged.
  - `TestInstallByURLForceReinstalls`: same setup with `Force: true`; assert
    the package is fetched (count 1), `Unchanged` false, and the install
    succeeds.
  - `TestInstallByURLPostUnpackGuard`: with no index metadata/appId, install
    `testAppSPK` once, then POST the same URL again with `Force: false`; assert
    HTTP 200, `Unchanged: true`, one ready row, and the old install time
    preserved; repeat with `Force: true` and assert `Unchanged` false.
  - `TestInstallByURLGuardScope`: seed a private package owned by alice (or a
    same-package global/private pair using `AddPackage`/`ReadyPackage`) and
    verify the R1 scope rule: private visible lookup sees global + own, global
    lookup sees only `ownerAccountId IS NULL`; use the helper directly and/or
    the pre-check response.
  - Keep `TestInstallByURLVerifiesPackageSignature`,
    `TestInstallByURLRoleChecks`, `TestInstallByURLSizeLimit`,
    `TestInstallByURLRedirectLimit`, `TestInstallByURLRejectsHTTP`,
    `TestInstallByURLNoCredentials`, `TestAdminInstallByURLForm`,
    `TestInstallPackageTwice` and `TestInstallStreamCleansUpOnError` green.
- `internal/browser/main` (`./scripts/run-wasm-tests.sh`):
  - Update `TestMarketAllowsConcurrentInstalls` for the new payload field.
  - Add `TestMarketInstallRequestIncludesAppIDAndForce` (or a pure payload
    helper test) asserting normal update uses `force:false` and Reinstall uses
    `force:true`.
  - Add/extend `TestMarketUpToDateAction` for the Reinstall action.

## Legacy import parity

No database schema/column change: the new lookup is a read-only query over
existing `packages` rows, and `AppID`/`Force`/`Unchanged` are HTTP wire fields.
`internal/server/database/legacy/import.go` and the `M7-05a` parity table are
unchanged.

## Definition of done

- `make build` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-wasm-tests.sh -count=1` passes (Node with `??=` support; put
  a newer Node first on `PATH` if the default one is too old).
- `go generate ./internal/browser/intl/...` then
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `./scripts/doc-check.sh` passes.
- `git diff --check` is clean.
- Prove the guards RED by temporarily disabling each (the pre-download check
  and the post-unpack check) in a compiling mutation and observing the named
  tests fail, then restore; keep backups in the same command as the restore.

## Pitfalls

- **Do not skip signature/API verification for an install.** The pre-download
  guard may skip fetching only when the verified/cached index entry matches
  the exact URL and says the package is current; every actual install still
  passes through `spk.Unpack` and `checkApiVersion`.
- **Do not trust `appId` or `force` as authorization.** `force` only bypasses
  the duplicate guard; role checks, JSON size limit, HTTPS/redirect/size
  checks and signature verification must run unchanged.
- **Exact URL match before pre-download skip.** If `entry.PackageURL !=
  rawURL`, fall through to the normal install; otherwise the guard can be
  fooled by a mismatched pair or a stale index.
- **Global vs private visibility.** `AccountPackages(accountID)` includes
  global rows and that account's private rows; passing `""` is a fragile
  trick because an empty owner is stored as SQL `NULL`. Add/use an explicit
  global-only query for `global=true` and test it.
- **`PackageByID` row includes unready rows.** Only treat a ready existing row
  as installed; an interrupted/failed row must still be repairable by the
  normal install path.
- **Response construction after an unchanged post-unpack guard.** The handler
  currently reads `stream.pkg`/`stream.pkgID`; build the capability from the
  existing DB row (or set equivalent fields) so `GetPackage` and
  `installURLResponse` work and the controller is released once, without a
  nil/invalid capnp struct.
- **Cleanup must still remove the fresh unpack directory** on the unchanged
  path; `install()` already defers removing `unpackedDir` and its parent.
- **Do not add version comparison to the post-unpack guard for arbitrary
  uploads.** Exact package ID is the content identity; adding
  `appVersion <= installed` would block a legitimately different package with
  the same version number and could break existing upload semantics.
- **Existing tests post requests without `appId`/`force`.** Their struct
  literals must still compile (`installURLRequest` field additions) and their
  first-install behaviour must remain unchanged.
- **The wasm shell does not run in `scripts/run-tests.sh`.** Re-run
  `./scripts/run-wasm-tests.sh` after changing `MarketEntry`/`MarketInstall`
  and JSON request construction; run `make build` for the full wasm
  type-check.

## Implementation notes

Implemented on branch `step/M11-02b-market-install-duplicate-guard-and-reinstall`.

- Database: `Tx.GlobalPackages()` (`internal/server/database/queries_packages.go:327-359`)
  is the explicit `ownerAccountId IS NULL` scope; `TestGlobalPackages` in
  `package_test.go` covers it.
- Server listing/guard: `internal/server/main/market.go` now has one shared
  `installedAppsScoped(accountID, global)` helper
  (`:120-156`) that returns `installedAppInfo{Installed, MaxVersion,
  HighestPackageID, PackageIDs}`; `serveAppIndex` (`:70-105`) and the new
  pre-download guard `upToDateInstallResponse` (`:437-481`) both use it, and
  `marketEntryUpToDate` (`:106-119`) stays the single up-to-date rule.
  `installURLRequest` gained `appId`/`force`, `installURLResponse` gained
  `unchanged`; `installFromURL` (`:344-436`) takes `appID, force` after
  `global` and checks the verified index only when `!force && appID != ""`,
  requiring both `entry.AppID == appID` and `entry.PackageURL == rawURL`.
  Index lookup/configure/offline errors fall through to the normal download
  path. `handleAccountInstallURL` passes the request's fields;
  `handleAdminInstallURL` passes `appID=""`, `force=true`.
- Post-unpack guard: `internal/server/main/install-app.go` added
  `installStream.force`/`unchanged`, `force` to `startInstallStream`
  (`:103-121`; `newInstallStream` passes `false`), and in `install`
  (`:123-238`) checks `PackageByID` for the unpacked ID before any
  `AddPackage`/`ReadyPackage`/rename. Only a `ready=true` row satisfying the
  requested scope counts (`packageVisibleInScope`, `:239-248`: global row for
  both scopes, own private row only for private scope); an unchanged result
  rolls the transaction back, sets `unchanged=true`, and builds the
  `external.Package` from the stored row via `packageCapnp` (`:249-265`),
  which the normal success path shares. Exact package ID only - no version
  comparison in this guard. `install_e2e_test.go`'s two direct
  `startInstallStream` calls pass `false`.
- Shell: `internal/browser/main/market.go` adds `MarketInstall.Force`, builds
  the request through the pure `marketInstallPayload` helper
  (`:183-190`) with `url`/`global`/`appId`/`force`, and renders the
  up-to-date card as a status plus a "Reinstall" button
  (`market.reinstall`, class `market-reinstall`) sending `Force: true`
  (`:455-496`). `en.json` gained `market.reinstall` (regenerated catalog).
  The new `appId`/`force` JSON keys and CSS classes are in
  `internal/browser/intl/string-allowlist.txt`.
- Tests added: `TestInstallByURLSkipsUpToDateMarketPackage`,
  `TestInstallByURLForceReinstalls`, `TestInstallByURLPostUnpackGuard`,
  `TestInstallByURLGuardScope`, `TestGlobalPackages`, and in the wasm shell
  `TestMarketInstallRequestIncludesAppIDAndForce` plus
  `TestMarketUpToDateAction`/`TestMarketAllowsConcurrentInstalls` payload
  assertions. RED proven with two compiling mutations: disabling the
  pre-download guard (`if false && !force && appID != ""`) failed
  `TestInstallByURLSkipsUpToDateMarketPackage`; disabling the post-unpack
  guard (`if false && !s.force`) failed `TestInstallByURLPostUnpackGuard`.
- Deviations: none functional. `upToDateInstallResponse` reports the
  highest-version installed package's ID/appVersion for the `unchanged`
  response (when the entry matched by package ID but a newer visible package
  exists, the response names the newest installed row rather than the index
  package ID). The admin form keeps its existing audit row/redirect. The
  pre-existing `cmd/tempest` backup test failures remain on this host at
  baseline (the `TestConnectProxiesBytes` TempDir flake has since been fixed);
  the
  wasm suite passes, but `./scripts/run-wasm-tests.sh` itself needs newer Go
  `-exec` quoting than this host's Go accepts (the same test command with
  unquoted `env -i ...` arguments passed both packages).
- Documentation: `doc/develop/api-compat.md` Market bullet documents the new
  install-by-URL request/response fields, both guards, and the Reinstall
  control. No schema change, so the legacy importer and `M7-05a` parity table
  are unchanged.
- Next free migration version remains 20; no capnp ordinals consumed.
- Verification: `make build`, `intlgen -check`, `./scripts/doc-check.sh`,
  `git diff --check` pass; `./scripts/run-tests.sh -count=1` passes except the
  three pre-existing failures above; wasm tests pass via the equivalent
  unquoted `go test -exec` invocation. `M11-02c` has since been implemented.
