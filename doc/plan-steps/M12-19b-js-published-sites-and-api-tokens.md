# M12-19b - Build the JS published-sites and API-tokens pages

Milestone: M12 - JavaScript web client migration
Plan item: M12.19b
Depends on: M12-03, M12-19a
Blocks: M12-20
Size: one day
Status: implemented

## Context

Both pages use existing root-host JSON routes:

- Published sites (M6-02): `GET /account/published-sites` ->
  `{"sites":[{publicId, grainId, grainTitle, url, published, allowScripts}],
  "grains":[{id, title}]}`; `POST /account/published-sites/publish` JSON
  `{"grainId", "allowScripts"}`; `POST /account/published-sites/{publicId}/unpublish`.
  The old view (`internal/browser/main/publish.go`) shows the page for user
  sessions only (`publish.visitor_notice` otherwise): header
  `nav.published_sites`, `.published-sites__warning` (`publish.warning`),
  loading `common.loading`, empty `publish.no_grains`, then
  `ul.published-sites__list` of `li.published-sites__grain` per owned grain:
  `h3` title (fallback grain id); if a site row exists:
  `p.published-sites__url` with a link (`rel="noopener noreferrer"`) to the
  URL, and if `published`: `p.published-sites__status` (`publish.published`
  or `publish.published_scripts` when scripts allowed) plus
  `button.published-sites__unpublish` (`publish.unpublish`); if not published
  (or no row): status `publish.not_published`, a checkbox
  `input.published-sites__allow-scripts` (checked from local
  `publishedAllowScripts[grainId]`) with label `publish.allow_scripts`, and
  `button.published-sites__publish` (`publish.publish`). Publish uses the
  local allow-scripts checkbox state; both publish/unpublish reload the page
  data on success; errors append or show an error.
- API tokens (M6-03a): `GET /account/api-tokens` ->
  `{"tokens":[{id, hashPrefix, label, grainId, grainTitle, accountWide,
  delivery, permissions, createdAt, expiresAt*, lastUsedAt*}]}`;
  `POST /account/api-tokens` body `{label, grainId?, permissions?,
  delivery:"host"|"bearer", expiresInDays?}` (expiry days blank/0 omitted;
  negative/invalid -> localized `apitokens.expiry_invalid` without a
  request); response `{"token": "<plaintext>"}` shown once; revoke
  `POST /account/api-tokens/{id}/revoke`.
  The old page (`internal/browser/main/apitokens.go`): visitor notice
  `apitokens.visitor_notice`; header `nav.api_tokens`; help
  `apitokens.help`; inline error `.error-notice.api-tokens__error`;
  show-once `.api-tokens__shown` with `apitokens.copy_now`, `code.api-tokens__token`,
  `button.api-tokens__dismiss` (`apitokens.copied`); create form: label input
  maxlength 80 (`apitokens.label`), grain select (`apitokens.grain`) with
  account-wide option (`apitokens.account_wide`) plus grains sorted by title
  then id (title fallback id), account-wide help or permissions checkboxes
  (`apitokens.account_wide_help`, `apitokens.permissions_help`,
  `input.api-tokens__permission`), expiry input (`apitokens.expiry`,
  `apitokens.expiry_placeholder`), delivery select (`apitokens.delivery`,
  options `host`/`bearer` labels `apitokens.delivery_host`/
  `apitokens.delivery_bearer`, default `host`), create button
  (`apitokens.create`); loading, empty `apitokens.empty`, list
  `ul.api-tokens__list` with rows showing label, scope/grain, delivery,
  permissions, timestamps (`apiTokenDisplayTime`: empty -> `apitokens.never`,
  RFC3339 -> `YYYY-MM-DD HH:MM UTC`, else raw), hash prefix, revoke button
  (`common.revoke`) and confirm text. `APITokenShown` is cleared when leaving
  `#/api-tokens` (the `Navigate` rule in `message.go`), and on dismiss or a
  failed create. Changing the selected grain initialises the permission
  checkboxes from that grain's cached ViewInfo (all true); a grain without
  known ViewInfo has no permissions list and the server refuses creation
  with 409.

## Goal

With `WEBUI_SHELL=js`, `#/published` lists owned grains and publishes/
unpublishes them with the allow-scripts choice, and `#/api-tokens` lists,
creates (including show-once plaintext) and revokes API tokens with the same
validation, defaults, state clearing and markup as the wasm shell.

## Requirements

R1. Published sites:
   - State `publishedSites`, `publishedOwnedGrains`, `publishedSitesLoaded`,
     `publishedAllowScripts` map; load `GET /account/published-sites` on route
     enter and after publish/unpublish; visitor shows notice and makes no
     request. Toggle local checkbox state only; publish sends `{grainId,
     allowScripts}`; unpublish sends POST with encoded publicId; success
     reloads; failure appends the server error.
   - Render the exact classes/labels/statuses above; `rel="noopener
     noreferrer"` on the link; per-grain title fallback id; app/grain titles
     via `textContent`.

R2. API tokens:
   - State `apiTokens`, `apiTokensLoaded`, form fields (`label`, `grainId`,
     `expiryDays`, `delivery`, `permissions`), `apiTokenShown`, `apiTokenError`.
     Load list on route enter (user role; visitor notice otherwise).
   - Grain select options: account-wide `""` first, then keyring grains sorted
     by title then id with title fallback id. Selecting a grain resets
     `permissions` to all true when the grain's `viewInfoKnown` and its
     permission list is known; selecting account-wide clears the permission
     list. Changing any form field clears `apiTokenError` (mirror
     `EditAPIToken*`).
   - Delivery defaults to `host` when unset; select values `host`/`bearer`.
   - Create: trim label; if expiry text is non-empty parse base-10 integer;
     invalid or negative sets `apiTokenError = t("apitokens.expiry_invalid")`
     and returns without a request; `0` omits `expiresInDays`; positive sends
     `expiresInDays`. Body includes `label`, `delivery`, and only when a
     grain is selected `grainId` + `permissions`. POST JSON; on 2xx require a
     non-empty `token` (else set `apitokens.read_new` error), set
     `apiTokenShown`, clear label/expiry/error, reload list; on error set
     `apiTokenError` and clear shown.
   - `apiTokenShown` is cleared on Dismiss click and whenever navigating away
     from `#/api-tokens` (add to the router's navigation cleanup alongside the
     existing `APITokenShown` rule in `message.go`). The list never displays a
     plaintext token; only `hashPrefix`/id metadata.
   - Revoke: confirm (use the existing `apitokens.revoke_confirm` key if
     present; otherwise match `messages`/view text), POST
     `/account/api-tokens/{encodeURIComponent(id)}/revoke`, reload list on
     success, error appends.
   - Timestamp helper matching `apiTokenDisplayTime`; optional `expiresAt`/
     `lastUsedAt` null -> empty display.
   - Render the exact classes/labels/inputs/maxlengths above; visitor notice.

R3. Tests in `internal/server/embed/jstest/account_tokens_pages.test.js`:
   - published page load/publish/publish-scripts/unpublish payloads,
     statuses/classes, error, visitor notice;
   - API tokens load/create payload variants (account-wide no permissions,
     grain permissions, expiry invalid/0/positive, delivery default),
     show-once token and clearing on navigation/dismiss/error, grain change
     permission init, revoke, time formatting, visitor notice.

## Design

Both pages keep their state in the shell state object so navigation cleanup
can clear the show-once token and the published checkbox map. They use the
existing JSON routes via the `apiFetch` wrapper (with same-origin credentials);
no bridge endpoints are needed. The API token list response's optional
timestamps may be `null`; type them as optional strings in JS.

## Steps

1. Add published sites state/view/actions and wire `#/published`.
2. Add API tokens state/view/actions and wire `#/api-tokens` including
   navigation cleanup.
3. Add `account_tokens_pages.test.js`; run the JS suite.
4. Manually smoke-test (if available): publish/unpublish and create/revoke a
   token; record it.
5. Run the Definition of done, commit on
   `step/M12-19b-js-tokens-pages`, flip the index row, merge to `main`.

## Tests

JS: `account_tokens_pages.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-19b: add JS published-sites and API-tokens pages` on branch
  `step/M12-19b-js-tokens-pages`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Clear the show-once API token on navigation, dismiss and create failure; the
  server never lists it again, so showing a stale token after navigating back
  would be a security/UX bug.
- Expiry parsing: `0` or blank means never (omit the field); non-numeric or
  negative is an inline error with no request. Mirror the Go code; do not let
  `Number.isInteger` accept `"1.5"`/whitespace wrongly.
- Permission checkboxes are tied to the selected grain's cached ViewInfo; a
  grain without known ViewInfo must not show a synthetic permission list.
- Published URLs can be `""` when the row has no URL; only render a link when
  there is a URL, matching the old view. Always include `rel="noopener
  noreferrer"`.
- The server's token list uses `accountWide` boolean and nullable timestamps;
  do not treat absent fields as zero/epoch dates.
- These routes have their own server-side role/session checks; the JS gating
  is presentation only, so a stale tab/forged request can never install/create
  as a visitor.

## Implementation notes

Implemented on `step/M12-19b-js-tokens-pages`. No database schema change and no
new catalog keys (every `publish.*`, `apitokens.*`, `nav.*`, `errors.*`,
`common.*` and `share.permission_index` key used already existed), so no
legacy-import parity mapping.

- **Files.** `internal/server/embed/shell/views/published.js` registers the
  `published` route and its `Navigate`/`BootstrapLoaded` route-enter load,
  renders the owned-grain rows (URL link, published/not-published status,
  allow-scripts checkbox, Publish/Unpublish) and caches the view per document.
  `internal/server/embed/shell/views/apitokens.js` registers `api-tokens`, the
  exported `apiTokenDisplayTime` helper, the create form with stable input
  nodes, the show-once box and the token list rows. Both modules reuse the
  existing root-host JSON routes with same-origin credentials; no bridge
  endpoints were added. `internal/server/embed/shell/state.js` gains the
  published-sites and API-token state fields, the async actions
  (`loadPublishedSites`, `publishSite`, `unpublishSite`, `loadAPITokens`,
  `createAPIToken`, `revokeAPIToken`), the reset helpers and the local-update
  message handlers. `internal/server/embed/shell/main.js` side-effect-imports
  both modules. `internal/server/embed/jstest/account_tokens_pages.test.js`
  has the tests.
- **Behaviour.** Entering `#/published` loads `/account/published-sites` and
  renders loading/empty/rows states; toggling a grain's allow-scripts checkbox
  only updates `publishedAllowScripts`, publish posts `{grainId, allowScripts}`
  from that map, unpublish posts with the encoded publicId, and both reload on
  success or append the server error. Empty URLs
  render no link (the URL paragraph is omitted). Entering `#/api-tokens` loads
  the list and renders the show-once box, create form and metadata rows; the
  grain select has account-wide first then keyring grains sorted by title then
  id with an id fallback label; selecting a grain with known `viewInfoKnown`
  initialises all permission checkboxes true, unknown ViewInfo shows the
  unknown-permissions help with no checkboxes, and account-wide clears the
  permission list. Changing any form field clears the inline error. Create
  trims the label, rejects non-base-10/negative/fractional expiry with
  `apitokens.expiry_invalid` and no request, omits `expiresInDays` for blank or
  0, includes `delivery` (default `host`) and includes `grainId`/`permissions`
  only for a selected grain; a non-empty token response sets
  `apiTokenShown`, clears label/expiry/error and reloads the list; errors set
  `apiTokenError` and clear the show-once token. The show-once box clears on
  Dismiss and the existing Navigate cleanup clears it whenever the route leaves
  `#/api-tokens`. Revoke posts to the encoded id path and reloads on success
  with errors appended to `state.errors`. The list only renders metadata
  (hash prefix, scope, delivery, timestamps), never a plaintext token.
- **Interpretation deviations.** (1) No `apitokens.revoke_confirm` key exists
  in `internal/browser/intl/locales/en.json` and the old wasm view
  (`viewAPITokenRow`) posts on click with no confirm text, so revoke is not
  confirmed; no new catalog key was invented. (2) The step's test note mentions
  `apitokens.read_new`, but the existing key is `errors.apitokens_read_new`
  (used when a 2xx create response has no token); the existing key is used.
  (3) Visitor gating is client-side like M12-19a: a `!hasUser` session makes no
  request, clears any previous page state (including `publishedAllowScripts`,
  API-token form fields and `apiTokenShown`) and the actions themselves refuse
  without a user session. (4) `apiTokenDisplayTime` requires an RFC3339-shaped
  string before UTC formatting and otherwise returns the raw text, mirroring
  `apiTokenDisplayTime` in the wasm shell.
- **Tests.** `internal/server/embed/jstest/account_tokens_pages.test.js` has
  eleven tests: published load/render (links, `noopener noreferrer`, empty-URL
  row, title fallback, statuses, classes, checkbox); published loading/empty
  states and visitor notice/no request/stale reset; published local toggle,
  publish payloads for scripts on/off, unpublish encoded path and reloads;
  published load/publish/unpublish errors and `errors.published_read` on a
  malformed body; API-token list loading, metadata rendering and
  `apiTokenDisplayTime` cases (empty/null, UTC offset, fractional, raw
  fallback); create-form controls/attributes, grain sort/fallback and
  permission init/toggle/unknown/account-wide; account-wide default-host create
  with show-once box, dismiss and no plaintext in the list; grain-scoped create
  with permissions, invalid/0/positive expiry and bearer delivery; failure
  paths (server error, missing token, transport fallback, malformed list) and
  show-once clearing on dismiss/error/navigation; revoke encoded id/reload/error;
  and visitor notice/no request/action refusal for both pages. RED was proven
  by nineteen compiling mutations (expiry regex and negative guard, account-wide
  grainId inclusion, delivery default in action and view, zero-expiry omission,
  failure clears shown, navigation clears shown, permission init, missing-token
  check, malformed-token-list check, unpublish encoding, guest create guard,
  publish allowScripts map read, empty-URL link guard, published-scripts
  status, empty-time never, permission-name fallbacks, grain-label fallback
  and delivery view default), each failing the expected test and restored
  afterwards.
- **Verification.** `./scripts/run-js-tests.sh` passes (150 tests; baseline
  139), `make build` passes, `./scripts/doc-check.sh` passes (67 commands, 301
  references). `./scripts/run-tests.sh -count=1 -timeout 30m` passes. The manual
  browser smoke check (publish/unpublish and create/revoke a token) was not run
  (no dev server or installed launcher on this host); the page and action flow
  are covered by the JS tests. `M12-21` and `M12-22` followed and closed the
  M12 plan.
