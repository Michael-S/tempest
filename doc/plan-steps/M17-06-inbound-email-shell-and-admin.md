# M17-06 - Inbound email shell and admin controls

Milestone: M17 - Sandstorm parity completion
Plan item: M17.6
Depends on: M17-04, M17-05
Blocks: nothing
Size: 1-2 days
Status: planned

## Context

M17-04/05 add addresses, storage, SMTP delivery, and a fetch route. The shell
currently has no address management UI, and `/admin/settings` has no inbound
mail controls or status. Line numbers are as of Tempest commit `9e1fb85`.

## Goal

A grain owner can copy, rotate, and disable the grain's inbound address, and
an admin can see inbound-mail configuration, listener status, and recent
accept/reject counts without reading logs.

## Requirements

R1. Add grain-settings panel fields (using existing grain panels pattern and
   `en.json` keys): current address with copy button, rotate button
   (confirmation), disable/enable toggle, and clear explanation when inbound
   mail is disabled server-wide.
R2. Rotating revokes the old address and shows the new one once; copying uses
   the existing copy-feedback pattern and accessibility live region. Only the
   grain owner/admin may mutate; shared users may view the address only if
   policy permits (choose and document; default owner-only).
R3. Add `GET/POST /grain/{id}/mailbox` (or shell API route) with CSRF and the
   existing owner authorization. Reuse M17-04 DB methods; no SQL in handlers.
R4. Add an admin `/admin/mail` page (or a section on `/admin/settings`) showing
   enabled state, domain, listener address (never credentials), TLS mode,
   current counts (mailboxes, messages, bytes), and last start/stop status.
   Include a test button for the SMTP config only if it can bind safely;
   otherwise show a diagnostic that does not send mail.
R5. Add an admin policy to disable inbound mail and optionally cap max
   message/size per grain; audit every change. Do not show message bodies or
   sender addresses on the admin page.
R6. Shell and server tests cover owner vs non-owner, disabled state, copy
   feedback, and the admin page; add i18n keys and doc updates.

## Design

Use the existing shell JSON bridge pattern and `grain_panels.js`/grains server
handlers rather than adding a new page framework. The admin page is
server-rendered HTML like the other `/admin/*` pages, with CSRF forms and
template escaping. Add settings keys under M17-04's names; the page reads the
layered settings source and displays redacted values.

## Steps

1. Add server JSON endpoints and shell view fields.
2. Add admin page and audit hooks.
3. Add catalog keys and regenerate i18n.
4. Add tests and update `doc/configure.md`, `doc/sharing.md`, and operator
   troubleshooting.

## Tests

- `TestGrainMailboxOwnerCanRotateDisable`.
- `TestGrainMailboxNonOwnerRefused`.
- `TestShellShowsDisabledMailState`.
- `TestAdminMailPageRedactsAndAudits`.
- `TestMailboxCopyAccessibleNameAndStatus`.
- `TestMailboxMutationRequiresCSRF`.

## Legacy import parity

No schema change; no additional import mapping. State that imported grains
start without a mailbox and admins must rotate/create one after migration.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not expose the address mutation to shared viewers by default.
- A copy button with no accessible status leaves screen-reader users without
  confirmation; reuse the M16 live-region pattern.
- Never include the SMTP message or sender in admin audit details.
