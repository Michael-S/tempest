# M8-03 - Restore open grain tabs after reload

Milestone: M8 - Post-baseline parity follow-ups
Plan item: M8.3 (added 2026-12-16 from the Sandstorm `dev` baseline review)
Depends on: M0-06, M2-01
Blocks: nothing
Size: 1 day
Status: not started (added 2026-12-16); see Corrections in `00-index.md`.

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
