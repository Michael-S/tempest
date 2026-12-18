# M11-01 - Consume the hosted Sandstorm App Market index

Milestone: M11 - Sandstorm app market compatibility
Plan item: M11.1 (added 2026-12-18 for the public apps.sandstorm.org market)
Depends on: M6-01a, M6-01b
Blocks: nothing
Size: 1-2 days
Status: planned

## Context

Tempest's Market page (`internal/server/market`, `internal/server/main/market.go`,
`internal/browser/main/market.go`) reads an app index in its own signed format
(M6-01a): `APP_INDEX_URL` points at a JSON document
`{"apps":[{"appId","name","tagline","description","categories","version",
"packageUrl","iconUrl"}],"signature":"..."}` whose inline Ed25519 `signature`
is verified with `APP_INDEX_PUBLIC_KEY` (`verifyIndex`, `market.go:425-441`).
Every entry needs an https `packageUrl`; icons are fetched from `iconUrl` and
served by the local proxy at `/account/apps/index/icon/{appId}`, always with
`Content-Type: image/png` (`internal/server/main/market.go:114-138`), and
mirrored/cached as `icons/<appId>.png`.

Sandstorm's hosted App Market at `https://apps.sandstorm.org` serves a
different, unsigned legacy document at `/apps/index.json` (about 100 apps):

    {"apps":[{"appId":"m86q05...","name":"Wekan","version":"13.59~2026-12-15",
      "packageId":"fbeb6a40...","imageId":"d3d12989....svg",
      "shortDescription":"Kanban board","categories":["Productivity","Office"],
      "webUrl":"...","codeLink":"...","isOpenSource":true,
      "author":{...},"authorPgpKeyFingerprint":"...","upstreamAuthor":"",
      "createdAt":"...","versionNumber":1359}]}

There is no `signature`, no `tagline`/`description`, no `packageUrl` and no
`iconUrl`; the shell that consumed it (sandstorm_code
`shell/imports/sandstorm-db/db.js:2134`) built
`<origin>/packages/<packageId>` for the SPK and the web UI used
`<origin>/images/<imageId>` for icons (PNG or SVG). Its trust model is HTTPS
plus the SPK's own signature, which Tempest already verifies at install through
`spk.Unpack`; the index itself carries no signature and has no key to pin.

So the public market cannot be configured today: Tempest refuses the unsigned
index, rejects entries without `packageUrl`, and serves SVG icons with the
wrong content type. Admins can still install an individual package from
`https://apps.sandstorm.org/packages/<packageId>` with the existing
install-by-URL path, but the Market page stays empty.

## Goal

An admin can point a Tempest instance at the hosted Sandstorm App Market
(`APP_INDEX_URL=https://apps.sandstorm.org/apps/index.json`), opt into its
legacy index format, and browse, refresh and install its apps from the Market
page with working icons and package installs (each package still verified by
its SPK signature), while the default signed-index mode and its verification
rules are unchanged.

## Requirements

R1. Add a live-read text setting `APP_INDEX_FORMAT` in
   `capnp/settings.capnp` beside the other `APP_INDEX_*` entries, default
   `"signed"`. Valid values: `"signed"` and `"sandstorm-market"`. Any other
   value is a configuration error reported like an invalid `APP_INDEX_URL`
   (clear message, never silently treated as `signed`). Document the setting in
   `doc/configure.md` (the settings doc-check gate requires a row for every
   schema setting).

R2. `"signed"` (default) behaves exactly as today: inline Ed25519 signature
   verified with `APP_INDEX_PUBLIC_KEY`, `ErrKeyNotConfigured` checked first,
   unsigned/mismatched indexes refused, `packageUrl`/`iconUrl` taken from the
   entry.

R3. In `"sandstorm-market"` mode the service fetches `APP_INDEX_URL` as the
   legacy document (full URL, e.g.
   `https://apps.sandstorm.org/apps/index.json`), requires an `https` URL, and
   does not verify or require an index signature or `APP_INDEX_PUBLIC_KEY`.
   It parses `{"apps":[{appId,name,shortDescription,categories,version,
   packageId,imageId}]}` into `market.IndexApp`:
   - `AppID` = `appId`; `Name` = `name`; `Tagline` = `shortDescription`;
     `Description` = `""` (the legacy index has no description; do not fetch
     per-app pages); `Categories` = `categories`; `Version` = `version`; the
     legacy `versionNumber` is ignored (`latestVersion` is the display
     string, and the shell already offers Update whenever an installed
     version marker exists).
   - `PackageURL` = `<index origin>/packages/<packageId>` and `IconURL` =
     `<index origin>/images/<imageId>` (origin is the scheme+host[:port] of
     `APP_INDEX_URL`). Never trust URL fields from an entry; the legacy schema
     has none.
   - Validate `appId` with `validAppID` (as today) and reject the whole
     document with a clear error if any entry lacks a usable `packageId`;
     validate `packageId` and `imageId` as safe single path components
     (`[A-Za-z0-9_-]+` or `[A-Za-z0-9_-]+\.(png|svg|jpe?g|webp)`, no `/`,
     `..`, `?`, `#`, `%`, or empty). A missing/unsafe `imageId` is an error
     for that index rather than an unsafe URL.

R4. Fetch/caching/mirroring mechanics stay shared with signed mode:
   ETag/Last-Modified revalidation, `MaxIndexBytes`, `MaxEntries`-style limits
   if present, atomic cache replacement only after successful parsing, and
   offline/`APP_INDEX_MIRROR_DIR` behavior. In mirror mode under
   `"sandstorm-market"`, read `<mirror>/index.json` without signature
   verification and parse it with the legacy parser. A failed refresh keeps the
   previous cache serving, as today.

R5. Icons work for legacy formats. `market.Service.Icon` returns the bytes and
   the media type; the media type is taken from the upstream response's
   `Content-Type` (falling back to sniffing) and limited to `image/png`,
   `image/svg+xml`, `image/jpeg`, `image/webp`. Cached and mirrored icon files
   may be `icons/<appId>` with one of the extensions `.png`, `.svg`, `.jpg`,
   `.jpeg`, `.webp` (keep `.png` preferred and existing cache entries
   working); the handler sets the real `Content-Type` instead of hardcoding
   `image/png`. SVG loaded via `<img>` does not execute script and the server
   already sends `X-Content-Type-Options: nosniff`. Update `doc/offline.md`'s
   mirror layout text for the extra extensions.

R6. End-to-end installation from the legacy market works through the existing
   paths: the Market's Install button posts the derived `PackageURL` to
   `/account/apps/install-url`, which already accepts any https `.spk` URL,
   verifies the package with `spk.Unpack`, and returns the same response
   shape. No change to install verification or the 200 MiB URL limit is
   required; document the limit increase only if a real market package exceeds
   it (Wekan is about 179 MiB and fits).

R7. Security and explicitness: `"sandstorm-market"` is an explicit admin opt-in
   and never a fallback for a missing/bad signature in `"signed"` mode.
   Unknown formats fail closed. In `"sandstorm-market"` mode an unsigned index
   over `http` is refused (https required), and the admin settings surface
   shows the setting like any other non-secret setting; changing it is
   recorded by the existing settings audit path.

## Design

Format dispatch lives at the two points where a document enters the service:
after `Refresh`'s fetch/read (raw bytes) and in mirror reads. Keep
`verifyIndex`/`parseIndex` untouched for `"signed"`; add
`parseSandstormIndex(body []byte, origin *url.URL)` and a small
`parseIndexForFormat(format, body, origin, key)` dispatcher. `IndexApp` is the
common output, so `serveAppIndex`, `BuildListing`, the shell and install-by-URL
need no shape changes.

      func (s *Service) indexFormat() string // "signed" (default) or "sandstorm-market"
      func parseSandstormIndex(body []byte, origin string) ([]IndexApp, error)
      func legacyID(s string, allowExt bool) (string, error)

Icon cache: replace the fixed `iconPath` with a lookup over the supported
extensions and a sidecar `<appId>.type` (or store extension encoded by the
detected media type) so the handler can set `Content-Type`; mirror lookup
tries the same extension list. Alternatively store the media type in the
existing cache metadata keyed by appId; pick one and document it in the step's
Implementation notes.

## Steps

1. Add `APP_INDEX_FORMAT` to `capnp/settings.capnp`; regenerate via the normal
   build (`*.capnp.go` is gitignored — do not commit generated files).
2. In `internal/server/market/market.go`: add `indexFormat()`, legacy origin
   derivation from `APP_INDEX_URL`, `parseSandstormIndex`, the format
   dispatcher in `refreshLocked`/`cached` (and mirror path), and
   `ErrBadIndexFormat`-style error mapping. Skip `publicKey()` entirely in
   `"sandstorm-market"` mode.
3. Change `Icon` to return `(data []byte, contentType string, err error)` and
   cache `(appId, media type)` in the index dir/mirror layout; update
   `internal/server/main/market.go`'s `handleAppIndexIcon` to write the real
   `Content-Type` and keep the existing error mapping.
4. Update operator docs (`doc/configure.md` new row, `doc/offline.md` mirror
   icon layout, any `doc/users.md` Market mention if needed).
5. Verify against the public market manually on the running instance (admin
   `/admin/settings`): `APP_INDEX_URL=https://apps.sandstorm.org/apps/index.json`,
   `APP_INDEX_FORMAT=sandstorm-market`, blank key; refresh the Market, confirm
   apps and icons render, install one small app and confirm the SPK signature
   verification path still runs.

## Tests

- `internal/server/market`: `TestSandstormMarketIndexNormalized` (legacy sample
  maps fields and derives package/icon URLs), `TestSandstormMarketRequiresHTTPS`,
  `TestSandstormMarketRejectsUnsafeIDs`, `TestSandstormMarketIgnoresSignature`
  (a signed-looking document is fine in this mode and unsigned is fine; the
  default `"signed"` tests still assert unsigned is refused),
  `TestUnsupportedIndexFormatRefused`, `TestSandstormMarketCacheAndRefresh`
  (ETag/304, failed refresh keeps cache),
  `TestIconContentTypeFromUpstream` (PNG + SVG; mirror `.svg`).
- `internal/server/main`: `TestAppIndexSandstormMarketListing` (GET
  `/account/apps/index` returns normalized entries and installedVersion
  markers) and `TestAppIndexIconSVGContentType`.
- `TestDocsConfigureSettings`/doc-check passes with the new setting row.

## Legacy import parity

No database schema change: `APP_INDEX_FORMAT` lives in `capnp/settings.capnp`
(its default is in the generated schema, not in SQLite). No importer mapping
or `M7-05a` parity row change is needed.

## Definition of done

- `make build`
- `./scripts/run-tests.sh`
- `./scripts/doc-check.sh` (or `make check`)
- Manual check on the running instance described in Steps 5, with screenshots
  or curl output for `/account/apps/index` and one icon.

## Pitfalls

- `refreshLocked` currently calls `publicKey()` before reading the mirror or
  URL (`market.go:216-221`), so a blank key masks every other state with
  `ErrKeyNotConfigured`. Dispatch the signature check by format; do not make
  the key optional globally.
- `parseIndex` validates `packageUrl` is https and requires it non-empty
  (`market.go:452-476`). Legacy entries have no such fields — derive them
  before validation or validate in the legacy parser; never let a bad
  `packageId`/`imageId` become a path traversal or cross-origin URL.
- The icon proxy hardcodes `image/png` in both cache path and response header
  (`market.go:338-401`, `main/market.go:114-138`); changing only one leaves
  SVG icons broken or mis-typed.
- `APP_INDEX_FORMAT` is a settings name, not a capnp ordinal; `.capnp` entries
  are a named list, so no ordinal shift. Remember `doc-check` requires every
  setting in `doc/configure.md`.
- Keep tests offline: use `httptest` TLS servers with the injected
  `market.New(..., client)` client, never hit apps.sandstorm.org from unit
  tests.
