# M12-10 - Build the JS grain panels and grain settings page

Milestone: M12 - JavaScript web client migration
Plan item: M12.10
Depends on: M12-06, M12-09
Blocks: M12-20
Size: one to two days
Status: implemented

## Context

M12-09 provides the bridge endpoints:
`GET /shell/api/grains/{id}/debug-log?sinceSeq=N`,
`GET /shell/api/grains/{id}/usage`,
`GET /shell/api/grains/{id}/capabilities`, and
`POST /shell/api/grains/{id}/capabilities/revoke`.
M12-06 provides open-grain tabs, the menu and iframe lifetime.

The Go views/behaviour are:

- `internal/browser/main/messages_grains.go`:
  `ToggleDebugLog` opens/closes the panel and fetches lines from `sinceSeq 0`;
  `PollDebugLog` every 2 s while open with an `epoch` that changes on open/close
  (stale replies dropped), keeps at most `debugLogMaxDomLines = 2000` lines;
  `loadCapabilities` loads offered/saved when the settings page opens, after
  a deep link resolves the grain, and after a successful revoke; `RevokeCapability`
  takes `Prefix`/`Label`, shows a confirm modal, then calls the endpoint and
  reloads on ok or shows the message inline.
- `internal/browser/main/view_grains.go`: `viewGrainUsagePanel` (format bytes
  `< 1 MiB` as KiB, else `%.1f MiB`; CPU `%.1fs`; cpu limit `%.0f%%` or
  `grain.unlimited`; pids/disk rows; unavailable banner; memory peak/breakdown/
  limit-hit rows only when their values are nonzero; classes `grain-usage`,
  `grain-usage__row`, `grain-usage__breakdown`, `grain-usage__limit-hit`,
  `grain-usage__unavailable`); `viewDebugLogPanel` (header, copy button,
  `.debug-log-output` with one `.debug-log-line.debug-log-line--<stream>` per
  line or a `--empty` placeholder, local time `HH:MM:SS <stream>: <text>` when
  time is present else `<stream>: <text>`, scroll to bottom after render,
  copy-all joins the rendered lines with `\n`); `viewGrainSettings`/
  `viewOfferedCapabilities`/`viewSavedCapabilities` (tables with the exact
  classes/headers/rowspans and `capabilityKindText` mapping
  `grainObject`/`grainView`/unknown); the revoke confirmation modal in
  `view_dialogs.go`.
- `internal/browser/main/model.go`: `GrainSettingsState`, `GrainUsage`,
  `DebugLogLine`, `GrainOfferedCapability`, `GrainOfferedTag`,
  `GrainSavedCapability`.

## Goal

With `WEBUI_SHELL=js`, the focused grain shows the live usage panel and an
openable debug log panel (polling, epoch guard, copy/scroll), and the grain
settings page lists offered/saved capabilities, opens the revoke confirmation
modal (with Escape/Tab focus handling), revokes and refreshes, with identical
labels/classes/formatting.

## Requirements

R1. Debug log panel:
   - Add open-grain state `debugLogOpen`, `debugLog`, `debugLogNextSeq`,
     `debugLogEpoch` (epoch increments on every open/close toggle).
   - Toggle button in the focused tab menu labelled `grain.debug_log` (or the
     existing key; check `viewOpenGrainMenu`) calls
     `GET /shell/api/grains/{id}/debug-log?sinceSeq=0` on open, appends/keeps
     max 2000 lines (drop oldest), stores `nextSeq`, then schedules a 2 s poll
     while open using the captured epoch; a reply with a stale epoch is
     ignored; closing clears the poll (epoch change) and hides the panel.
   - Render `.debug-log-panel` with header (`h3` `grain.debug_log`, `button
     .debug-log-panel__copy` labelled `common.copy`), `.debug-log-output` with
     lines; local time formatting `HH:MM:SS` (24h) from Unix ms; copy writes
     the joined text using `navigator.clipboard.writeText` when available
     (fallback `document.execCommand("copy")` via a temporary textarea, as
     `copyTextToClipboard` does; guard absent APIs).
   - Scroll `.debug-log-output` to the bottom after the render that changed
     lines (defer with `setTimeout(0)` or equivalent); do not scroll when no
     new lines arrived.
   - Empty state uses `grain.no_output` with class
     `debug-log-line debug-log-line--empty`.

R2. Usage panel:
   - When a grain becomes focused/opened (`#/grain/<id>`, including via an
     activity link path, and restore of a focused tab), fetch
     `GET /shell/api/grains/{id}/usage` immediately and poll every 5 s while
     that grain is focused; use a per-grain/epoch guard so a reply after focus
     moved or the grain closed is dropped, and avoid starting two chains for
     the same focus (the old shell uses `UsagePolling`/`UsageEpoch`).
   - Stop polling when focus leaves the grain page (or the grain closes).
   - Render `viewGrainUsagePanel` equivalent: format bytes, CPU seconds and
     percentage, pids, disk row (including over-quota/enforced text keys),
     unavailable `${grain.cgroup_unavailable}`, memory peak/breakdown/limit
     rows only when nonzero; all class names and text keys as above.
   - `sampledAt` from the DTO is optional for display; keep the old panel
     fields (the old view does not show sampledAt).

R3. Grain settings page (`#/grain-settings/<id>`):
   - On route enter (and when a deep link's grain arrives from the snapshot)
     load `GET /shell/api/grains/{id}/capabilities`; state
     `loaded/loadFailed/error/offered/saved/confirm`.
   - Render the heading `grain.settings_title` with the grain title (fallback
     id), `.grain-settings`, `.grain-settings__error role="alert"` when an
     error is set, loading text while not loaded, and the two sections:
     offered table (empty `capabilities.offered_empty`; rows per descriptor/
     tag with interface name or `capabilities.unknown_interface`, `code` tag
     id, details lines for canonical URL/auth/oauth scopes/no scopes/unreadable
     or `capabilities.no_details`, quality cell with `rowspan` on the first tag
     row; table class `capabilities-table`, wrapper
     `grain-settings__table-scroll`, section `grain-settings__section` with
     `h3` headers); saved table (empty `capabilities.saved_empty`; columns
     `capabilities.label`, `type`, `source`, `saved_at`, `actions`; label
     fallback `capabilities.unlabeled`, source fallback `capabilities.no_value`,
     date `YYYY-MM-DD` or `capabilities.no_value`, kind mapping, revoke button
     with `aria-label` `capabilities.revoke_aria` and text `capabilities.revoke`).
   - Clicking revoke opens the in-shell confirmation modal (not `confirm()`,
     matching the old M8-02 dialog): `.modal-dialog` with
     `role="dialog"`, `aria-modal="true"`, `aria-label`, content naming the
     capability label, confirm and cancel buttons; cancel closes; Escape closes
     (the existing global handler must dispatch a close message); confirming
     posts `{"tokenHashPrefix": base64url(prefix)}` to the revoke endpoint;
     `ok:true` reloads capabilities and closes; `ok:false` shows the message
     inline (and closes or keeps the modal as the old view does; mirror it);
     transport failure shows inline.
   - Focus management: use the M12-03 focus trap; the modal must be detected
     by `a11y.js` as `.modal-dialog`; no autofocus for offer dialogs is not
     relevant here; restore focus to the revoke button after close.

R4. Tests in `internal/server/embed/jstest/grain_panels.test.js`:
   - usage formatting rows for MiB/KiB, CPU %, unlimited values, unavailable
     banner, zero/absent detail rows omitted;
   - debug log open/poll/close epoch discard, max 2000 lines, line
     formatting and copy text, empty placeholder;
   - settings offered/saved tables with fixture DTOs and rowspan/quality;
   - revoke modal open/cancel/confirm, endpoint payload base64url, ok/refusal
     handling, reload after ok.

## Design

Use per-panel polling helpers with an epoch captured at start. `setTimeout` is
available in both browser and the Node DOM stub (tests inject a fake timer or
call the poll function directly). Do not use `setInterval`: the old shell
schedules the next poll only after the previous reply, which prevents overlap;
mirror that with `setTimeout` chained on completion and stop when the epoch
changed or the panel closed.

Keep the formatting helpers pure (bytes, CPU, timestamps, kind label) in
`views/format.js` so they are easy to unit-test without DOM.

## Steps

1. Add the pure formatters and debug-log/usage state + polling helpers.
2. Implement the debug log and usage views and menu wiring.
3. Implement the grain settings page and revoke modal; wire the route.
4. Add `grain_panels.test.js`; run the JS suite.
5. Manually smoke-test (if available): open a grain, see usage, open debug log,
   open settings and revoke; record the check. Run the Definition of done,
   commit on `step/M12-10-js-grain-panels`, flip the index row, merge to `main`.

## Tests

JS: `grain_panels.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-10: add JS grain usage, debug log and settings pages` on branch
  `step/M12-10-js-grain-panels`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- The debug log poll must not overlap: schedule the next poll only after the
  current request resolves, and check the captured epoch before applying the
  result. The old shell's bug class (a released capnp result read after
  release, fixed in M11-01) has no analogue in JSON, but stale replies still
  mix panels if the epoch is not checked.
- Usage polling must not start a second chain on every render. Start it only
  on focus/deep-link transitions and keep the epoch guard; stop when focus
  leaves.
- The settings route (`#/grain-settings/<id>`) focuses the grain but the old
  `Focus.HasGrain()` returns false for it: the iframe is hidden with
  `grain-iframe--inactive` while the settings page is shown. Match that.
- `tokenHashPrefix` in JSON is unpadded base64url; do not use `btoa` on an
  arbitrary string and do not add padding differently on the way back.
- Capability labels are app-provided; render with `textContent` only. The
  `aria-label` concatenation must also escape safely via the DOM attribute API.
- The revoke button is inside a modal-managed page; when the modal opens, the
  global Escape handler must close this modal (extend the `modalKey` mapping
  for `FocusGrainSettings` + `confirm`, mirroring `a11y.go`).

## Implementation notes

- Added `internal/server/embed/shell/views/format.js` with the pure
  formatters (`formatBytes` MiB/KiB, `formatCPUSeconds`, `formatCPUPercent`,
  `formatDebugLogTime` local 24-hour HH:MM:SS, `debugLogLineText`,
  `formatUnixDate` local YYYY-MM-DD, `capabilityKindText`), and
  `internal/server/embed/shell/views/grain_panels.js` with `createUsagePanel`,
  `createDebugLogPanel`, `debugLogCopyText`, `copyTextToClipboard` (Clipboard
  API with temporary-textarea `execCommand("copy")` fallback guarded for
  absent APIs), `createGrainSettingsView` and the registered
  `grain-settings` route (per-document view cache). `main.js` side-effect
  imports the module; `open_grains.js` imports the two panel builders and
  renders them inside the focused tab after the rename form (reconciling row
  children in place so the rename input keeps focus while a panel appears).
- `state.js` gained the open-grain fields `debugLog`, `debugLogNextSeq`,
  `debugLogEpoch`, `usage`, `usageLoaded`, `usageEpoch`, `usagePolling` (and
  the existing `debugLogOpen`), the expanded `grainSettings` state
  (`grainId`, `loaded`, `loadFailed`, `loading`, `error`, `offered`, `saved`,
  `confirm`), and the actions/handlers for debug log (`toggleDebugLog`,
  `fetchDebugLog`, `pollDebugLog`, `DebugLogLines`, 2 s poll after each reply
  with captured epoch/sinceSeq, max `DEBUG_LOG_MAX_LINES = 2000` dropping
  oldest, stale epoch dropped), usage (`fetchGrainUsage`, `pollGrainUsage`,
  `GrainUsageReceived`, 5 s poll after each reply, start on grain focus, tab
  restore and snapshot arrival, epoch bump on focus, stop when focus leaves),
  and capabilities (`loadCapabilities`, `revokeCapability`,
  `CapabilitiesLoaded`, `CapabilitiesLoadFailed`, `RequestRevokeCapability`,
  `CancelRevokeCapability`, `ConfirmRevokeCapability`,
  `CapabilityRevokeResult`; `ok:true` reloads, `ok:false`/transport failure
  sets the inline error, mirroring the wasm shell). `Navigate` resets the
  settings state and loads capabilities on route enter; `GrainsLoaded` starts
  usage for a late-arriving deep-linked grain and retries a settings load only
  when none is in flight or loaded.
- `a11y.js` added `modalKey(st)` (the wasm `a11y.go` mapping for
  `grain-settings` + `confirm`) and `syncModalFocus(doc, key)` built on the
  M12-03 `FocusTrap`: it records the trigger (`doc.activeElement`; the revoke
  button focuses itself before dispatching), opens the trap and focuses the
  first modal control when the key changes to a dialog, releases the trap and
  restores focus when the key clears. `views/shell.js` calls it after the DOM
  update. The modal markup is the wasm `viewModal` shape (`div.modal-dialog`
  role dialog/aria-modal/aria-label, `.modal-dialog__popup`, content,
  `.modal-dialog__close` `.close-button`), so a11y's Escape/Tab handling sees
  it and the catalog's `capabilities.revoke_*` keys render unchanged.
- Deviations/interpretations:
  1. `debugLogCopyText` mirrors the wasm shell's `strings.Builder`: each
     rendered line gets a trailing `\n` (R1 says joined with `\n`; the copy
     button text ends with a newline). The test asserts that exact string.
  2. `grainSettings` carries the extra `loading` flag beyond R3's state list
     so the deep-link snapshot hook does not start a second capabilities
     request while the route-enter request is in flight.
  3. `tokenHashPrefix` is the server's unpadded base64url string from the
     capabilities DTO and is posted back unchanged as
     `{"tokenHashPrefix": prefix}` (no decode/re-encode, no padding); the
     test fixture uses `-__-_fz7_wE` to prove `-`/`_` survive.
  4. Usage starts on `#/grain/<id>` route entry, the exported focus helpers,
     tab restore and late snapshot arrival; settings/share-grain navigation
     advances the usage epoch so a grain-page poll stops. Empty debug-log
     replies keep the lines array reference so the panel does not scroll when
     no lines arrived (scroll is deferred with `setTimeout(0)` only when a new
     lines array arrived).
- Tests: `internal/server/embed/jstest/grain_panels.test.js` has nine tests:
  pure formatter table (bytes KiB/MiB boundary, CPU seconds/percent,
  HH:MM:SS local time, line text with/without time, local YYYY-MM-DD, kind
  mapping); usage panel rows/unavailable/nonzero detail rows/soft+hard+size
  disk suffixes; usage focus fetch, 5 s timer, duplicate-snapshot suppression,
  stale epoch discard, stop-on-blur and refocus; debug log open sinceSeq 0,
  chained poll, stale epoch reply/poll while open, close/reopen epochs,
  2000-line cap; panel empty placeholder, scroll only on new lines, line
  classes/formatting, copy text and clipboard/textarea fallback; settings
  offered table (rowspan, quality, unknown interface, tag code, canonical
  URL/auth/OAuth scopes/no scopes/unreadable/no details, untagged) and saved
  table (headers, label/kind/source/date fallbacks, aria-label, revoke
  button), loading and empty/error states; deep-link route load and heading
  update after snapshot without a second request; modal open/attributes,
  Escape and cancel/close without POST and focus restore; confirm POST body
  (`-__-_fz7_wE`, CSRF header, no padding), ok reload/row removal, `ok:false`
  message and fallback, transport failure, unlabeled fallback label. RED was
  proven by ten compiling mutations (DebugLogLines and pollDebugLog stale
  epoch guards, 2000-line cap, usage stop-on-blur, offered rowspan, base64url
  payload padding, reload-after-ok, modal focus restore, scroll guard); each
  failed the expected test and was restored.
- DoD: `./scripts/run-js-tests.sh` passes (65 tests), `./scripts/run-tests.sh
  -count=1 -timeout 30m` passes (all packages), `make build` passes,
  `./scripts/doc-check.sh` passes (67 commands, 298 references; one initial
  run hit the since-fixed `is_valid_make_target` pipefail flake on `test-app` and
  passed on rerun). The manual browser check was not run (no dev
  server/browser); the panels, settings page and modal are covered by the JS
  tests. No database schema change, no legacy-import parity mapping.
  `M12-11` and `M12-12` have since been implemented, and `M12-13` has since
  been implemented, and `M12-14` followed; `M12-15` has since been implemented,
  and `M12-16` has since been implemented; `M12-17` has since been implemented,
  `M12-18` has since been implemented, `M12-19a` has since been implemented,
  and `M12-19b` has since been implemented; `M12-21` and `M12-22` followed and
  closed the M12 plan.
