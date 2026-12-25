# M17-09 - Grain transfer shell UI and admin policy

Milestone: M17 - Sandstorm parity completion
Plan item: M17.9
Depends on: M17-08
Blocks: nothing
Size: 1-2 days
Status: planned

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
