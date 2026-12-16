# M8-03 - Restore open grain tabs after reload

Milestone: M8 - Post-baseline parity follow-ups
Plan item: M8.3 (added 2026-12-16 from the Sandstorm `dev` baseline review)
Depends on: M0-06, M2-01
Blocks: nothing
Size: 1 day
Status: implemented (2026-12-16); see Corrections in `00-index.md` and the Implementation notes below.

## Context

The shell keeps open grains in `Model.OpenGrains` (`internal/browser/main/model.go`
and `message.go:2316-2341` `FocusGrain`/`FocusGrainPath`) and renders tabs from
it in `view.go:136-145`/`1415-1445`. Nothing persists that map, so a browser
reload returns to an empty shell (apart from the URL fragment). Sandstorm saves
its open grain list when more than one grain is open and restores it after a
reload; Sandstorm `dev` commit `92fb8bd69` changed the save listener from
`unload` to `pagehide` with a `event.persisted` bfcache guard
(`shell/imports/client/grain/grainview-list.js`). Open grains are per browser
tab in Sandstorm (`sessionStorage`) for the tab id, but the open-grain list
survives reload/restore.

Tempest is a wasm/TinyGo shell (`internal/browser/main`, built by `make build`);
`sessionStorage` is already used for the per-tab id (`tabid.go`).

## Goal

Reloading the shell restores the user's open grain tabs (ids and last paths)
that still exist in the user's keyring, without restoring trashed, deleted or
inaccessible grains and without overriding an explicit deep link.

## Requirements

R1. A host-testable encoding/validation helper (new package
   `internal/common/tabstate` or similar, covered by `scripts/run-tests.sh`):
   - JSON encode/decode a bounded list of `{id, path}` entries (cap, e.g.
     100 entries and bounded path/title length);
   - validate grain ids (22-char base64url shape used by `types.GrainID`),
     drop entries with malformed ids/paths, and dedupe;
   - filter a restored list against the currently visible grain ids
     (`Model.Grains`) and preserve saved order.

R2. Persist the open-grain list in browser storage (`localStorage`, matching
   Sandstorm's `Meteor._localStorage` behavior) under a namespaced key, e.g.
   `tempest-open-grains`:
   - save on `pagehide` (skip when `event.persisted` is true so bfcache keeps
     live state; keep a `visibilitychange`/best-effort save or save whenever
     the set changes if the wasm event plumbing is unreliable — document the
     chosen trigger);
   - only save when the user has **more than one** open grain; with 0 or 1
     open grain remove the key, matching Sandstorm's preference that a single
     grain tab does not reopen a list;
   - store the focused grain id and its path as part of the saved list so the
     active tab can be restored; wrap storage access in try/catch (storage can
     be disabled or full).

R3. Restore after the initial grain list is known (`SetViews`/`ResyncGrains`
   in `main.go`/`message.go`): open the saved grains that are still in the
   visible keyring, restore their paths, focus the saved focused grain if it
   survived. Never start a container or issue session requests for grains not
   in the visible list. If the URL hash already names a grain (`#/grain/<id>`),
   honor that as the focus target instead of overwriting it with the saved
   focus; still restore the other saved tabs.

R4. All user-facing copy (if any, e.g. a restore failure) goes through the
   `M7-03a` catalog; the restored tabs use the existing open-tab markup and
   meet `M7-03b` accessibility (no new keyboard traps, existing aria labels).

R5. Tests: `internal/common/tabstate` tests for encode/decode, invalid ids,
   oversized input, dedupe, filtering against visible ids, empty list;
   wasm-side logic is type-checked by `make build`. If a small pure helper for
   the >1 rule/focus selection is extracted, test it too.

R6. Docs: add a line to `doc/develop/debugging.md` or `doc/index.md` (wherever
   shell behavior is described) that open grain tabs are persisted locally and
   restored on reload; no server schema or import change.

## Steps

1. Add `internal/common/tabstate` with encode/decode/validate/filter helpers
   and tests.
2. Add wasm storage read/write plumbing (`pagehide` listener and save on
   open/close changes) using `js.Global()` and `localStorage`, guarded by
   try/catch.
3. Hook restoration into the post-`ResyncGrains` message path and handle the
   deep-link focus precedence.
4. Update the doc line; `make build`; `./scripts/run-tests.sh -count=1`;
   run the string-allowlist/doc-check gates.

## Tests

- `TestTabStateRoundTrip`, `TestTabStateRejectsInvalid`, `TestTabStateDedupes`,
  `TestTabStateFiltersVisible`, `TestTabStatePreservesFocus`.
- Manual browser check (if available): open two grains, reload, both return;
  trash one and reload, only the live one returns; a deep link wins focus.

## Definition of done

- `make build` and `./scripts/run-tests.sh -count=1` pass; i18n/allowlist
  checks pass.
- Reloading a shell with two or more open grains restores the live ones and
  their paths; one open grain does not create a saved list; malformed storage
  or missing storage never breaks startup.
- No database/capnp change; legacy import untouched.

## Pitfalls

- `localStorage` is shared by all tabs of the origin: a newly opened tab will
  see the list, which is intended (Sandstorm does the same) — but do not
  restore over an explicit deep link.
- Do not use the grain iframe's `sessionStorage`; the shell and grain are
  different origins (see `tabid.go`), and the tab id is already per-tab.
- `pagehide` with `event.persisted` is the bfcache path; do not clear state in
  that case.
- Bound and validate everything read from storage; it is user-modifiable and
  old versions may have written another shape.
- Grains can be trashed/deleted/shared-away between reloads; filter against
  the freshly synced keyring, never trust stored ids.

## Implementation notes

Implemented 2026-12-16; this was the last unimplemented step in the plan.

- `internal/common/tabstate` (host-tested, run by `scripts/run-tests.sh`
  through `./internal/common/...`) holds the pure rules: `Tab`/`State`
  (`{id, path}` entries, focused id, `Version = 1`), `ValidGrainID`
  (exactly 22-character unpadded base64url decoding to 16 bytes),
  `normalizePath` (trims leading `/`, rejects control characters and paths
  over `MaxPathLen = 2048`), `Sanitize` (dropping invalid entries, first
  valid duplicate wins, cap `MaxTabs = 100`, focus kept only if it names a
  surviving tab), `Encode`, `Decode` (rejects malformed, wrong-version,
  wrong-shape or > `MaxBytes = 256 KiB` input by returning the zero state),
  `Filter(s, visible)` (preserves order; drops focus if it did not survive),
  `ChooseFocus(deepLink, s)` (deep link wins), and `ShouldSave(count)`
  (`> 1`). `StorageKey = "tempest-open-grains"`.
- Wasm plumbing lives in `internal/browser/main/tabstate.go`:
  `localStorageGet`/`Set`/`Remove` wrap `js.Global()` calls in a recovered
  closure because storage access throws on disabled/full storage;
  `loadSavedTabs` returns the zero state on any failure; `persistOpenTabs`
  saves the open grains in `GrainDomOrder` order (paths included) with
  `m.FocusedGrain` when it is open, and removes the key when fewer than two
  valid visible tabs are open; `installTabStatePersistence` registers the
  `pagehide` listener (skips when `event.persisted`, else `flushTabState`
  rewrites the cached JSON). A package variable keeps the `js.Func` alive.
- Chosen save trigger: both. `persistOpenTabs` runs on every open-tab set,
  focus or path change (`FocusGrain`, `FocusGrainPath`, `CloseGrain`) and
  `pagehide` re-flushes the cached value, so an unreliable unload event
  cannot lose a change. R2 allowed "save whenever the set changes"; the
  pagehide path is kept as the last-chance flush.
- Restore: `ResyncGrains`' command now sends `GrainsSynced{}` after a
  successful grain sync (queued behind the pushed Upserts, so the model has
  the full list). `GrainsSynced.Update` runs once (`Model.TabStateReady`),
  filters the stored list against `m.Grains` before opening anything,
  opens surviving tabs with `openGrainTab` (no focus, no usage poll, no
  container for ids not in the visible keyring), and finally re-persists the
  filtered list so stale ids are dropped and the >1 rule applies to what
  survived. `persistOpenTabs` is disabled until `TabStateReady` so a deep
  link that runs `FocusGrainPath` before the keyring arrives cannot erase the
  saved list; a failed initial grain sync leaves storage untouched.
- Deviations: (1) the saved focused tab is adopted only when the current
  route is the default grain-list focus (`InitialFocus`). Any explicit hash
  route (a `#/grain/<id>` deep link as R3 requires, but also
  `#/share-grain/…`, `#/grain-settings/…` or another page) keeps its own
  focus and only the other tabs are restored; broadening R3 from the grain
  deep link alone prevents a reload of the grain settings page from bouncing
  back to the grain. (2) The >1 rule counts valid, visible tabs (what is
  actually saved) rather than raw `len(OpenGrains)`, so a deep link to a
  foreign/deleted id cannot count as a second tab. (3) Stored tab order
  follows `GrainDomOrder` (stable tab order); ids absent from `m.Grains` are
  never saved. (4) No new user-facing copy was needed, so the catalog is
  unchanged; six non-UI literals (`localStorage`, `getItem`, `setItem`,
  `removeItem`, `pagehide`, `persisted`) were added to
  `internal/browser/intl/string-allowlist.txt`. The `pagehide` listener is
  registered, so `event.persisted` is checked in the browser; the rule itself
  is trivial and untested on the host.
- Tests: `TestTabStateRoundTrip`, `TestTabStateRejectsInvalid`,
  `TestTabStateDedupes`, `TestTabStateOversized`, `TestTabStateFiltersVisible`,
  `TestTabStatePreservesFocus`, `TestTabStateSaveRule` in
  `internal/common/tabstate/tabstate_test.go`. RED was proven by ten
  compiling mutations (dedupe, id length, path control characters, version
  check, size limit, tab cap, visibility filter, focus filter, deep-link
  precedence, save rule); the id-length and size-limit cases initially passed
  under mutation, so the tests gained a newline-padded id and an oversize
  valid document to make them bite.
- Verification: `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass. The manual browser check was not run (no installed launcher/browser
  here); the wasm code is type-checked by `make build` and `ci-lint`'s
  `GOOS=js GOARCH=wasm go vet` and was verified by reading. R6's doc line is
  the new "Browser-local shell state" section in `doc/develop/debugging.md`,
  added in the same commit. No database or capnp change, so the legacy
  importer and `M7-05a` parity table are untouched.
- Plan status: with `M8-03` done, every non-conditional step is implemented
  (`M6-04` remains conditional/unscheduled, `M6-07` is a scope marker). No
  further step file is next.
