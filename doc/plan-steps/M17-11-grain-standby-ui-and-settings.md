# M17-11 - Grain standby UI, admin overrides, and status

Milestone: M17 - Sandstorm parity completion
Plan item: M17.11
Depends on: M17-10
Blocks: nothing
Size: 1 day
Status: planned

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
