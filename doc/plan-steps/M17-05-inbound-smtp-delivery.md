# M17-05 - Inbound SMTP listener and grain delivery

Milestone: M17 - Sandstorm parity completion
Plan item: M17.5
Depends on: M17-04
Blocks: M17-06
Size: 3-4 days
Status: planned

## Context

M17-04 adds mailboxes, message rows, storage, and eviction. The SMTP listener
does not exist. Sandstorm uses an inbound MTA path and supports MIME groups and
`undisclosed-recipients`; the reference changes `90d4e6768` and `8eff5cc97`
must be included. The `M6-04` deferred step recommends `go-smtp` and warns not
to expose public SMTP without upstream MX/SPF/DKIM/DMARC. Line numbers are as of
Tempest commit `9e1fb85`.

## Goal

When inbound mail is enabled, a configured SMTP listener accepts messages for
known grain addresses, stores the raw message, delivers an activity
notification with a session-authenticated fetch path, and also delivers the
message through the Sandstorm-compatible `HackEmailSession` receive capability;
unknown/local-part or open-relay traffic is rejected.

## Requirements

R1. Add `INBOUND_SMTP_LISTEN` (default `127.0.0.1:2525`, loopback only unless
   explicitly changed) and `INBOUND_SMTP_TLS_CERT_FILE`/`KEY_FILE` optional;
   setting `INBOUND_MAIL_DOMAIN` enables the listener; disabling it stops the
   listener cleanly on server shutdown.
R2. Start the listener in a server-owned goroutine with cancel/done lifecycle
   matching other background loops. Accept STARTTLS when configured; refuse
   plaintext auth/passwords; no authentication is required for inbound mail.
   Bind loopback by default and log a warning for non-loopback binds.
R3. Enforce limits before buffering/allocating: max message 25 MiB, max 100
   recipients, 1 message/second per sender, max 5 concurrent sessions; respond
   552/451 as appropriate. Reject recipient domains other than
   `INBOUND_MAIL_DOMAIN` (no open relay) and unknown/revoked/disabled local
   parts with 550 without revealing whether the address exists.
R4. Parse RFC 5322 with a MIME parser supporting address groups and
   `undisclosed-recipients`; record envelope sender (first mailbox, not an
   arbitrary header), message-id, subject as untrusted text, and message size.
   Never render HTML or execute attachments. Reject malformed/oversized MIME
   cleanly.
R5. Store through M17-04's mailbox package, honoring eviction. On a storage
   failure return a temporary SMTP failure and leave no row/file residue. On
   success create a `notifications`/activity entry (using the existing
   activity/notification schema) linking to a grain-scoped fetch URL and mark
   it unread; do not put the raw message body in the notification.
R6. Add `GET /grain/{id}/mail` and `GET /grain/{id}/mail/{messageId}` (or the
   app-session route chosen in Design) that requires the grain's live web
   session/permission and the same CSRF/origin rules as other mutating grain
   routes. Return raw `message/rfc822` with `Content-Disposition:
   attachment` and `X-Content-Type-Options: nosniff`; never inline HTML. Add
   session-authenticated read/delete operations (`POST
   /grain/{id}/mail/{messageId}/read`, `DELETE /grain/{id}/mail/{messageId}`,
   CSRF-protected) so an app may mark a message read or delete it; the raw
   fetch route alone never changes read/delete state.
R7. Do not claim SPF/DKIM/DMARC validation in Tempest; document that the
   upstream MTA must authenticate/filter. Reject mail whose envelope sender
   domain equals `INBOUND_MAIL_DOMAIN`. Add audit rows for listener start/stop
   and accepted/rejected counts (not message bodies).
R8. Deliver each stored message to the app through the Sandstorm receive
   capability as well: call `UiView.newSession` with `HackEmailSession`
   (`capnp/hack-session.capnp`) as `sessionType`, obtain the returned
   `HackEmailSession` capability (extends `UiSession` and `EmailSendPort`),
   and invoke `EmailSendPort.send` with the parsed `EmailMessage`. Reuse the
   session for subsequent messages and release it on container stop. If the
   app cannot be started or refuses the session, log a sanitized diagnostic
   and do not fail SMTP acceptance (the message remains fetchable via R6).
   The receive capability is one-way: an app marks read/delete only through
   R6's session-authenticated endpoints, not through `EmailSendPort`.

## Design

Implement `internal/server/mail/inbound.go` with a `Server` type owning the
smtp.Server, a `Deliver(mailbox, parsedMessage, raw)` callback, and a
`Close(ctx)` that waits for in-flight deliveries. The server supervisor starts
it after the DB opens and stops it before the DB closes. Use the mailbox
lookup and storage methods from M17-04; do not duplicate SQL. Delivery fans out
to both surfaces required by the design choice: the existing activity
notification + fetch/read/delete routes, and a per-grain `HackEmailSession`
capability obtained through the container's `UiView.newSession` (with a
package-level seam for tests so the capability can be faked and observed).
Sanitize all diagnostics; never log message bodies or raw headers.

## Steps

1. Add settings and server wiring/lifecycle.
2. Implement SMTP session/auth/limits and recipient resolution.
3. Implement MIME parsing and storage; add notification/fetch/read/delete
   routes and the `HackEmailSession` capability delivery.
4. Add tests including listener shutdown, restart, and receive-capability
   delivery/refusal.
5. Update docs (`configure.md`, `sharing.md`/grain pages, troubleshooting).

## Tests

- `TestInboundSMTPRejectsUnknownAddressWith550`.
- `TestInboundSMTPRejectsOtherDomainNoRelay`.
- `TestInboundSMTPMessageSizeAndRecipientLimits`.
- `TestInboundSMTPGroupedAndUndisclosedRecipients`.
- `TestInboundSMTPStoresCancelledOnFailure`.
- `TestInboundMailFetchRequiresGrainSessionAndIsAttachment`.
- `TestInboundSMTPStopsWithServerShutdown`.
- `TestInboundSMTPRejectsOwnDomainSender`.
- `TestInboundSMTPDeliversToHackEmailSession`.
- `TestInboundSMTPHackEmailSessionFailureDoesNotRejectMail`.
- `TestInboundMailReadAndDeleteRequireSessionAndCSRF`.

## Legacy import parity

No schema change beyond M17-04; record that imported grains have no mail
messages and no addresses. Notification/activity rows follow existing import
rules (none imported).

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Tests use a loopback listener on an ephemeral port and a temp data dir; no
public network.

## Pitfalls

- SMTP is attacker-controlled input; cap all buffers and never log raw message
  bodies or headers that may contain secrets.
- A handler that returns a success code after a failed DB/file write loses mail.
- Do not add authentication to inbound SMTP; use TLS/relay policy instead.
- Avoid a goroutine that reads settings after server shutdown without a done
  channel.
- The `HackEmailSession` capability is bound to the grain's container session;
  re-acquire it after a container restart or standby wake instead of using a
  stale client, and release it rather than leaking refs across restarts.
- Do not make read/delete possible through the unauthenticated fetch URL; both
  operations require the grain session and CSRF rules.
