# M6-01b - Market UI and install by URL

Status: implemented (merged to `main`; see Implementation notes)

Milestone: M6 - Advanced/optional platform
Plan item: M6.1 (part b of two; part a is `M6-01a`)
Depends on: M6-01a, M1-07, M1-08, M1-09, M1-10
Blocks: nothing
Size: 2-3 weeks

## Context

`M6-01a` fetches, verifies, caches, and serves the index. There is still no way
to install by URL and no browser UI; apps arrive only as uploaded `.spk` files.

What `M6-01a` provides (use these; do not re-derive the index format):

- Settings: `APP_INDEX_URL` (empty = disabled), `APP_INDEX_PUBLIC_KEY`
  (Ed25519, shown/edited normally in `/admin/settings`), and
  `APP_INDEX_MIRROR_DIR` (`<dir>/index.json` + `<dir>/icons/<appId>.png`).
- `internal/server/market.Service` in `server.market`:
  `Index(ctx)` (cached/mirror list), `Refresh(ctx)` (manual refresh; verifies
  before replacing the cache), `Icon(ctx, appID)`; errors `ErrOffline`,
  `ErrNotConfigured`, `ErrKeyNotConfigured`, `ErrNoIcon`.
- HTTP routes (all require a live user session, 401 otherwise):
  - `GET /account/apps/index` returns `{"apps":[...]}`; each entry is
    `{appId, name, tagline, description, categories, iconUrl, latestVersion,
    installedVersion?, packageUrl}`. `iconUrl` is the local proxy path
    `/account/apps/index/icon/{appId}` (never the index host);
    `latestVersion` is the index's `version` string; `installedVersion` is
    the caller's highest installed `appVersion` as a decimal string (omitted
    when not installed).
  - `GET /account/apps/index/icon/{appId}` returns the cached/proxied icon.
  - `POST /account/apps/index/refresh` refreshes and returns the same list
    shape on success; on failure it returns 502/503 JSON and the cached list
    still serves through `GET /account/apps/index`.
- The signed index document is the step Design shape
  (`apps[].{appId,name,tagline,description,categories,version,packageUrl,
  iconUrl}` plus a last inline `"signature"` member); every `packageUrl` must
  be `https`. In `OFFLINE_MODE` with no mirror the market returns
  `ErrOffline`; the install-by-URL routes below must refuse in that mode.

## Goal

An admin or user can install an app from a URL, and the shell has a Market tab
that lists apps with icons, categories, and search, marks installed versions,
and offers install/update.

## Requirements

R1. Install by URL: `POST /admin/apps/install-url` (admin) and
   `POST /account/apps/install-url` (user, own install) fetch the `.spk`, run it
   through the existing installer (signature verification is already there),
   and enforce: HTTPS only, max 200 MiB, redirect limit 3, no credentials in
   the URL.
R2. UI: a "Market" tab listing apps with icons, categories, search, and an
   install button; installed apps show "Installed vN" and "Update" (reuses
   `M1-08`).
R3. Per-user vs global install: reuse `M1-07`'s `global` flag; admins get a
   checkbox.
R4. The Market tab uses `M6-01a`'s normalised list and proxied icons; no direct
   fetches from the browser.
R5. Refresh button calls `M6-01a`'s manual refresh
   (`POST /account/apps/index/refresh`); a failed refresh shows the cached
   list with an error banner.
R6. Offline mode (`OFFLINE_MODE`, `M5-07`): the install-by-URL routes refuse
   and the shell hides/omits the URL-install control, leaving uploaded `.spk`
   files as the only install path. `M5-07` deferred this gate to this step
   because no URL install existed yet.

## Design

The install-by-URL handler is a thin wrapper: validate the URL (scheme, size,
redirects), stream to a temp file, then call `startInstallStream(userSession,
nil, tempFile, global)` (`M1-07` added the `global` argument). Do not duplicate
unpack/signature logic. The admin route passes `global=true`; the user route
passes `false`, or the value of the `global` checkbox for an admin.

## Steps

1. `internal/server/main/market.go`: the two install-by-URL routes.
2. `capnp/external.capnp`: install-by-URL/market methods for the shell.
3. Shell: Market tab, search/categories, install/update, global checkbox.
4. Tests.
5. `make build`.

## Tests

- `TestInstallByURLVerifiesPackageSignature`.
- `TestInstallByURLRejectsHTTP`.
- `TestInstallByURLSizeLimit`.
- `TestInstallByURLRedirectLimit`.
- `TestInstallByURLNoCredentials`.
- `TestMarketMarksInstalledVersion`.
- `TestMarketRefreshKeepsCacheOnFailure`.
- `TestOfflineModeHidesInstallByURL` (deferred from `M5-07`).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with a local signed index, browse and install an app from the Market
  tab and by URL; upgrade an installed app.

## Pitfalls

- The index signature authenticates the listing, not the package bytes; rely on
  `spk.Unpack` for the package signature.
- Do not buffer the `.spk` in memory; stream to a temp file and enforce the
  size limit while streaming.
- An install-by-URL failure must not leave a half-unpacked temp directory
  (`M0-05` fixed the cleanup path; reuse it).
- The Market tab must not show apps whose index entry fails verification.

## Implementation notes

Implemented on branch `step/M6-01b-market-ui-and-install-by-url` (commit
`M6-01b: Market tab and install-by-URL`), merged into `main`. The design
questions (Market update rule, shell transport, admin URL form) were put to
the user with `clarify`; the call timed out with no answer, so the recommended
options were taken (see deviations).

### Server: install by URL

`internal/server/main/market.go` adds the two HTTP routes and a shared
`installFromURL`:

- `POST /account/apps/install-url` is the shell's JSON endpoint. Request
  `{"url": "...", "global": false}`; success is 200 with
  `{"packageId", "appId", "appVersion", "global"}`. It requires a live session
  with the user role (`types.RoleUser`); `global=true` additionally requires
  `types.RoleAdmin`.
- `POST /admin/apps/install-url` is the server-rendered admin form (CSRF
  token, admin only), always installs globally, redirects to `/admin/apps` on
  success, and writes an `app.install` audit row (`auditActionAppInstall`,
  target = package id, detail = `appId=... version=... source=url`).

Both routes enforce R1 before downloading: the URL must parse, use `https`,
have a host, and carry no credentials (`u.User == nil`); every redirect hop is
checked the same way; at most 3 redirects are followed (the fourth is refused
with 400); the response body is streamed into a temp file under `tempDir`
with a 200 MiB limit (checked against `Content-Length` and while copying with
`io.LimitReader`), never buffered in memory. The downloaded file is passed to
`startInstallStream(us, nil, file, global)`, so `spk.Unpack` verifies the
package signature and API version, the global role check runs again on the
async path, and the existing cleanup removes any unpack directory; the temp
`.spk` is removed by the handler's cleanup regardless of outcome. Fetch
failures are 502, URL/validation/package failures are 400, oversize is 413,
role/offline refusals are 403.

`OFFLINE_MODE` is checked live (`s.offlineModeEnabled()`) in both handlers and
in `installFromURL`; both routes answer 403 and the `/admin/apps` template
omits the form and shows an offline notice instead.

### Cap'n Proto and the shell

`capnp/external.capnp` appends `Sessions.offlineMode @7 :Bool` (ordinals
`@0-@7` are now taken; the next free `Sessions` field is `@8`). `GetSessions`
sets it from `offlineModeEnabled()`. No other capnp method was added: the
shell calls M6-01a's existing JSON routes and the new install-by-URL route with
`fetch()` (the same pattern as profile/sessions).

`internal/browser/main/market.go` adds the Market tab (`#/market`,
`FocusMarket`): it fetches `GET /account/apps/index`, renders the normalised
entries with the local proxied icon URL (never the index host), supports
text search over name/tagline/description/categories/appId and a category
selector, shows `Installed v<installedVersion>`, and offers Install (not
installed) or Update (installed) plus the admin "Install for everyone"
checkbox (reusing `InstallGlobal`). Refresh posts to
`/account/apps/index/refresh`; a failure keeps the cached list and shows an
error banner. Installs post `{"url", "global"}` to
`/account/apps/install-url`; on success the shell re-runs `ListPackages`
(`ReloadPackages`) and reloads the market list. In offline mode the Market
page hides the install/update buttons and global checkbox and explains that
uploading an `.spk` on the Apps page is the install path; the admin page also
hides its URL form. A market card's `Update` re-fetches the index's
`packageUrl` through the same idempotent install path; M1-08's existing
grain-level Update controls then move grains to the newly installed package.

The Market tab allows multiple installs to run simultaneously: `MarketState.Installing` is a set of in-flight appIds, so starting an install for one app does not block or hide the Install/Update buttons on the others. Only the card for an app whose install is still running is disabled ("Installing..."); duplicate clicks on the same app are ignored until its request completes. Covered by the wasm test `TestMarketAllowsConcurrentInstalls`.

Refactors made to support the shell work: `fetchProfileEndpoint` was renamed
to the generic `fetchJSONEndpoint` (shared by profile and market), and
`LoginSessionResult`'s ListPackages setup was extracted into
`listPackagesCommand` so `ReloadPackages` can re-run it.

### Deviations

1. **Shell transport (Steps item 2).** The step's Steps said to add capnp
   install-by-URL/market methods; R1 and the M6-01a context name HTTP JSON
   routes, and the shell already uses `fetch()` for profile/session JSON. The
   shell therefore uses the HTTP routes, and the only capnp change is
   `Sessions.offlineMode @7` (needed for R6's hidden control). The market list
   and icon URLs are exactly M6-01a's normalized response; the browser makes no
   direct index-host or package-URL requests.
2. **Market "Update" rule (user choice timed out).** The index's
   `latestVersion` is a human string while `installedVersion` is the decimal
   package `appVersion`, so they cannot be compared. An installed entry with a
   `packageUrl` always shows Update; clicking re-installs the index package
   (idempotent when unchanged), and M1-08's grain-level Update migrates grains.
3. **Admin install form (user choice timed out).** In addition to the R1
   admin route, `/admin/apps` renders a CSRF-protected URL-install form that
   installs globally and audits `app.install`; the JSON account route serves
   the shell and non-admin users.
4. **Account route JSON shape and status.** R1 did not specify the request or
   response body; the shell's `{"url","global"}` request and
   `{"packageId","appId","appVersion","global"}` 200 response were chosen. The
   route is same-origin cookie authenticated with no separate CSRF nonce, like
   the existing JSON profile/session POSTs.
5. **Redirect rule detail.** The 3-redirect limit is enforced together with
   HTTPS-only and no-credentials checks on every hop (a redirect to HTTP or to
   a credentialed URL is refused).
6. **Offline refusal status.** Both install-by-URL routes return 403 in
   offline mode (the app-index GET keeps M6-01a's 503). The shell hides the
   controls from `Sessions.offlineMode`; server-side refusal remains the
   enforcement point.

### Legacy import parity

No database table or column changed: `Sessions.offlineMode` is a capnp session
field, not SQLite, and the new routes only reuse the existing package tables.
`internal/server/database/legacy/import.go` and the M7-05a parity table are
unchanged.

### Tests and verification

Added in `internal/server/main/market_test.go` (all named tests from the step
plus role/admin coverage):

- `TestInstallByURLVerifiesPackageSignature` (valid signed `.spk` installs
  privately; a package whose archive no longer matches its signature is
  rejected with `package verification failed` and adds no row; helper
  re-encodes the capnp messages so xz still decodes and only the
  signature/hash check can reject it)
- `TestInstallByURLRejectsHTTP`, `TestInstallByURLSizeLimit`,
  `TestInstallByURLRedirectLimit` (4 redirects refused, 3 followed through to
  the upstream 404), `TestInstallByURLNoCredentials`,
  `TestInstallByURLRoleChecks` (visitor refused, non-admin global refused,
  non-admin admin form refused)
- `TestMarketMarksInstalledVersion` (real installed test-app appId/version
  appears in the signed listing), `TestMarketRefreshKeepsCacheOnFailure`
  (failed refresh is 502 and GET still serves the cached list)
- `TestOfflineModeHidesInstallByURL` (both routes 403, admin page omits the
  form, `GetSessions.offlineMode` is true; `sessionValidity` gained `Offline`)
- `TestAdminInstallByURLForm` (global owner NULL, 303 redirect, `app.install`
  audit row)
- `TestAppIndexRoutesRequireSession` was extended with
  `POST /account/apps/install-url`.

RED was proven by ten temporary mutations (restored in the same run, tree
rechecked clean): removing the https check (`TestInstallByURLRejectsHTTP`),
credential check (`TestInstallByURLNoCredentials`), size checks
(`TestInstallByURLSizeLimit`), redirect limit (`TestInstallByURLRedirectLimit`),
role checks (`TestInstallByURLRoleChecks`), all offline gates
(`TestOfflineModeHidesInstallByURL`), installed-version fill
(`TestMarketMarksInstalledVersion`), refresh call
(`TestMarketRefreshKeepsCacheOnFailure`), admin form audit/global flag
(`TestAdminInstallByURLForm`), and the archive-hash check in
`pkg/exp/spk/unpack.go` (`TestInstallByURLVerifiesPackageSignature`) each
failed the corresponding test.

`make build` passes; `./scripts/run-tests.sh -count=1` passes (the baseline run
failed only the pre-existing `TestConnectProxiesBytes` TempDir-cleanup flake
documented in M6-01a; it passed in the final run). The manual browser DoD
(local signed index, browse/install/update from the Market tab and by URL) was
not run here (no browser/installed launcher); the shell path was verified by
reading `internal/browser/main/market.go`/`view.go`/`main.go`, and the
server-side pieces are test-covered. Operator docs (`doc/index.md`,
`doc/offline.md`, `doc/develop/api-compat.md`) were updated in a separate
documentation commit at the user's request.
