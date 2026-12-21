# M12-08 - Build the JS Apps page

Milestone: M12 - JavaScript web client migration
Plan item: M12.8
Depends on: M12-03, M12-07
Blocks: M12-20
Size: one day
Status: implemented

## Context

M12-07 provides `GET /shell/api/apps` (grouped apps, packages, actions,
warnings), `POST /shell/api/packages/install` (raw `.spk` upload with
`?global=&force=`), and `POST /shell/api/packages/{id}/uninstall`.
`POST /shell/api/grains` from M12-04 creates a grain from a package action.
The icon endpoint is `/app-icon/{appId-or-packageId}/{context}`; the apps
page uses `appinfo.IconAppGrid = "appGrid"`.

The Go shell's Apps page is `internal/browser/main/view_apps.go`:
visitor notice when `!HasUser()`; a warning list
(`.error-notice.app-warning`); `.app-list` with one `.app-card` per app; an
icon (`img.app-icon` with `src="/app-icon/<key>/appGrid"`, `alt=""`, and an
`error` handler adding `app-icon--missing` and clearing `src`, or a
`span.app-icon.app-icon--missing` when `key` is empty); title
(`.app-card__title`, or `apps.unknown` when unknown/title empty);
`.app-card__marketing-version`; description; installed versions line
(`apps.installed_version`/`apps.installed_versions`); create row with
`select.app-card__action` (option labels from `appActionLabel`: action title,
else `apps.new_action` with noun phrase, else `apps.new_grain`) and a create
button labelled `apps.create_grain`; per installed version an uninstall button
(`apps.uninstall_version`, confirm `apps.uninstall_confirm` with title) and
inline `.error-notice.app-uninstall-error` from the `PackageErrors` map. At
the top: upload label/input (`apps.upload`, input `type=file name=package`,
change starts an upload immediately) and, for admins only (`hasAdmin`), a
`name=install-global` checkbox with label `apps.install_global`. After a
successful upload/uninstall the package list reloads; a failed install appends
an error.

## Goal

With `WEBUI_SHELL=js`, the Apps page renders the same cards, icons, warnings,
create controls, uninstall controls and upload form from the bridge, creates
grains via the endpoint, installs uploaded `.spk` files (with the admin
global checkbox), uninstalls packages with inline refusal reasons, and reloads
the app list after changes.

## Requirements

R1. Add `views/apps.js` (or add to the views module) and app state:
   - state: `appsLoaded`, `apps` (from `GET /shell/api/apps`), `appWarnings`,
     `appAction` map keyed by app key (default 0, clamped to `actions.length`,
     selections dropped when an app disappears), `packageErrors` map keyed by
     package id, `installGlobal` bool, `installing` bool (disable the upload
     input / show a loading state while an upload is in flight).
   - actions: `loadApps` (GET; if the request is 403 for a visitor, show the
     visitor notice and do not retry), `editAppAction`, `toggleInstallGlobal`,
     `createGrainFromApp(key)` (use `packages[0].id` and the selected action
     index; call M12-05's `createGrain`; on success navigate to the new grain),
     `installPackageFile(file)` (POST `/shell/api/packages/install` with the
     raw File body, `Content-Type: application/octet-stream`, `global` query
     from `installGlobal && hasAdmin`, `force` omitted; after success clear
     the file input and `loadApps`; on failure append the error and reload
     `loadApps`? keep the old list; response 200 `unchanged` still reloads),
     `uninstallPackage(id)` (POST; if response `ok:false`, set
     `packageErrors[id] = reason`; if ok, clear it and `loadApps`).
   - `refreshApps` not needed: the server returns grouped apps; clamp local
     action selections after each load.

R2. View: render the Apps page for `#/apps` with the exact classes above:
   - `!hasUser` -> `<div class="visitor-notice">` with
     `apps.visitor_notice` (and no request).
   - warnings -> `<ul class="app-list">`? Keep the old structure: warnings are
     `<li class="error-notice app-warning">` siblings before app cards inside
     the same list area (check `view_apps.go`: warnings are appended to
     `appItems` inside `.app-list`). Match this.
   - each app card: heading row `.app-card__heading` with icon and title,
     optional marketing version span; description paragraph; versions div
     (`apps.installed_version` for one, `apps.installed_versions` for many,
     joined with `, ` as `strings.Join`); create row (`select` + button) only
     when `actions` is non-empty; uninstall button per package plus inline
     error; all text from untrusted app data assigned via `textContent`.
   - upload controls above the list: label/input; admin-only checkbox.
   - icon: attach an `error` listener in JS (not an inline `onerror` attribute)
     that adds `app-icon--missing` and removes `src`, matching the old
     fallback; use `alt=""`.
   - keep `loading` text (`common.loading`) until the first list arrives.

R3. Tests in `internal/server/embed/jstest/apps.test.js`:
   - fixture apps with unknown app, multiple versions, actions and warnings ->
     expected classes/labels/links/icons; unknown title uses `apps.unknown`;
     action labels follow the three-way rule;
   - visitor -> visitor notice and no API call;
   - create button calls the grain create API with the newest package id and
     selected action index;
   - uninstall ok removes/refreshes; `ok:false` shows inline
     `.app-uninstall-error` with the exact reason;
   - file selection calls the install endpoint with raw body, correct query
     flags and admin-only `global`; error appends to errors and clears no
     existing list.

R4. Add the catalog keys if any are missing to
   `internal/browser/intl/locales/en.json` (manual addition is acceptable in
   this step; M12-20 added the JS scanner).

## Design

Keep the server as the owner of grouping/manifest parsing: the JS view never
reads capnp or package files, and the response contains everything the view
needs. The page is a good example of the "explicit DOM updates" approach: the
view builds the card list on `appsLoaded`/`apps`/`packageErrors` changes and
reuses the existing upload controls so the file input is not recreated while a
file picker is open.

The create flow uses M12-05's `createGrain` action (which posts the bridge
endpoint and merges the returned grain). If the user visits `#/apps` as a
visitor, no request is made and no controls that would fail are shown.

## Steps

1. Add app state/actions and the view; wire `#/apps` in the router.
2. Add `apps.test.js`; run `scripts/run-js-tests.sh`.
3. Manually smoke-test (if a server/browser is available): list, create grain,
   upload an `.spk`, uninstall refusal for a package with a grain; record it.
4. Run the Definition of done, commit on `step/M12-08-js-apps`, flip the index
   row, merge to `main`.

## Tests

JS: `apps.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-08: add JS Apps page` on branch `step/M12-08-js-apps`, flip the
  index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Do not recreate the file input on every render; a file picker is opened by
  one click and its `change` handler must see the selected file. Update the
  card list without replacing the controls container.
- The uninstall refusal (`{"ok":false,"reason":"..."}`) is HTTP 200; show the
  reason inline, not as a top-level error. Only transport/500 errors become
  `errors`.
- The upload request body must be the raw File, with `Content-Type:
  application/octet-stream`; do not JSON-wrap it. The body can be large; let
  the browser stream it (no `arrayBuffer()` copy unless needed).
- `global` may only be sent when `hasAdmin` (the JS gates the checkbox and
  the request; the server still refuses a non-admin with 403). `force` is not
  offered on this page.
- Keep `app-icon--missing` as a class on the existing icon node so the CSS
  placeholder renders; do not use an inline `onerror` string (CSP friendly and
  testable).

## Implementation notes

Implemented on branch `step/M12-08-js-apps`. No schema change, so no
legacy-import parity mapping. All catalog keys already existed in
`internal/browser/intl/locales/en.json`, so R4 needed no edits.

- R1 state/actions live in `internal/server/embed/shell/state.js`
  (`initialState` fields `appsLoaded`, `apps`, `appWarnings`, `appAction`,
  `packageErrors`, `installGlobal`, `installing`, plus the message handlers
  `AppsLoaded`, `AppsForbidden`, `EditAppAction`, `EditInstallGlobal`,
  `InstallPackageStarted`/`Succeeded`/`Failed`, `UninstallPackageFailed`,
  `PackageUninstalled`; exported actions `loadApps`, `editAppAction`,
  `toggleInstallGlobal`, `createGrainFromApp`, `installPackageFile`,
  `uninstallPackage`, and `isAdminSession`). The view is
  `internal/server/embed/shell/views/apps.js` (route `apps`, cached per
  document, side-effect-imported from `main.js`, with the change-triggered
  upload handler and `UninstallPackage` dispatch handler; the `BootstrapLoaded` app-list load is registered in this module so
  importing other feature modules does not trigger it). `createGrainFromApp`
  uses `packages[0].id` and the clamped selection and delegates to M12-05's
  `createGrain`.
- Interpretations/notes (no user-facing deviation from the Goal):
  1. R1's open question for a failed upload ("reload loadApps? keep the old
     list") is resolved by keeping the old list and appending the server error
     without a reload; a successful upload (including `unchanged: true`)
     reloads `loadApps` and clears the file input.
  2. Two additive state fields support the requirements: `appsForbidden` (set
     by a 403 from `GET /shell/api/apps`; the view shows `apps.visitor_notice`
     and the request is not retried or reported as an error) and
     `appsUploadReset`, a counter bumped on install success so the view clears
     the retained file input without recreating it. Visitors (`!hasUser`) make
     no request at all.
  3. The upload controls (label, `input[type=file][name=package]`, admin-only
     `label`/`input[name=install-global]`, loading paragraph and `.app-list`)
     are built once per document view and reused across renders; cards are
     reconciled per app key, with legacy key-less apps keyed by their first
     package id so their `span.app-icon.app-icon--missing` card still renders.
     A `.app-list-loading` paragraph shows `common.loading` until `appsLoaded`.
  4. The admin checkbox is rendered only for `isAdmin || hasAdmin`, and
     `global=true` is sent only when `installGlobal && isAdminSession`; `force`
     is never sent. Uninstall refusals (`200 {"ok":false,"reason"}`) stay
     inline in `.error-notice.app-uninstall-error` and do not refresh; a
     transport/500 error becomes a top-level `errors` entry.
  5. The icon fallback uses an `error` listener on the `img.app-icon` node
     (adds `app-icon--missing`, removes `src`), not an inline handler.
- Tests: `internal/server/embed/jstest/apps.test.js` has seven tests covering
  the fixture render (warning item, three cards, icons and error fallback,
  unknown/legacy titles, versions text, action label three-way rule,
  per-version uninstall buttons, loading state, node identity), selection
  clamp/drop rules, visitor notice with no request plus non-retried 403, create
  posts newest package and selected action index, uninstall refusal inline
  versus success refresh, upload raw body with admin-only `global`/CSRF/clear/
  reload and failure keeping the list, and in-flight disable. RED was proven
  by nine compiling mutations (non-admin `global` gate, uninstall refusal
  branch, warning class, newest-vs-oldest package, visitor notice, 403
  special-case, input clear, post-upload reload, selection upper clamp); each
  failed the expected test and was restored.
- DoD: `./scripts/run-js-tests.sh` (56 tests),
  `./scripts/run-tests.sh -count=1 -timeout 30m`, `make build` and
  `./scripts/doc-check.sh` pass. On this host the Go `internal/server/main`
  package exceeded `go test`'s default 10m package timeout (the pure-Go
  xz-decoding install test alone takes ~1.5 min; the package run took over
  10 minutes), so the suite was run with the forwarded `-timeout 30m` flag and
  every package passed. The manual browser smoke test was not run (no dev
  server/browser); the page is covered by the JS tests. `M12-09` and `M12-10`
  have since been implemented, as have `M12-11` and `M12-12`; `M12-13` has
  since been implemented, and `M12-14` followed; `M12-15` has since been
  implemented; `M12-16` has since been implemented, and `M12-17` has since been
  implemented. `M12-18` has since been implemented; it shares `installGlobal`
  and calls `loadApps` after a successful market install. `M12-19a` and
  `M12-19b` have since been implemented (the published-sites and API-token
  pages reuse the existing JSON routes); `M12-21` and `M12-22` followed and
  closed the M12 plan.
