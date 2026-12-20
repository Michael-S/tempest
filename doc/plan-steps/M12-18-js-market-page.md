# M12-18 - Build the JS Market page and install flow

Milestone: M12 - JavaScript web client migration
Plan item: M12.18
Depends on: M12-03, M12-07
Blocks: M12-20
Size: one day
Status: planned

## Context

The Market page already talks only to JSON HTTP routes on the root host
(created by M6-01a/M6-01b/M11-02a/b):

- `GET /account/apps/index` -> `{"apps":[MarketEntry...]}` with fields
  `appId`, `name`, `tagline`, `description`, `categories`, `iconUrl`,
  `latestVersion`, `installedVersion`, `packageUrl`, `packageId`,
  `latestAppVersion`, `upToDate`.
- `POST /account/apps/index/refresh` -> same list shape after refreshing.
- `GET /account/apps/index/icon/{appId}` (proxied icon `<img>` URL).
- `POST /account/apps/install-url` body
  `{"url": packageUrl, "global": bool, "appId": appId, "force": bool}`;
  response is ignored on success (older builds returned `{packageId, appId,
  appVersion, global, unchanged}`); non-2xx JSON `{"error": message}`.
- Visitor (`!hasUser`) never installs; offline (`sessions.offlineMode` in the
  bootstrap -> state `offline`) hides URL-install controls and shows the
  offline notice. Admin sees the `Install for everyone` checkbox; the server
  re-checks role.

The Go shell's Market logic is in `internal/browser/main/market.go`:
`MarketState` (`apps`, `loaded`, `error`, `query`, `category`,
`installing` map keyed by appId so several installs can run at once),
`marketCategories` (trim/dedupe/sort case-sensitively as `sort.Strings` on
trimmed values), `filterMarketEntries` (lowercased query substring against
name, tagline, description, joined categories and appId; category
case-insensitive exact comparison after trimming), `marketInstallAction`
(installing > up-to-date > update when `installedVersion != ""` > install),
`marketInstallPayload`, and the view markup/classes/labels described in
`viewMarket`/`viewMarketEntry`/`viewMarketInstallButton`:
`div.market`, `h2` `nav.market`, `.market-actions`/`button.market-refresh`
(`market.refresh`), optional `p.offline-notice.market-offline`
(`market.offline_notice`), `div.error-notice.market-error`, `.market-controls`
with search label/input (`market.search`, placeholder
`market.search_placeholder`, class/name/id `market-search`), category
label/select (`market.category`, options `market.all_categories` + categories,
id/class/name `market-category`), admin-only `market-install-global` checkbox
labelled `apps.install_global`; loading `common.loading` until loaded;
empty `p.market-empty` (`market.no_match`); `ul.app-list.market-list` of
`li.app-card.market-card`; card heading `.app-card__heading` with
`img.app-icon` (on error adds `app-icon--missing` and removes `src`) or
`span.app-icon.app-icon--missing`, `h3.app-card__title` (name fallback appId),
optional `.app-card__marketing-version`; `p.app-card__tagline`;
`p.app-card__description`; `.app-card__categories` joined `, `;
`.app-card__installed` (`market.installed_version`); `.app-card__actions`
with:
  - installing: disabled `button.market-install` (`market.installing`);
  - up-to-date: `span.market-up-to-date-actions` containing
    `span.market-up-to-date` (`market.up_to_date`) and
    `button.market-install.market-reinstall` (`market.reinstall`, payload
    `force:true`);
  - update/install: `button.market-install` (`market.update` when installed
    version non-empty, else `market.install`; payload `force:false`).
  URL-install actions render only when `!offline && entry.packageUrl != ""`.

## Goal

With `WEBUI_SHELL=js`, the Market page loads/refreshes the server index,
filters client-side, shows cards/install statuses, installs/updates/reinstalls
(newer `force` path) concurrently per app, hides URL-install controls in
offline mode, and refreshes both the Market and Apps lists after a successful
install, matching the existing markup and labels.

## Requirements

R1. State/actions:
   - `market: {apps, loaded, error, query, category, installing: {}}`.
   - On entering `#/market` (and only if `hasUser`): `GET /account/apps/index`;
     store `apps` (ensure an array), set `loaded`, clear `error` on success;
     on failure set `error` without discarding a previously loaded list.
   - Refresh button: `POST /account/apps/index/refresh`; refresh failure
     keeps the cached list and shows the error (the old shell says so).
   - Search/category edits update local state only (no request). Recompute the
     category options from `marketCategories` each render; keep selection.
   - Install/action click: if `installing[appId]` is already true, ignore; else
     mark it installing, clear `error`, and POST `/account/apps/install-url`
     with `{url, global: installGlobal && isAdmin, appId, force}` (force true
     only for Reinstall; global only when admin; use exact field names).
     On completion clear `installing[appId]`; on error set `market.error` to
     the server message; on success call `loadApps` and reload Market
     (`GET /account/apps/index`). Multiple different appIds may be in flight
     concurrently; only the card in flight is disabled.
   - `installGlobal` checkbox state is shared with the Apps page (M12-08); only
     rendered for admins and hidden in offline mode.

R2. View: mirror `viewMarket`/`viewMarketEntry`/`viewMarketInstallButton`
   classes, labels, option text and fallbacks above. Visitor (`!hasUser`)
   renders the `.visitor-notice` with `market.visitor_notice` and makes no
   request. Offline mode shows the notice and omits the URL-install action
   container (but still shows installed version/other card text).
   Icon `error` listener adds `app-icon--missing` and removes `src` (no
   inline handler attribute). Card title/app text via `textContent`.

R3. Pure helpers in `views/market.js` (or `market.js`):
   `marketCategories`, `filterMarketEntries`, `marketInstallAction`,
   `marketInstallPayload`, with tests translating the Go table cases from
   `internal/browser/main/shell_pure_test.go` (`TestMarketCategories`,
   `TestFilterMarketEntries`, `TestMarketUpToDateAction`, and the M11-02b
   payload assertions: normal install payload has `force:false`, reinstall
   `force:true`, `global` as passed).

R4. Tests in `internal/server/embed/jstest/market.test.js`:
   - category/filter/action/payload pure cases;
   - initial load, refresh success/failure preserving cached list, error
     banner;
   - visitor notice and no API call; offline hides URL install and shows
     notice; admin sees global checkbox only when admin;
   - concurrent installs: two appIds in flight both disabled independently,
     same appId ignored while in flight; after done reloads apps + market;
   - installing/up-to-date/reinstall/update/install button rendering and
     payloads.

## Design

Use the existing HTTP routes directly; the only bridge value this page needs
is `offline`/`isAdmin` from bootstrap. The Market page is a good place to keep
pure filtering helpers in JS because the server returns the fully verified
list. Concurrent installs are tracked per appId exactly as the Go shell does
(`TestMarketAllowsConcurrentInstalls`); do not reintroduce a single
`installing` boolean.

## Steps

1. Add Market state/actions and pure helpers.
2. Implement the view and wire `#/market`.
3. Add `market.test.js`; run the JS suite.
4. Manually smoke-test (if a real index/mirror and dev server are available):
   list, filter, install/reinstall, offline hide; record it.
5. Run the Definition of done, commit on `step/M12-18-js-market`, flip the
   index row, merge to `main`.

## Tests

JS: `market.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-18: add JS Market page and install flow` on branch
  `step/M12-18-js-market`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Existing `/account/apps/install-url` returns a JSON object on success
  (including `unchanged`); treat any 2xx as success and reload. Non-2xx has
  `{"error": ...}`.
- Only send `global:true` when `isAdmin`; the server enforces it too. Offline
  mode must not render the install controls at all (not merely disable them).
- Keep the existing field names exactly (`url`, `global`, `appId`, `force`);
  the server's duplicate guard uses `appId`+`url` to skip an up-to-date
  download unless `force` is true.
- `entry.latestAppVersion` may be 0 (valid) or absent; do not use truthiness
  to decide presence in payload/display logic (the Go fixture explicitly tests
  `0`). The view does not display it; keep it on the state object.
- Icon URLs are proxied and session-gated; do not bypass them or construct the
  remote host URL in JS.
- Market cards are app-provided text; use `textContent`, never `innerHTML`.
