# M12-03 - Build the JS shell core and auth/session page

Milestone: M12 - JavaScript web client migration
Plan item: M12.3
Depends on: M12-01, M12-02
Blocks: M12-05, M12-08, M12-12, M12-15, M12-17, M12-18, M12-19a, M12-19b
Size: one to two days
Status: implemented

## Context

`internal/server/embed/shell/` now holds the scaffold from M12-01 (`dom.js`,
`main.js`); `index-js.html`, `package.json` (setting `"type": "module"`) and
`jstest/` (the DOM stub and tests) sit beside it under
`internal/server/embed/`. The bridge foundation from M12-02 provides
`GET /shell/api/bootstrap`, `requireShellSession` and `requireShellCSRF` in
`internal/server/main/shell_bridge.go`.

The Go shell's core behaviour lives in:

- `internal/browser/main/main.go`: creates the capnp connection, sends
  `Navigate`, wires `hashchange` and `message` listeners, sets up tab
  persistence and a11y handlers, then sends `SetViews`, `SetTrashedViews`,
  `ResyncGrains` and `LoginSessionResult`; `main.go`'s startup ordering is the
  contract later steps follow.
- `internal/browser/main/message.go`: `Navigate` parses the hash fragment
  (`strings.TrimLeft(msg.Fragment, "/#")`, trims trailing `/`) and selects a
  `Focus`; it clears `APITokenShown` when leaving `api-tokens` and
  `GrainSettings.Confirm` when leaving `grain-settings/`, and routes
  `#/shared/<token>`, `#/grain/<id>[/path]`, `#/share-grain/<id>`,
  `#/grain-settings/<id>`, and the fixed pages.
- `internal/browser/main/model.go`: `Focus` values and `Sessions` fields
  (`hasUser`, `hasAdmin`, `isAdmin`, `isAnonymous`, demo banner fields,
  `offline`, `locale`); `initModel` builds `ServerAddr` from
  `window.location.protocol`/`host`.
- `internal/browser/main/view.go` + `view_account.go`: sidebar nav links, demo
  banner, guest banner, logout form (`POST /logout` same-origin form), error
  notices, login form: a dev-login form posting to `/login/dev` and an email
  form using `Authenticator.sendEmailAuthToken` (capnp) then navigating to
  `/login/email/<token>`.
- `internal/browser/main/a11y.go` + `internal/common/a11y/focus.go`: modal
  focus trap (`FocusTrap.Open/Close/Step`, `NextIndex`), document `keydown`
  handler for Escape/Tab, `.modal-dialog` detection, restore focus to trigger.
- `internal/browser/intl/intl.go`: catalog loading, `ForLocale`, `T` with
  positional/map placeholders and one/other plurals; `internal/browser/intl/locales/en.json`
  is the catalog (the wasm shell embeds it; JS will fetch it).

Existing HTTP routes the JS shell uses directly: `/logout` (POST, SameSite
cookie), `/login/dev` (GET form/POST), `/login/email/{token}` (GET).

## Goal

When `WEBUI_SHELL=js`, the browser boots a vanilla JS shell that fetches
`/shell/api/bootstrap`, loads its locale catalog, renders the sidebar, banners,
error list, login form (including sending an email login token) and logout
form, routes every hash to a placeholder page, and keeps keyboard/focus-trap
behaviour. No grain/feature pages are implemented yet; all feature routes
render a loading/placeholder state.

## Requirements

R1. Server: add `GET /shell/api/locale/{locale}` (root host, session-gated with
   `requireShellSession`; a strict read, no CSRF needed). Return
   `{"locale":"<matched>","messages":{...}}` where `messages` is the shipped
   catalog for the requested locale (falling back to `en` on an unknown locale,
   matching `intl.ForLocale`). Add a small exported helper in
   `internal/browser/intl` (e.g. `func CatalogJSON(locale string) (matched string, data []byte, ok bool)`)
   that serializes a catalog's `message` values as their original JSON shape
   (`"text"` or `{"one":...,"other":...}`). Do not expose a filesystem path.
   Add `TestShellLocaleEndpoint` covering known locale, primary-subtag match,
   unknown fallback and unauthenticated 401.

R2. Server: add `POST /shell/api/login/email` (session-gated, CSRF required)
   accepting `{"address":"..."}`. Extract the body of
   `authenticatorImpl.SendEmailAuthToken` (sanitize address, demo-mode refusal,
   create sturdyRef token, send SMTP mail with the existing message text) into
   an unexported helper used by both the capnp method and this bridge handler.
   Return 200 `{}` on success; map validation/demo/SMTP errors to 400/403/502
   JSON with their message. Add `TestShellLoginEmailSendsToken` (fake SMTP or
   existing email test seam) and `TestShellLoginEmailDemoRefused`.

R3. JS modules under `internal/server/embed/shell/`:
   - `api.js`: `apiFetch(path, options)` wrapper around `fetch` with
     `credentials: "same-origin"`, JSON `Content-Type` for object bodies,
     automatic `X-Tempest-CSRF` header from the stored bootstrap token on
     non-GET requests, JSON error parsing (`{"error": ...}` -> Error), and a
     helper `bootstrap()`; expose a small `ShellAPI` object/function set and
     make it injectable for tests (no top-level `window` access).
   - `state.js`: central shell state (`session`, `focus`, `errors`, `grains`,
     `openGrains`, `trashedGrains`, `focusedGrain`, `sidebarCollapsed`,
     `locale`, catalog, placeholders for later pages), a `dispatch(message)`
     function that applies synchronous updates and calls `render()`, and a
     small message queue/async helper. `dispatch` must never throw on a
     handler error; catch and append to `errors`.
   - `router.js`: `parseHash(hash)` returning `{name, params}` for every route
     in `00-index.md`'s route list and `#/shared/<token>`; `navigate(hash)` sets
     `location.hash`; pure function testable in Node. Unknown hashes fall back
     to the grain-list focus, matching `Navigate`'s default.
   - `i18n.js`: `loadCatalog(locale)` (fetch `GET /shell/api/locale/{locale}`),
     `makeL10N(catalog)` and `t(key, ...args)` implementing the placeholder
     and plural rules in `00-index.md` (`{0}`, `{name}`, `{count}`, one/other,
     missing key returns the key). Test in Node with a fixture catalog.
   - `a11y.js`: port `internal/common/a11y/focus.go` (`open`, `close`,
     `step`, `active`, `trigger`, `nextIndex`) and the document `keydown`
     handler logic: find the topmost `.modal-dialog` (`querySelectorAll`), on
     Escape dispatch an `EscapeKey` message, on Tab/Shift+Tab wrap focus among
     visible focusable controls, skip when no modal is present. Install the
     listener once from `main.js`.
   - `dom.js`: extend with helpers needed by the shell (`h`/`el` with children
     and `on`, `setAttr`, `setClass`, `replaceChildren`, stable node reuse)
     without using `innerHTML` for dynamic text.
   - `views/shell.js` (or `views/core.js`): build/update the `.main-ui` shell:
     `.main-ui__sidebar` with header (`Tempest` link to `#`), narrow-layout
     `.nav-toggle` button with `aria-label`, `aria-expanded`, `aria-controls`,
     `#main-sidebar-nav` links (Apps, Market, Grains, Trash with count;
     user-only links Activity with unread count, Shared links, Published
     sites, API tokens, Active sessions, Account profile; admin link to
     `/admin` when `hasAdmin`), logout form (`action="/logout" method="post"`,
     class `logout-form`), active grain nav placeholder; `.main-ui__content`
     with demo/guest banners, login form when `session` is absent/failed,
     otherwise placeholder content for the current route; error notices from
     state.
   - `main.js`: boot sequence: fetch bootstrap; if it fails (401 or network)
     render the login form and allow retry; load locale catalog via
     `intl.ForLocale` startup with `en` fallback; parse initial hash and
     dispatch `Navigate`; install `hashchange` listener; expose no global
     except what browser events need. Init order must allow later steps to
     register `message` and `pagehide` listeners without changing `main.js`.

R4. Login/logout UI behaviour (no capnp):
   - Dev login form posts to `/login/dev` (`method="post"`), as the current
     form does (full navigation reloads and bootstraps the new session).
   - Email login: address input, `Send token` button disabled unless the value
     contains `@`; clicking calls `POST /shell/api/login/email`; on success
     switches to the token input with a `Log in` button enabled when non-empty,
     whose click navigates to `/login/email/<token>`; errors append to the
     error list. Keep the existing label/text keys
     (`login.email_address`, `login.email_placeholder`, `login.send_token`,
     `login.token`, `login.log_in`).
   - Logout is the existing same-origin POST form (no JS fetch needed).
   - Sidebar narrow toggle toggles `sidebarCollapsed` and the
     `main-ui__sidebar--collapsed` class, updating `aria-expanded`.
   - Demo banner and guest banner text/classes match `viewDemoBanner` /
     `viewGuestBanner`; logout form hidden for visitors? Mirror current
     `view.go` (form is always rendered on the sidebar when a session exists).

R5. JS tests in `internal/server/embed/jstest/` using the DOM stub:
   - `router.test.js`: every documented hash parses to its route; unknown hash
     falls back.
   - `i18n.test.js`: placeholder, map, plural and missing-key behaviour.
   - `a11y.test.js`: focus trap wrap/close/restore and `nextIndex` match the Go
     tests' cases (`internal/common/a11y/focus_test.go`).
   - `shell_view.test.js`: with a fixture bootstrap/session, the DOM stub
     contains sidebar nav links, guest/demo banners and errors; visitors lack
     user-only links; admin link appears only with `isAdmin`/`hasAdmin`; login
     email form flow calls the API stub and transitions to token input.

R6. Keep all user-visible strings as catalog keys or in
   `internal/browser/intl/string-allowlist.txt` (the existing Go string gate
   still scans the old shell; the JS gate arrives in M12-20). Prefer reusing
   existing keys exactly; do not add new UI text without adding the key to
   `en.json` via `go generate ./internal/browser/intl/...` (the Go scanner will
   ignore JS for now, so manual additions may be needed; record them).

## Design

The JS shell uses a small message/dispatch loop instead of an Elm runtime:
`dispatch({type, ...})` mutates the plain state object synchronously and
schedules exactly one `requestAnimationFrame`/`setTimeout(0)` render, while
async work (`async function` handlers) calls `apiFetch` and dispatches result
messages. `main.js` awaits bootstrap+l10n before the first render, then
installs listeners. Later feature steps add message handlers and view modules
by importing a `registerRoutes`/`registerMessage` table from `state.js`; do
not rewrite the boot path in each step.

Rendering is explicit: the shell view creates its containers once and updates
their text attributes/children on each render; it must not replace the whole
body or recreate inputs while a user is typing. The `dom.js` helpers return
existing nodes when updating (keyed by id/class contract) so focus and caret
survive re-renders.

The login flow has two separate navigation styles, matching the old shell:
dev login and token login are ordinary page navigations (server sets the
cookie and redirects), while sending a token is a JSON POST.

## Steps

1. Add the server locale endpoint and email-login helper/endpoint; add their Go
   tests.
2. Add `api.js`, `state.js`, `router.js`, `i18n.js`, `a11y.js`, extend `dom.js`
   and `main.js`; add the core view.
3. Add the JS tests; run `scripts/run-js-tests.sh`.
4. Manually smoke-test with `WEBUI_SHELL=js` in a browser or use the existing
   dev login (`/login/dev`) and confirm the shell boots, route hash changes
   update the placeholder, login email request reaches the server and errors
   render. Record the manual check in the commit message.
5. Run the Definition of done, commit on `step/M12-03-js-shell-core`, flip the
   index row, merge to `main`.

## Tests

Named: `TestShellLocaleEndpoint`, `TestShellLoginEmailSendsToken`,
`TestShellLoginEmailDemoRefused`; JS `router.test.js`, `i18n.test.js`,
`a11y.test.js`, `shell_view.test.js`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(LocaleEndpoint|LoginEmail)' -count=1` passes.
- `go test ./internal/browser/intl -count=1` passes (catalog helper).
- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-js-tests.sh` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check: with `WEBUI_SHELL=js`, `GET /` serves `index-js.html`, the
  shell loads `/shell/api/bootstrap` and `/shell/api/locale/en`, and the
  browser console has no uncaught errors. If no browser is available, record
  "manual browser check not run, covered by JS tests" in Implementation notes.
- Commit `M12-03: add JS shell core, routing, i18n, a11y and auth UI` on branch
  `step/M12-03-js-shell-core`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Existing JSON routes like `/logout` are form posts; keep the logout form as
  a real `<form>` POST rather than fetch, so the same cookie/SameSite path is
  used and the server redirect reloads the page.
- `csrfToken` is minted lazily by `s.csrfToken`; bootstrap must call it and
  return the value. If a session is minted by `mintAnonymousSession`, the CSRF
  token row exists after `startSession` commits; do not read it before the
  session commit.
- `GET /shell/api/locale/{locale}` is session-gated: a shell that has not yet
  bootstrapped gets 401 and `main.js` should fall back to the English catalog
  string map only after bootstrap. Do not make the locale endpoint public.
- The catalog's plural objects are `{"one":..., "other":...}`; preserve them
  when serializing from the Go `intl` package. Do not flatten plural values to
  strings.
- `h()` must treat `class`/`aria-*`/`disabled` attributes correctly in the DOM
  stub; use `setAttribute` for `aria-*`, `disabled` boolean property or
  attribute consistently, and set `textContent` rather than concatenating
  untrusted strings.
- Keep `main.js` import side-effect free; tests import `state.js`/views
  directly without a real `document`.
- `api.js` must not store the CSRF token in localStorage; keep it in memory
  from bootstrap so a stale token from another session is impossible.

## Implementation notes

- Server locale endpoint: `internal/browser/intl.CatalogJSON(locale)`
  returns `(matched, data, ok)` in the catalog file's JSON shape (strings or
  `{"one","other"}` plural objects); `ok` is false when an unknown tag fell back
  to `en`. `GET /shell/api/locale/{locale}` (`shell_bridge_locale.go`) is
  `requireShellSession`-gated (guest sessions accepted, no CSRF) and returns
  `{"locale","messages"}`.
- Email login: `shell_bridge_auth.go` holds `server.sendEmailAuthToken(ctx,
  address)` (the old `authenticatorImpl.SendEmailAuthToken` body) and
  `POST /shell/api/login/email` (`requireShellSession` + `requireShellCSRF`),
  mapping invalid address to 400, demo mode to 403, SMTP relay failure to 502
  and internal failures to 500. The capnp method delegates to the same helper
  and now honours the existing `srv.smtpSend` seam (default remains
  `SMTPConfig.SendMail`).
- `registerShellBridge` registers bootstrap, locale and login/email as separate
  `r.Host(...).Path(...)` chains; reusing one host route in gorilla/mux
  accumulates path matchers and made every later route 404.
- JS modules: `api.js` (fetch wrapper, in-memory CSRF token, `configureAPI`
  injection, `ShellAPI`), `state.js` (`state`, `dispatch`, `flushRender`,
  `enqueue`, `registerMessage`, `registerRoute`/`getRouteView`,
  `addWindowListener`/`installWindowListeners`, `sendLoginEmail`,
  `navigateToLoginToken`, `resetState`), `router.js` (`parseHash`/`navigate`),
  `i18n.js` (`loadCatalog`, `makeL10N`, `t`), `a11y.js` (`FocusTrap`,
  `nextIndex`, `handleKeydown`, `installKeydownListener`), extended `dom.js`
  (`h`, `setAttr`, `setClass`, `setHidden`, `replaceChildren`),
  `views/shell.js` (`createShellView`) and rewritten `main.js` (`boot`, `start`).
  Route names are the canonical fragment names (`"account/profile"`, `"grain"`,
  `"share-grain"`, `"grain-settings"`, `"shared"`, ...); registered views are
  called as `view(state, params, ctx)` with `ctx = {dispatch, actions, t}`.
- Boot: `boot(doc)` keeps the synchronous `.main-ui` loading placeholder for
  the M12-01 test and auto-starts only when `fetch` and `location` exist.
  `start()` bootstraps, loads the locale catalog (English fallback), dispatches
  `Navigate` for the initial hash and installs the keydown and `hashchange`
  listeners. Later steps register `message`/`pagehide` listeners with
  `addWindowListener` and pages with `registerRoute` instead of editing the boot
  path.
- DOM stub: added `activeElement`/`focus`/`value`/`ownerDocument`,
  comma-separated selectors and `defaultPrevented`. The shell view builds its
  nodes (including login inputs) once and updates them in place; unregistered
  routes render `.shell-placeholder[data-route="<name>"]` with
  `common.loading`.
- Deviations/decisions: (1) no separate "Retry" button on bootstrap failure:
  the login form stays rendered and usable and a reload retries (adding a new
  UI string would also fail `intlgen -check` as an unused key until the Go shell
  is removed); (2) user-only sidebar links are gated on `session.hasUser`, so a
  logged-in visitor also loses them, matching R5 (the Go shell gated only on
  `IsAnonymous`); (3) the logout form is hidden only when there is no session
  and stays visible for guests, matching R4.
- Tests: Go `TestCatalogJSON`, `TestShellLocaleEndpoint`,
  `TestShellLoginEmailSendsToken`, `TestShellLoginEmailDemoRefused`; JS
  `router.test.js`, `i18n.test.js`, `a11y.test.js`, `shell_view.test.js`
  (21 JS tests). RED proven by mutations to `CatalogJSON`, the demo/CSRF guards
  in Go, and the parser, plural selection, focus trap and login-section state in
  JS; all restored green afterwards.
- DoD: the named Go tests, `go test ./internal/browser/intl`,
  `./scripts/run-js-tests.sh`, `make build` and `./scripts/doc-check.sh` pass.
  `./scripts/run-tests.sh -count=1` failed only on the since-fixed
  `TestConnectProxiesBytes` `TempDir` cleanup flake (also recorded in M12-02);
  that test passes standalone and every other package passes. The manual
  browser check was not run (no running dev server/installed launcher); it is
  covered by the JS tests and the existing `WEBUI_SHELL=js` index test. No
  schema/capnp change, so no legacy-import parity mapping.
