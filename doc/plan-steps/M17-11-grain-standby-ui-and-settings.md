# M17-11 - Grain standby UI, admin overrides, and status

Milestone: M17 - Sandstorm parity completion
Plan item: M17.11
Depends on: M17-10
Blocks: nothing
Size: 1 day
Status: implemented

## Context

M17-10 adds standby state, wake-on-request, and the timeout settings. The shell
and admin pages do not show whether a grain is asleep, and there is no
admin/per-grain control for the timeout. Line numbers are as of commit
`9e1fb85`.

## Goal

Owners can see and control standby behavior for their grains, and admins can
set server-wide/per-grain timeouts and disable standby, with clear status in
the grain list and admin resources page.

## Requirements

R1. Add a per-grain setting UI on the grain settings panel: show current
   timeout/disabled override, allow owner to clear override; admin-only
   control for server-wide defaults. Reuse M17-10 DB methods and CSRF rules.
R2. Display `sleeping`/`running` state in grain list/open-grain metadata if
   the server exposes it cheaply; do not infer from absence of a tab. Use a
   short polling/SSE event or the existing shell refresh path.
R3. Add an admin resources/diagnostics column showing standby counts and last
   sweep result; no per-grain titles on resource pages beyond existing admin
   visibility.
R4. Add an explicit "Wake" action only if it succeeds without user confusion;
   otherwise wake on open is sufficient. Any wake action is audited if it
   affects another user's grain.
R5. Add shell/template tests and i18n strings; document timeout bounds and
   that standby does not delete data or active sessions.

## Design

Extend the existing grain settings panel and admin resource snapshot DTO
rather than inventing a new endpoint. Read runtime standby state through the
server-owned registry with a lock and never block on container restart.

## Steps

1. Add DB/runtime read methods and shell bridge endpoint.
2. Add grain settings and admin views.
3. Add JS/CSS keys and tests.
4. Update docs and troubleshooting.

## Tests

- `TestGrainStandbyOverrideRoundTrip`.
- `TestShellGrainListShowsSleepingState`.
- `TestAdminResourcesShowsStandbyCounts`.
- `TestWakeActionAuditedAndOwnerScoped` (if implemented).
- JS view tests for settings labels/feedback.

## Legacy import parity

No new schema change beyond M17-10; no import mapping. State fallback defaults
for migrated grains.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not present sleeping as deleted/error in the shell.
- A status endpoint must not wake a grain just to report its state.
- Admin diagnostics must not leak grain data to non-admin users.

## Implementation notes

Implemented 2026-12-25.

R1 (per-grain settings UI and admin controls): `internal/server/main/grain_standby.go`
adds `GET /grain/{id}/standby` and CSRF-protected `POST /grain/{id}/standby`
for the grain owner or an admin (`authorizeGrainStandbyTx`); POST takes the
complete override as `{"timeout": "<Go duration or empty>", "disabled":
null|true|false}`, validates the duration with `settings.ParseStandbyOverride`
(1m..24h, shared with `settings.Validate`), and stores it through
`database.Tx.SetGrainStandby`. GET returns the override, live server defaults
(`standbyServerDefaults`, read outside any transaction) and the runtime
`sleeping` flag without starting a container. `settings.FormatStandbyTimeout`
renders compact durations for the UI. The shell grain settings page gains a
**Standby** section (`internal/server/embed/shell/views/grain_panels.js`,
state and actions in `state.js`): runtime Running/Asleep status, the server
defaults, an idle-timeout text override, a three-way standby-for-this-grain
select (server default / disable / enable), Save and Clear override buttons
with accessible status/alert regions, and an admin-only link to the existing
`/admin/settings` page where the server-wide `GRAIN_STANDBY_*` settings live.
The admin `/admin/grains` limits form was also extended with standby timeout
and disabled controls (`admin_grains.go`); a post that omits both fields
leaves an existing standby override untouched, and changes audit through the
existing `grain.limits` row with `standbyTimeout`/`standbyDisabled` detail.

R2 (sleeping/running state): `shellGrainDTO` gained `sleeping` and `running`
(`s.grainRuntimeState`, read-only), filled for the grain snapshot and the
create response. New `GET /shell/api/standby` reports the state of the
caller's visible live grains; the existing shell activity poll fetches it in
parallel and dispatches `GrainsStandbyUpdated`, which merges only the two
flags so grain session tokens (and open iframes) are not reloaded. The grain
list renders a `.grain-state` badge ("Running"/"Asleep") and open-grain tabs
show `.open-grain-tab__state`; neither treats sleeping as deleted or an
error.

R3 (admin diagnostics): `/admin/resources` has a Grain standby section showing
the policy, idle timeout, running/asleep counts, last sweep time and
last-suspended count (`StandbyStats`), and its grain table marks a sleeping
row `asleep`. Sleeping grains are now included even when they have no memory
samples, so a suspended grain does not vanish from the page. Non-admins still
get 403 and see nothing.

R4: **not implemented as a separate Wake action.** Wake-on-open already starts
a suspended grain transparently and a wake control would need extra
confirmation/audit reasoning, so the step's fallback ("otherwise wake on open
is sufficient") is taken and `TestWakeActionAuditedAndOwnerScoped` is not
added.

R5: new strings are in `internal/browser/intl/locales/en.json` (regenerated
with `go generate ./internal/browser/intl/...`), new JS literals are in
`internal/server/embed/jstest/string-allowlist.txt`, and `doc/configure.md`
and `doc/troubleshoot.md` document the bounds, override locations, admin
defaults, and that standby never deletes data or active sessions. CSS for the
badges/panel is in `internal/server/embed/style.css`.

Deviations: (1) the admin-only server-wide control is the existing
`/admin/settings` form, linked from the grain settings panel, rather than a
second settings form inside the grain panel; (2) no Wake action (R4
fallback); (3) the admin per-grain control lives on `/admin/grains` and its
handler treats absent standby fields as unchanged for compatibility with
limits-only posts; (4) admin `/admin/resources` lists sleeping grains without
samples; (5) the standby override API accepts a Go duration string rather
than a numeric seconds input, keeping the UI/API in the same units as
`GRAIN_STANDBY_TIMEOUT`.

Tests: `TestGrainStandbyOverrideRoundTrip`,
`TestShellGrainListShowsSleepingState`, `TestAdminResourcesShowsStandbyCounts`,
`TestAdminGrainsStandbyOverride` (`internal/server/main/standby_ui_test.go`);
`TestParseStandbyOverride` and `TestFormatStandbyTimeout`
(`internal/server/settings/standby_test.go`); JS
`TestGrainStandbySettingsLabelsSaveAndClear`,
`TestGrainStandbySettingsAdminAndErrorStates`,
`TestGrainStandbySettingsOwnerOnly` and
`TestShellGrainListShowsSleepingState`
(`internal/server/embed/jstest/standby.test.js`). RED was proven by mutating
the UI owner check, the shell snapshot sleeping flag and the admin resources
sleeping count. Definition of done: `make build`; `./scripts/run-tests.sh`;
`./scripts/run-js-tests.sh`; `go generate ./internal/browser/intl/...`;
`./scripts/doc-check.sh` all pass. No schema change, so the legacy importer
and M7-05a parity table are unchanged; next free migration version is still
**24**. The manual browser DoD was not run here; the shell view and admin
template paths are covered by the JS and Go tests.
