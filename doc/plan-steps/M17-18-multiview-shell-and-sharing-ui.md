# M17-18 - Multi-view shell list and sharing UI

Milestone: M17 - Sandstorm parity completion
Plan item: M17.18
Depends on: M17-17
Blocks: nothing
Size: 2-3 days
Status: planned

## Context

M17-17 exposes per-view keyring rows. The shell currently lists grains (one
row per grain) and shares a grain's root view; grain tabs open the root view.
Sandstorm's shell lists saved views and lets users open/share each view. The
JavaScript shell is under `internal/server/embed/shell/views/` with JSON
bridge endpoints in `internal/server/main/shell_bridge*.go`. Line numbers are
as of commit `9e1fb85`.

## Goal

Users see and manage each saved view as its own grain-list entry, can open a
view in a tab, rename/drop a view without deleting the grain, and share a
view through the existing sharing dialog where allowed.

## Requirements

R1. Extend `/shell/api/grains` (or add `/shell/api/views`) to return view
   entries with stable ids, parent grain id, title, app icon, permissions,
   and root marker; keep the existing response fields for backwards
   compatibility and update the shell client accordingly.
R2. Grain list rows render per-view titles and open the correct view via the
   existing tab URL/routing; a root row keeps grain actions (trash, backup,
   update, delete). View rows offer open/rename/drop; dropping a non-root view
   calls `SessionContext.close`-equivalent server mutation, while dropping the
   root remains trash/delete behavior.
R3. Sharing a non-root view uses the view's object/permission context when the
   schema supports it; if sharing remains grain-level, label it clearly and
   document the limitation. Do not expose a view the caller cannot open.
R4. Add accessible action labels, live feedback, and i18n catalog keys; add
   JS view tests for multiple rows, root vs non-root actions, and refresh after
   drop/rename.
R5. Update `doc/sharing.md`, `doc/ui-layout-vs-sandstorm.md` if behavior
   differs, and the app compatibility doc.

## Design

Prefer a `views` array in the existing grains payload; use a view id as
`viewId` while retaining `grainId` for app URLs. Server handlers call M17-17
database methods and the existing keyring mutation helper. Do not rewrite the
tab router; map a view tab to the existing grain open session with a view
parameter.

## Steps

1. Extend bridge DTO/server handlers with view rows and mutations.
2. Update shell list rendering and tab opening.
3. Add review of share dialog to show view context or limitation.
4. Add tests and docs.

## Tests

- `TestShellAPIViewsIncludesRootAndNonRoot`.
- `TestShellDropViewKeepsGrainAndRefreshes`.
- `TestShellCannotOpenUnsharedView`.
- `TestShellShareLabelForViewLimitation`.
- JS view tests for multi-view rendering/actions.

## Legacy import parity

No new schema change beyond M17-17; imported grains appear with a root row.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not let a view drop remove the last root entry or trash the grain.
- Permissions must be rechecked server-side for every view action.
- A hidden view id from another account must return 404/403, not leak existence.
