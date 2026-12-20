# M12-05 - Build the JS grain list, trash and lifecycle pages

Milestone: M12 - JavaScript web client migration
Plan item: M12.5
Depends on: M12-03, M12-04
Blocks: M12-06, M12-12, M12-13, M12-15
Size: one to two days
Status: implemented

## Context

M12-03 provides the JS shell core (state, router, views, API client, i18n,
a11y): add handlers with `registerMessage` and pages with `registerRoute` from
`state.js`; `api.js` exports `apiFetch`; the core view already renders the
sidebar, banners and placeholder pages. M12-04 provides `GET /shell/api/grains`
(live + trashed snapshot) and the
lifecycle endpoints (`POST /shell/api/grains`, `/{id}/rename`, `trash`,
`restore`, `delete`, `restart`, `update-app`).

The Go shell's grain-list behaviour is in:

- `internal/browser/main/messages_grains.go`: `UpsertGrain`, `ClearGrains`,
  `TrashGrain` -> `GrainTrashed` (moves to trash map, closes the tab, resyncs),
  `RestoreGrain` -> `GrainRestored` (moves back, resyncs), `DeletePermanently`
  -> `GrainPurged`, `RenameGrain` -> `GrainRenamed` (updates title in place
  and **does not resync**), `UpdateGrainApp` -> `GrainAppUpdated` (updates
  local version, bumps iframe reload counter, resyncs).
- `internal/browser/main/view_grains.go`: `viewGrain` (title link to
  `#/grain/<id>`, update badge/button with confirm text), `viewTrash` and
  `viewTrashedGrain` (restore and delete-forever buttons, confirm texts),
  `viewGrainUpdateBadge` (available button vs unavailable explanation).
- `internal/browser/main/view.go`: grain list focus sorts grains by title and
  wraps them in `viewNavLinks`; the sidebar's Trash link shows the count; the
  `#/trash` route renders the trash page; `#/grains` renders the grain list
  (the default route after login).
- Strings/confirmations use catalog keys: `grain.update_to`,
  `grain.update_unavailable`, `grain.update_confirm`, `grain.trash_confirm`,
  `grain.delete_forever_confirm`, `grains.trash_empty`, `grains.trash_help`,
  `common.trash`, `common.restore`, `grain.delete_forever`, etc.

The existing HTTP backup endpoints are wired in M12-06; this step only covers
list/trash and the lifecycle mutations.

## Goal

With `WEBUI_SHELL=js`, the shell loads the grain snapshot after bootstrap,
renders the grain list and trash page with the same class names/links/texts as
the wasm shell, creates grains from the Apps page endpoint (exposed as a state
action for M12-08), renames, trashes, restores, permanently deletes, restarts
and updates grains, and refreshes the snapshot when the server state changed
(but not after a rename).

## Requirements

R1. Extend `state.js` with grain state and handlers:
   - `grains` object keyed by id, `trashedGrains` keyed by id, `focusedGrain`,
     `openGrains` (minimal entry for now: `{domIndex, path:"", reloadCount:0}`;
     M12-06 fills the iframe UI), `grainListLoaded` flag.
   - `loadGrains` action calls `GET /shell/api/grains` and replaces both maps
     (replaces state atomically; later steps keep open-tab/diagnostic state
     keyed by id).
   - `createGrain(pkgId, actionIndex)` calls `POST /shell/api/grains`; on
     success merges the returned `grainDTO` into `grains` and navigates to
     `#/grain/<id>` when that route exists (M12-06); on error appends an error.
   - `renameGrain(id, title)`, `trashGrain(id)`, `restoreGrain(id)`,
     `deleteGrain(id)`, `restartGrain(id)`, `updateGrainApp(id)` call the
     matching endpoints; on success apply the same local updates as the Go
     `Update` handlers: rename trims and clears the draft without a snapshot
     reload; trash moves to `trashedGrains`, closes the open tab, then
     `loadGrains`; restore moves back then `loadGrains`; delete removes from
     trash then `loadGrains`; update clears the badge, bumps the open grain's
     reload count, then `loadGrains`; restart bumps `reloadCount` (M12-06
     uses it for the iframe URL).
   - Server `ok:false` responses for `update-app` append their message to the
     error list (not the generic request error). Treat HTTP 4xx/5xx JSON errors
     the same way as other bridge errors.

R2. Add/port views (use `views/grains.js` or extend the core view module; keep
   the existing class names exactly):
   - Grain list page (`#/grains` and default focus): heading/nav links, one
     `<span class="grain-list-item">` per grain sorted by title, containing
     `<a href="#/grain/<id>">title</a>` and, when `updateAvailable`, either a
     `<button class="grain-update-badge grain-update-badge--available">`
     labelled with `grain.update_to` (with `grain.update_confirm` invocation)
     or a
     `<span class="grain-update-badge grain-update-badge--unavailable">`
     labelled with `grain.update_unavailable`.
   - Trash page (`#/trash`): empty message `grains.trash_empty` or a
     `<ul class="nav-links">` of `<li class="trashed-grain">` entries with
     `<span class="trashed-grain__title">`, a restore `<button>` and a
     `<button class="trashed-grain__delete">`; use `window.confirm` with the
     catalog texts before delete (and before update/trash where the old shell
     does).
   - Sidebar counts: the Trash link label uses `nav.trash_count` with the
     number of trashed grains; the active grain nav list is finalised in
     M12-06.
   - Loading/error states: before the first snapshot shows a loading text
     (`common.loading`); a failed snapshot appends an error and keeps prior
     state if any.

R3. Keep the rendering update-in-place contract: do not rebuild the whole
   `<body>` on each state change; update the grain list/trash containers and
   sidebar counts in their existing nodes. Text from app/grain titles is
   untrusted: assign with `textContent`, never `innerHTML`.

R4. Add JS tests in `internal/server/embed/jstest/grains.test.js` against the
   DOM stub and a fake API:
   - snapshot -> sorted grain list, update badge button vs unavailable text;
   - empty trash message and populated trash row buttons;
   - rename trims and updates without calling `GET /shell/api/grains`;
   - trash/restore/delete/update call the right endpoint and refresh;
   - a failed request appends the server error message;
   - `createGrain` merges the returned DTO and exposes the grain.

R5. No changes to `/shell/api/grains` needed unless a missing field is found;
   if a field is missing, add it in the bridge with a Go test rather than
   deriving it in JS.

## Design

The snapshot is treated as the single source of truth on page load and after
mutations other than rename. Local mutations apply optimistic/known state
immediately so the UI does not flash the old title, then refresh only where
the server can have changed the list/version (trash, restore, delete, update).
Use a `Message` style dispatch equivalent to the old `Update` methods so later
steps can attach more handlers without touching the snapshot code.

`window.confirm` is a browser modal; tests inject a `confirm` stub on the DOM
stub and assert the text came from the catalog. Do not replace confirmation
with in-DOM dialogs (the old shell uses `confirm` for these actions).

## Steps

1. Extend `state.js` with the grain data and actions.
2. Implement the list/trash views and wire them into the router; add sidebar
   counts.
3. Add `jstest/grains.test.js`; run the JS suite.
4. Manually smoke-test list/rename/trash/restore/delete with
   `WEBUI_SHELL=js` if a dev server is available; record the check in the
   commit message.
5. Run the Definition of done, commit on
   `step/M12-05-js-grain-list`, flip the index row, merge to `main`.

## Tests

JS: `grains.test.js`. Existing Go tests must keep passing (the bridge is
unchanged except for any missing field).

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- Manual smoke check (if a dev server/browser is available) recorded; if not,
  state "manual browser check not run, covered by JS tests" in Implementation
  notes/commit message.
- Commit `M12-05: add JS grain list, trash and lifecycle UI` on branch
  `step/M12-05-js-grain-list`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- `renameGrain` must not reload the snapshot: a snapshot mints a new grain
  session token and changes the iframe URL (the M1-01 bug). Update the title
  in the local grain object and keep the existing token.
- Trash/restore/delete hit the server before changing the lists; a refused
  request must leave the current list visible and add the error.
- `update-app` returns HTTP 200 with `ok:false` and a message for intentional
  refusals; do not treat that as a transport failure or retry.
- Grain titles and app-provided strings must go through `textContent`; the
  old shell used `builder.T`, which was text-only. Never interpolate into HTML.
- Keep the `#/grains` list sorted by title using the same tie-break as the old
  shell (map iteration was sorted with `slices.SortOn` by title; sort by title
  then id for stability).

## Implementation notes

- `internal/server/embed/shell/state.js` now holds the grain state and actions:
  `grains`/`trashedGrains` (objects keyed by id), `openGrains`, `focusedGrain`,
  `grainListLoaded`, and `loadGrains`, `createGrain`, `renameGrain`,
  `trashGrain`, `restoreGrain`, `deleteGrain`, `restartGrain`,
  `updateGrainApp`. Message handlers (`GrainsLoaded`, `GrainCreated`,
  `EditGrainTitle`, `GrainRenamed`, `GrainTrashed`, `GrainRestored`,
  `GrainPurged`, `GrainRestarted`, `GrainAppUpdated`) perform the local updates;
  each action awaits its POST and then refreshes only where required. Rename
  trims and clears `renameInput` without reloading the snapshot; trash moves the
  grain to `trashedGrains`, closes its `openGrains` entry, leaves a focused
  grain page for `grains`, then reloads; restore/delete/update clear or update
  locally and reload; restart only bumps `reloadCount`. `update-app` HTTP 200
  with `ok:false` dispatches `AddError` with the server's message and does not
  refresh or retry.
- `internal/server/embed/shell/views/grains.js` registers `#/grains` and
  `#/trash` with `registerRoute` (per-document cached view instances) and loads
  the first snapshot from a `BootstrapLoaded` handler when a session exists.
  `main.js` side-effect-imports the module so the routes register at boot. The
  grain list is `<div><p class="grain-list-loading">...</p><nav><ul
  class="nav-links">` with `<li><span class="grain-list-item"><a
  href="#/grain/ID">title</a>` plus either a
  `button.grain-update-badge.grain-update-badge--available` (confirmed with
  `grain.update_confirm`, then dispatches `UpdateGrainApp`) or a
  `span.grain-update-badge.grain-update-badge--unavailable`. The trash page is
  `div.trash-grain-list` with `h2` (`common.trash`), loading/empty/help
  paragraphs and `ul.nav-links` of `li.trashed-grain` rows (title span,
  restore button, `button.trashed-grain__delete` confirmed with
  `grain.delete_forever_confirm`). Rows are reused by grain id and text/attrs
  update in place; dynamic strings use `textContent` only.
- Deviations: (1) the trash page adds classes `.trash-loading`,
  `.trash-empty`, `.trash-help` and a loading state before the first snapshot;
  (2) the trash list is sorted by title then id (the Go shell sorted title only,
  ties unspecified); (3) `createGrain` navigates to `#/grain/<id>` only once the
  `grain` route view exists (M12-06), as R1 allows; (4) an empty trash renders
  the empty text in a paragraph rather than a bare text child; (5) the sidebar
  trash count remains the `shell.js` rendering from M12-03 (`nav.trash_count`
  over `Object.keys(trashedGrains).length`).
- Tests: `internal/server/embed/jstest/grains.test.js` (9 tests, 30 total JS)
  with an in-memory fake bridge: sorted list and badge variants, loading state,
  confirmations and stable row/link nodes across renders, empty/populated
  trash rows and delete confirmation, rename trim without a GET,
  trash/restore/delete endpoint+refresh pairing and open-tab close, restart
  bump without refresh, update refresh/clear, `ok:false` refusal message,
  failed requests keeping the prior list, `createGrain` DTO merge and
  `BootstrapLoaded` initial load. RED proven by two mutations (rename trim
  removed; trash refresh removed) and restored.
- DoD: `./scripts/run-js-tests.sh`, `./scripts/run-tests.sh -count=1`,
  `make build` and `./scripts/doc-check.sh` pass. Manual browser check not run
  (no dev server/browser), covered by the JS tests. No schema/capnp change, so
  no legacy-import parity mapping.
