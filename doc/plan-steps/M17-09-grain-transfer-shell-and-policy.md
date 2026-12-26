# M17-09 - Grain transfer shell UI and admin policy

Milestone: M17 - Sandstorm parity completion
Plan item: M17.9
Depends on: M17-08
Blocks: nothing
Size: 1-2 days
Status: implemented (2026-12-25); see Implementation notes.

## Context

M17-08 adds the transfer protocol, token storage, SSRF-safe download, status
rows, the five `TRANSFERS_*` settings and a documented JSON API under
`/transfers/`. No shell UI exists yet to start an outgoing transfer, accept an
incoming one, or configure which servers are allowed. The shell has an
account/menu area and `/admin/settings`; use those patterns. Line numbers are
as of commit `9e1fb85`.

## Goal

A signed-in user can authorize outgoing grain transfers and accept an
incoming server/token from the shell, with clear per-grain progress/errors;
admins can disable or restrict inbound transfers.

## Requirements

R1. The settings already exist from M17-08 (`TRANSFERS_ENABLED` default true,
   `TRANSFERS_ALLOW_PRIVATE` default false, `TRANSFERS_MAX_BYTES`,
   `TRANSFERS_MAX_ACTIVE`, and the `TRANSFERS_ALLOWED_HOSTS` allowlist; all
   live-editable, and `settings.Validate` checks the numeric limits). Expose
   them in the admin policy page and document any restart requirement if one
   is introduced (none today).
R2. Add shell routes and views for:
   - outgoing: choose owned live grains (or all), create a token, show/copy
     the destination URL and token once, cancel/expire;
   - incoming: paste source URL + token, view remote grain list, select grains,
     confirm destination, show progress per grain and errors;
   - history for incoming/outgoing statuses.
   Never display a token after initial creation from history.
R3. Add CSRF-protected JSON/shell bridge endpoints and verify owner/role on
   every mutation. Use M17-08 DB/status methods; no SQL in the shell layer.
R4. Admin policy page: toggle transfers, edit allowlist/max values, show
   active transfer count and recent failures (no token values). Audit every
   change.
R5. Handle an installed app mismatch in the UI as a per-grain refusal rather
   than a transfer-wide failure. Provide retry/cancel; disable transfer controls
   when policy forbids it.

## Design

Add a Transfers page under the account/settings navigation or a modal from the
grains list; reuse the existing JSON bridge, CSRF helper, i18n catalog, and
status live-region patterns. The server returns a DTO per grain
(`grainId, title, status, reason`) and the shell does not infer state from
timing.

Resolved design choices (recommendations accepted): incoming retry is a new
`POST /transfers/incoming/{id}/retry` that reuses the sealed remote token and
resets failed grains (optionally a `grainIds` subset); the live policy
(`enabled`, `offline`, `maxActive`, `allowPrivate`) rides on the top level of
`GET /transfers` and `GET /transfers/{id}`; the outgoing picker data comes from
a new `GET /transfers/outgoing/grains`; the policy page is a new
`/admin/transfers` mirroring `/admin/mail` (active counts server-wide, latest
20 failed grain rows plus failed transfers, one `transfer.policy` audit row per
changed setting); outgoing rows show `expiresAt` and a Cancel control, with no
separate "expire now" action or TTL field. The page is the `#/transfers` route
with a "Transfers" sidebar link.

## Steps

1. Add settings and policy checks.
2. Add shell bridge endpoints/DTOs and admin page.
3. Add shell views and translations.
4. Add tests and docs.

## Tests

- `TestTransfersShellOutgoingTokenShownOnce`.
- `TestTransfersShellIncomingReportsPerGrainFailure`.
- `TestTransfersDisabledHidesAndRejectsMutations`.
- `TestTransfersOwnerCannotTransferSharedGrain`.
- `TestAdminTransferPolicyAudited`.
- JS view tests for token copy and progress states.

## Legacy import parity

No schema change; no import mapping added. Imported transfers are not imported
and old tokens must not be resurrected.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- A token shown once must not be recoverable from the list endpoint.
- Do not let an admin toggle bypass the per-user owner check.
- Keep progress text accessible and use live regions for status updates.

## Implementation notes

Implemented 2026-12-25. Server: `internal/server/main/transfers.go` gains
`GET /transfers/outgoing/grains` (owner's owned live grains only),
`POST /transfers/incoming/{id}/retry` (owner/direction/status checks, unseals
the stored token, re-checks role, allowlist, SSRF policy and the per-account
concurrency limit, resets the selected failed grain rows and reopens the
transfer, audited as `transfer.retry`), and top-level policy fields
(`enabled`, `offline`, `maxActive`, `allowPrivate`) on `GET /transfers` and
`GET /transfers/{id}`. The retry handler reads policy/settings outside any
transaction because a settings read opens its own query and locks the
file-backed SQLite store. `internal/server/database/transfers.go` adds
`TransferActiveCounts`, `RecentFailedTransferGrains`, `RecentFailedTransfers`,
`ReopenTransferForRetry` and `ResetFailedTransferGrainForRetry`.
`internal/server/main/admin_transfers.go` plus
`templates/admin-transfers.html` implement GET/POST `/admin/transfers` (five
live settings in one form, blank caps restore defaults, one `transfer.policy`
audit row per changed setting, active counts and the 20 newest failed grains
plus failed transfers, peer host only, no tokens/hashes), linked from
`/admin`; `templates_test.go` expects 21 templates.

Shell: `internal/server/embed/shell/views/transfers.js` registers the
`#/transfers` route and `state.js` holds the transfer state, API calls and a
2-second unref'd poll chain while any transfer is active. The page has an
outgoing section (destination URL, owned-grain picker with empty = all,
create button, once-only token box with Token/List URL/Backup URL copy
controls and dismiss that clears the token from the DOM), an incoming section
(source URL + token, preview, select grains, confirm, per-grain progress with
Retry on failed grains and Cancel on active rows, offline notice), and history
with live-region progress summary. Controls are hidden/disabled when
`enabled` is false or offline blocks incoming. `router.js`, `main.js`,
`views/shell.js` (title and sidebar item), `en.json` (104 keys) and
`jstest/string-allowlist.txt` were updated.

Deviations/notes: outgoing "expire" is the automatic 24-hour TTL shown as
`expiresAt`; no manual expire action. "Recent failures" is the 20 newest failed
grain rows and failed transfers across all accounts. Retry of a cancelled
transfer or a still-running transfer is refused (409), and a grain that has not
failed is refused (409). The admin page reuses the generic settings storage
with no restart requirement.

Tests: `TestTransfersShellOutgoingTokenShownOnce`,
`TestTransfersShellIncomingReportsPerGrainFailure`,
`TestTransfersDisabledHidesAndRejectsMutations`,
`TestTransfersOwnerCannotTransferSharedGrain`,
`TestAdminTransferPolicyAudited` (all in
`internal/server/main/transfers_shell_test.go`), plus
`TestTransferRetrySucceedsAfterTransientFailure`; four JS view tests in
`internal/server/embed/jstest/transfers.test.js` covering token copy/once-only
clearing, per-grain failure plus retry/cancel and progress live region,
disabled/offline control hiding, and the incoming preview/confirm flow.

Definition of done run: `make build`; `./scripts/run-tests.sh`;
`./scripts/run-js-tests.sh` (173 pass); `go generate ./internal/browser/intl/...`;
`./scripts/doc-check.sh`. `doc/transfers.md` updated for the UI, retry route,
policy fields, admin page and audit actions. Manual browser DoD was not run.
