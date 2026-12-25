# M17-06 - Inbound email shell and admin controls

Milestone: M17 - Sandstorm parity completion
Plan item: M17.6
Depends on: M17-04, M17-05
Blocks: nothing
Size: 1-2 days
Status: implemented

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

## Implementation notes

Implemented in plan order once M17-04/M17-05 merged. Summary:

- **Grain settings panel (R1/R2/R3).** `internal/server/embed/shell/views/grain_panels.js`
  adds an **Inbound email** section to the existing `#/grain-settings/<id>` page
  (new `buildMailboxSection`): current address with a copy button (reuses
  `copyTextToClipboard`), an accessible live region (`role="status"`
  `aria-live="polite"`) for copy and action feedback, **Rotate address** with a
  confirmation, and **Disable address** / **Enable address**. The disabled
  server-wide state shows an explanation and no controls; a 403 shows the
  owner-only notice. State and API actions live in `state.js`
  (`loadMailbox`, `rotateMailbox`, `enableMailbox`, `disableMailbox`, message
  handlers `MailboxLoaded`/`MailboxForbidden`/`MailboxLoadFailed`/`MailboxUpdated`/
  `MailboxActionFailed`). The JSON routes from M17-04 already satisfy R3:
  `GET /grain/{id}/mailbox` and `POST /grain/{id}/mailbox/{rotate,enable,disable}`
  with `requireSession`, `requireShellCSRF` and owner-only authorization; no
  new route or SQL in handlers was needed. R2's policy choice is **owner-only**:
  shared viewers (grant or link) get the owner-only notice and the server
  returns 403.
- **Admin page (R4/R5).** `internal/server/main/admin_mail.go` +
  `templates/admin-mail.html` serve `GET/POST /admin/mail` (linked from
  `/admin`), using `requireAdmin`, the CSRF form token and `writeAudit`. The
  page shows enabled state, domain and its source/restart note, configured
  and actual listener address, running state, TLS mode and TLS load error,
  mailbox/message/byte counts, live accepted/rejected counters, and the last
  `inbound_smtp.start`/`inbound_smtp.stop` audit records. It never renders
  stored message bodies, sender addresses, or unrelated secrets (an outbound
  `SMTP_PASSWORD` canary is asserted absent). Because a safe bind test cannot
  be done without affecting the live listener, the page shows a
  configuration diagnostic instead of a test button.
- **Policy (R5).** The form edits `INBOUND_EMAIL_ENABLED`,
  `INBOUND_EMAIL_MAX_MESSAGES` and `INBOUND_EMAIL_MAX_BYTES` (the existing
  M17-04 per-grain caps; a grain has one active mailbox). Values are validated
  as positive integers (blank restores the schema default), written in one
  transaction as `settings` overrides, and each changed setting gets one
  `mail.policy` audit row with `target=<setting>` and `detail=old=... new=...`.
  Disabling stops the listener immediately via `stopInboundSMTP`; enabling
  starts it via `startInboundSMTP` when the live config is active. Domain,
  bind address and TLS file changes remain restart-required.
- **Database queries.** `database.Tx.MailStats` (all/active mailboxes, messages,
  bytes) and `database.Tx.LatestAuditForAction` (newest audit row per action)
  in `internal/server/database/mailboxes.go`/`admin.go`. `inboundSMTPStats` in
  `internal/server/main/inbound.go` exposes the live accepted/rejected counters.
- **Legacy import parity.** No schema change, so `import.go` is unchanged;
  imported grains still start without a mailbox and an admin/owner creates or
  rotates one after migration (already recorded in M17-04's `M7-05a` rows).

Choices and deviations (numbered):

1. **Owner-only view for shared users.** R2 allowed choosing whether shared
   users may view the address; the default owner-only policy is implemented
   (403 for non-owners, owner-only notice in the shell) and documented in
   `doc/sharing.md`.
2. **Per-grain caps map to existing per-mailbox settings.** R5's "cap max
   message/size per grain" uses `INBOUND_EMAIL_MAX_MESSAGES`/`_MAX_BYTES`
   (one active mailbox per grain); no new setting was added.
3. **No SMTP test button.** R4 allowed a diagnostic instead of a test button;
   the page shows config/TLS diagnostics and listener history without binding
   or sending.
4. **Enable/disable applies live.** Admin policy disable stops the listener
   immediately and enable starts it with current settings; the domain/bind/TLS
   files stay restart-required as M17-04/M17-05 documented.
5. **Audit action.** Policy changes write a dedicated `mail.policy` row per
   changed setting (not the generic `setting.update`), so the mail policy
   history is filterable; values are non-secret settings.

Tests (all pass; RED proven by mutating the audit write and the disabled-state
render):

- `internal/server/main/mail_test.go`: `TestGrainMailboxOwnerCanRotateDisable`,
  `TestGrainMailboxNonOwnerRefused`, `TestMailboxMutationRequiresCSRF` (plus the
  existing M17-04 endpoint tests).
- `internal/server/main/admin_mail_test.go`:
  `TestAdminMailPageRedactsAndAudits`, `TestAdminMailPageRequiresAdmin`.
- `internal/server/embed/jstest/mailbox.test.js`:
  `TestShellShowsDisabledMailState`, `TestMailboxCopyAccessibleNameAndStatus`
  and a non-owner notice case; `grain_panels.test.js` updated for the new
  section.
- Operator docs updated in the code commit: `doc/configure.md`,
  `doc/sharing.md`, `doc/troubleshoot.md`.

Definition of done: `make build`, `./scripts/run-tests.sh`,
`./scripts/run-js-tests.sh`, `go generate ./internal/browser/intl/...` and
`./scripts/doc-check.sh` pass. The browser walkthrough was not run; the shell
view is covered by the Node tests and the server seams by the HTTP tests.
