# M12-06 - Add JS open-grain tabs, iframes, tab persistence and backup/restore

Milestone: M12 - JavaScript web client migration
Plan item: M12.6
Depends on: M12-05
Blocks: M12-10, M12-17
Size: one to two days
Status: planned

## Context

The wasm shell keeps opened grains as persistent tabs and iframes:

- `internal/browser/main/model.go` defines `OpenGrain` (`DomIndex`, `Path`,
  `ReloadCount`, sharing/debug/usage fields), `GrainDomOrder`
  (`poolslice.PoolSlice[types.GrainID]`) and the comment that iframes must
  never change order or be detached from the DOM, or they reload and lose
  state. Slots are rendered as `dummyNode` (`div.dummy-node`) and hidden with
  CSS (`display: none`) using the `grain-iframe--inactive` class.
- `internal/browser/main/view_grains.go` builds `viewGrainIframe`: URL
  `scheme://ui-<subdomain>.<host>/_sandstorm-init` with query parameters
  `sandstorm-sid=<SessionToken>`, `path=/<path or "/">`,
  `sandstorm-tab=<tabID()>` and, when `ReloadCount > 0`,
  `sandstorm-reload=<ReloadCount>`; `title` is `grain.iframe_title` with the
  grain title/id; class `grain-iframe` plus `grain-iframe--inactive` when not
  focused; `viewOpenGrain` renders the `.open-grain-tab` title row, close
  button, focused-only menu (`viewOpenGrainMenu`: share, settings, backup
  download, debug log toggle, restart, trash, update when available) and rename
  form; `viewRestoreBackupForm` renders the backup upload control.
- `internal/browser/main/tabstate.go` persists open tabs in `localStorage`
  under `tempest-open-grains` (see `internal/common/tabstate/tabstate.go`:
  `StorageKey = "tempest-open-grains"`, version 1, max 100 tabs, max path 2048,
  max bytes 256K, `Sanitize`/`Encode`/`Decode`/`Filter`/`ChooseFocus`/
  `ShouldSave`). `internal/browser/main/tabid.go` stores the per-tab id in
  `sessionStorage` under `tempest-tab-id` (16 random bytes base64url, 22 chars,
  validated as base64url 16..64 with no CR/LF) and passes it to the iframe.
- `messages_grains.go` handles `Navigate` for `grain/<id>/<path>`,
  `FocusGrainPath`, `CloseGrain`, `GrainsSynced` (restores persisted tabs once
  after the first snapshot, filtered to visible grains, adopts a saved focus
  only when the current focus is the initial grain list), `RestoreBackupFile`
  (`fetch("/grain/restore", {method:"POST", headers:{"Content-Type":"application/zip"}, body: File})`,
  then resync on success / show response text on failure). The backup download
  link is `/grain/<id>/backup`.

## Goal

The JS shell opens grains in persistent tabs with stable never-recreated
iframes, restores the saved open-tab list after the first grain snapshot,
handles `#/grain/<id>[/path]` deep links and focus, provides the open-grain
menu and rename form, and supports backup download and raw-zip backup restore
upload, with the same URL/query parameters and DOM invariants as the wasm
shell.

## Requirements

R1. Add `internal/server/embed/shell/tabs.js` implementing the pure logic from
   `internal/common/tabstate/tabstate.go` and `tabid.go`:
   - constants matching the Go package (`tempest-open-grains`, version 1, max
     100 tabs, max path 2048, max bytes 262144, tab id key `tempest-tab-id`);
   - `validGrainID(id)` (22-char unpadded base64url decoding to 16 bytes),
     `normalizePath`, `sanitize`, `encode`, `decode` (malformed/oversize/wrong
     version -> empty state), `filter(state, visibleSet)`, `chooseFocus`,
     `shouldSave(openCount)`;
   - `tabID()` reads/creates the sessionStorage value using
     `crypto.getRandomValues(new Uint8Array(16))` and base64url encoding; keep
     the same validation; accept an injected storage/crypto in tests to avoid
     globals (with a browser default).
   Unit-test these against every case in `internal/common/tabstate/tabstate_test.go`
   and `internal/browser/main/tabid_test.go` (translate the test tables to JS).

R2. Extend state for open grains:
   - `openGrains[id] = {domIndex, path:"", reloadCount:0, debugLogOpen:false,
     ...}`; a `GrainDomOrder` array with placeholder slots (`""`/null) that
     never shrinks except on explicit close (match `PoolSlice` semantics:
     reuse the first empty slot, append otherwise).
   - `focusGrain(id)`, `focusGrainPath(id, path)`, `closeGrain(id)` update
     focus/openGrains/dom order and persist via `tabs.js` after the first
     snapshot (`tabStateReady` gate, as `GrainsSynced`).
   - On the first successful `GET /shell/api/grains` after boot, restore saved
     tabs filtered to visible grains; if the current route is the default
     grain list, adopt the saved focused grain; do not override an explicit
     hash route. Persist the filtered list back (`persistOpenTabs`; write only
     when the tab list changed or on `pagehide`, matching
     `persistOpenTabs`/`ShouldSave`).
   - Register a `pagehide` listener with `addWindowListener("pagehide", ...)`
     from `state.js` (installed once by `main.js`) that flushes the current tab
     state (guard: only if `tabStateReady`).

R3. Render open-grain UI:
   - Open-grain sidebar tabs (`viewOpenGrain`): `li.open-grain-tab` with
     `open-grain-tab--focused`/`--unfocused`, title link to `#/grain/<id>`,
     `.close-button` with `aria-label` (`grain.close`) and text `grain.close`;
     focused tab shows the menu (`viewOpenGrainMenu` items/classes: share
     `#/share-grain/<id>`, settings `#/grain-settings/<id>`, backup link
     `/grain/<id>/backup`, debug log toggle button, restart, trash, update
     badge/button) and rename form (`input[name=title]`, placeholder
     `grain.rename_placeholder`, `input` handler updates `renameInput`,
     button disabled when trimmed empty, click calls rename endpoint).
   - Grain iframes: render one `<iframe>` per `GrainDomOrder` slot (dummy
     `div.dummy-node` for empty slots) inside `.main-ui__content` after page
     content. **Never recreate an iframe whose slot already has the same
     grain:** update its `src`, `title` and class in place when `path`,
     `reloadCount`, session token, focus or title change. The `src` URL is
     exactly the `viewGrainIframe` formula with `URL`/`URLSearchParams`
     (`scheme` from `location.protocol`/`ServerAddr.TLS`, host
     `ui-<subdomain>.<host>`, path `/_sandstorm-init`); encode query
     parameters like Go's `url.Values.Encode` (sorted keys, URL-encoded).
     Class `grain-iframe`; add `grain-iframe--inactive` unless the current
     focus is open grain/share grain and this id is focused. Title uses
     `grain.iframe_title` with grain title or id.
   - `#/grain/<id>` opens/focuses the grain at the root path; `#/grain/<id>/<path>`
     sets `path` (left-trimmed) and focuses; `#/` and `#/grains` show the
     grain list; `#/trash` renders trash; `#/share-grain/<id>` and
     `#/grain-settings/<id>` focus the grain but their page views arrive in
     M12-10/M12-12 (show a loading/placeholder and keep the iframe alive as
     the old `Focus.HasGrain` rule does: share and open-grain focus display
     the iframe; settings acts like a page, so check `view.go`'s
     `HasGrain`/iframe class rule and mirror it).

R4. Backup/restore UI:
   - `viewRestoreBackupForm` on the grain list when `hasUser`: label
     `grain.restore_backup`, file input `name="grain-backup"`,
     `accept=".zip,application/zip"` if the old shell has an accept attribute
     (match it); on change, `POST /grain/restore` with raw File body and
     `Content-Type: application/zip`, `credentials: "same-origin"`; 2xx ->
     reload grains; non-2xx -> read body text, trim, use as error reason
     (fallback `errors.restore_failed`); network error uses
     `errors.restore_request_failed`.
   - The backup download is an ordinary `<a href="/grain/<id>/backup">` in the
     open-grain menu labelled `grain.download_backup`; no JS fetch.

R5. Tests in `internal/server/embed/jstest/tabs.test.js` and
   `open_grains.test.js`:
   - tab state encode/decode/sanitize/filter/chooseFocus cases from the Go
     tests; oversize/wrong-version/malformed input -> empty;
   - tabID validation/creation with injected crypto/storage;
   - opening a grain creates a slot, closing removes it, reopening reuses slot
     0 without disturbing another open grain's iframe node (assert object
     identity in the DOM stub);
   - iframe URL contains `sandstorm-sid`, `path`, `sandstorm-tab` and
     `sandstorm-reload` exactly when expected, with sorted/encoded query;
   - deep link `#/grain/<id>/sub/page` focuses and sets path;
   - tab restore after first snapshot drops ids not in the snapshot and keeps
     an explicit deep link's focus;
   - restore upload calls `/grain/restore` with raw body/header and maps success
     and failure messages.

## Design

Keep a Map/object of iframe elements by slot index (not by grain id) and
update nodes in place in the render pass; when a slot is emptied it renders a
`dummy-node` div and the iframe element for the closed grain may be removed
(the old shell allowed remove on explicit close). The DOM slot list is stable:
never splice the array except on close. This preserves iframe browsing state
and focus, and keeps the existing CSS (`.grain-iframe--inactive`) working.

Tab persistence uses the browser `localStorage`/`sessionStorage` directly from
`main.js`, with `tabs.js` pure functions taking storage as a parameter so Node
tests need no globals. Use the exact JSON field names `v`, `focused`, `tabs`
(`id`, `path`) from `tabstate.State` so current users' saved lists keep
working; the storage key must stay `tempest-open-grains`.

## Steps

1. Add `tabs.js` and its tests (port the Go test tables).
2. Extend state and router for open grains/focus/close/restore/pagehide.
3. Implement the open-grain view/menu/rename form and iframe rendering; wire
   backup download and restore upload.
4. Add the JS tests and run `scripts/run-js-tests.sh`.
5. Manually verify (if a browser/dev server is available) that opening two
   grains, switching tabs and renaming one does not reload the other iframe;
   record the check. Run the Definition of done, commit on
   `step/M12-06-js-open-tabs`, flip the index row, merge to `main`.

## Tests

JS: `tabs.test.js`, `open_grains.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or explicitly noted as not run (covered by JS tests).
- Commit `M12-06: add JS open-grain tabs, iframes, tab persistence and backup/restore`
  on branch `step/M12-06-js-open-tabs`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- An iframe node must never be recreated on a state change that leaves the
  slot assigned to the same grain; only changing `src` reloads the app. In
  the DOM stub, keep `appendChild` returning/storing the node so tests can
  assert identity.
- Query encoding: Go's `url.Values.Encode` sorts keys and percent-encodes;
  use `URLSearchParams` and verify its output in tests. `sandstorm-reload`
  must be omitted when `reloadCount == 0`.
- `sandstorm-sid` is a bearer session token for the grain iframe; never put it
  in DOM text/attributes other than `src`, never log it, and do not include it
  in error messages.
- The persisted list is user-modifiable: run `sanitize`/`filter`/`validGrainID`
  before using a stored id in a map key or URL (same rule as `tabstate`).
- Restoring saved tabs must happen once, after the first snapshot; a later
  resync must not reopen a tab the user closed.
- `pagehide` flushing must not run before the first snapshot (`tabStateReady`),
  or a deep link loading before the list erases the stored tabs.
