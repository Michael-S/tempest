# M6-01b - Market UI and install by URL

Milestone: M6 - Advanced/optional platform
Plan item: M6.1 (part b of two; part a is `M6-01a`)
Depends on: M6-01a, M1-07, M1-08, M1-09, M1-10
Blocks: nothing
Size: 2-3 weeks

## Context

`M6-01a` fetches, verifies, caches, and serves the index. There is still no way
to install by URL and no browser UI; apps arrive only as uploaded `.spk` files.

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
R5. Refresh button calls `M6-01a`'s manual refresh; a failed refresh shows the
   cached list with an error banner.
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
