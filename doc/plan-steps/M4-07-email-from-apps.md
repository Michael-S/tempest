# M4-07 - Email from apps (EmailSendPort)

Milestone: M4 - App platform APIs
Plan item: M4.7
Depends on: M4-06b, M3-07a (settings store)
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

`capnp/email.capnp` defines `EmailSendPort` with a `send(message :EmailMessage)`
method (`EmailMessage` has from/to/cc/bcc/replyTo/subject/text/html/
attachments/date/messageId/references/inReplyTo). Before this step nothing
implemented it, and there was no way for an app to send mail.
`capnp/hack-session.capnp` already defines `HackSessionContext`, which extends
`Grain.SessionContext` with `EmailSendPort`; that is the interface upstream
Sandstorm serves as every app's session context.

The plan's compatibility matrix includes ttrss, which sends email
notifications; without this it fails.

## Goal

An app that holds the `EmailSendPort` (its session context, downcast — see R3)
can send mail through the server's configured SMTP, with the sender forced to
a platform-controlled address, rate limits, and an audit trail.

## Requirements

R1. `internal/server/main/email.go`: `emailSendPortImpl{server, grainID, accountID}`.
R2. Delivery via `SMTPConfig.SendMail` (`config.go:66-73`), which currently
   builds a raw message. Build a proper MIME message:
   - `From:` is **always** `SMTP_USERNAME` (the configured sender), with the
     app's requested `from.name` preserved as the display name and
     `Reply-To:` set to the app's `from.address` if it is a valid address.
     Never let an app forge an arbitrary `From` (SPF/DKIM failure and abuse).
   - `To`/`Cc`/`Bcc`: Bcc recipients are placed in the envelope only, never in
     headers.
   - `Subject`: RFC 2047 encode if non-ASCII.
   - `text` and/or `html`: `multipart/alternative`; attachments as
     `multipart/mixed` with `Content-Disposition` from the schema.
   - `Message-Id`, `Date`, `References`, `In-Reply-To` from the message if
     present, else generated.
R3. Capability delivery: serve every web session's `SessionContext` as
   `hack-session.capnp`'s `HackSessionContext` (`server.getWebSession`), which
   extends `Grain.SessionContext` with `EmailSendPort`, so an app can
   `castAs(Email.EmailSendPort)` (or `HackSessionContext`) and call `send`.
   The powerbox's manifest `powerboxApis` route cannot express this: a
   `PowerboxApi` describes an HTTP API the app exports to other apps, so no
   package can declare that it wants an `EmailSendPort`. Upstream uses this
   hack interface for exactly that reason; it is the pre-powerbox route the
   schema exists for. Recorded in `doc/powerbox.md`. There is no per-grain
   grant.
R4. Rate limit: 100 messages per grain per hour, 20 per minute; exceeding
   returns a `Failed` exception with a retry hint. Counters in memory, reset on
   restart (documented).
R5. Audit: every send inserts an `auditLog` row (`M3-07`) with grain id, account
   id, recipient count, and subject (truncated); never the body.
R6. If SMTP is not configured, the capability is not offered and a request
   returns a clear error ("email is not configured on this server").
R7. Size limits: total message 10 MiB, attachments 5 MiB each; reject with
   `Failed` and a clear message.
R8. Header injection: reject any address or subject containing CR/LF.

## Design

```go
type emailSendPortImpl struct {
    server *server
    grain  types.GrainID
    acct   types.AccountID
}
func (e emailSendPortImpl) Send(ctx context.Context, p email.EmailSendPort_send) error { ... }
```

MIME building: use `mime/multipart`, `mime/quotedprintable`, `net/mail`. Do not
pull in a mail library.

## Steps

1. `internal/server/main/email.go`: implementation + MIME builder.
2. Reuse `internal/server/main/ratelimit.go` (`M2-05`'s `rateLimiter`); do not
   add a second limiter.
3. Wire into the powerbox/manifest API path.
4. Tests.

## Tests

- `TestSendBuildsMime`: fake SMTP writer captures the message; assert From,
  Reply-To, To, Subject encoding, multipart structure, attachment.
- `TestBccNotInHeaders`.
- `TestFromCannotBeForged`: requested `from.address = ceo@bank.example` ->
  envelope/header From is the configured sender, Reply-To is the requested one.
- `TestHeaderInjectionRejected` (`\r\nBcc:`).
- `TestRateLimit`.
- `TestNotConfiguredError`.
- `TestAuditRowWritten`.
- `TestOversizeRejected`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with SMTP configured (e.g. MailHog), ttrss sends a test email; the
  audit log has a row.

## Pitfalls

- `SMTPConfig.SendMail` calls `smtp.SendMail` with `smtp.PlainAuth`; it does not
  support STARTTLS explicitly (it negotiates automatically) and has no timeout.
  Add a context-aware sender with a 30s timeout, or a hung SMTP server will
  block an app RPC forever.
- `smtp.PlainAuth` refuses to send credentials over an unencrypted connection to
  a non-localhost host. If the deployment uses a local relay without TLS, that
  is the error you will see - document it.
- Do not allow an app to send to arbitrary addresses at unlimited volume; that
  turns the server into an open relay for spam. The rate limit is a mitigation,
  not a fix; consider requiring owner approval for the first send (note it as a
  follow-up).
- Attachments are `Data` in capnp; a 5 MiB attachment is copied several times
  (capnp message, MIME buffer). Cap early, before building the message.

## Implementation notes

Status: implemented on `step/M4-07-email-from-apps`, merged to `main`.
`./scripts/run-tests.sh` and `make build` pass. The manual MailHog/ttrss DoD
was **not** run (needs an installed launcher and a relay); the fake-SMTP tests
cover the same seam.

### What exists now

- `internal/server/main/email.go` (new, 793 lines) is the whole feature:
  `emailSendPortImpl` 67, `Send` 115, `audit` 190, `readEmailMessage` 226
  (validation + size caps), `buildEmailMIME` 454, `buildEmailBody` 507,
  `buildAlternativeBody` 575, `writeBase64` 671, and the
  `sessionCtxImpl` adapters 690-795 (`Send`, `HintAddress`,
  `GetUserAddress`, `GetPublicId`, the `obsolete*` methods).
- `internal/server/main/server.go`: the session context is served as
  `hacksession.HackSessionContext_ServerToClient(...)` at 827 (was
  `grain.SessionContext_ServerToClient`); the two per-grain limiters are
  fields at 110-114 and built at 231-232.
- `internal/server/main/config.go`: `Configured()` 117, `smtpSendTimeout` 123,
  `SendMail` 127 (now delegates), `SendMailContext` 139.
- `auditActionEmail = "email.send"` (email.go:62).
- `doc/powerbox.md` gained an "Email from apps" section.

### Deviations

1. **R3's route.** A manifest `powerboxApis` entry cannot declare "this app
   wants an `EmailSendPort`": `capnp/package.capnp`'s `PowerboxApi` describes
   an HTTP API the app *exports* to other apps, with a name/path/tag/
   permissions. Upstream Sandstorm instead serves every web session's
   `SessionContext` as `hack-session.capnp`'s `HackSessionContext`, which
   extends `Grain.SessionContext` and `Email.EmailSendPort`, and apps
   `castAs(EmailSendPort)` and call `send`. That is implemented here; it
   needs no new ordinals, no shell change and no `ExternalApi` method, and it
   is the interface real apps were built against. Verified in the reference
   implementation (`shell/imports/server/gateway-router.js` builds
   `makeHackSessionContext` for ordinary web sessions).
2. **No per-grain grant.** The original Goal's "apps without the grant get
   nothing" does not survive deviation 1: any app with a session can send.
   Upstream is the same. The mitigations are the ones R2/R4/R5/R7 name: the
   sender is always the platform's `SMTP_USERNAME`, volume is capped per
   grain, every message is audited, and the message shape is restricted.
   R3's own text allows "the simplest correct route".
3. **R5 timing.** The audit row is written after a successful relay hand-off,
   so the trail lists messages that actually went out. A failed audit insert
   (or a failed commit) is logged and does not fail the app's call, because
   the mail is already sent and reporting failure would invite a duplicate.
4. **R4 accounting.** `rateLimiter.Allow` records the attempt as it checks,
   so a refused send still spends one slot in that window. That is
   deliberate: it keeps a retry loop from probing the relay. The refusal
   messages name the window and the limit.
5. **`hintAddress`** (schema: "Implementing this is optional") is accepted
   and discarded: the port is not bound to one address in release 1, so
   there is nothing to rebind.
6. **Message size is measured on decoded content** (text + html +
   attachments) before rendering, per the Pitfalls' "cap early": a message
   accepted at 9 MiB of attachments produces ~12 MiB on the wire after
   base64. The cap is a sanity bound against abuse, not a byte-exact wire
   limit.
7. **`getUserAddress` is extra surface the step did not name.** It returns
   the grain owner's primary verified `email` login credential and profile
   display name, matching upstream. It therefore tells an app the owner's
   address even though `M4-01` deliberately keeps email out of
   `X-Sandstorm-User-*`. If that privacy trade-off is rejected, make it
   `Unimplemented` like `getPublicId` was before `M6-02` implemented it.
8. **Port 465.** `SendMailContext` mirrors `smtp.SendMail`: plain dial, then
   STARTTLS when the server offers it. Implicit TLS (SMTPS on 465) is not
   supported, as before; a 465-only relay must be fronted by a local relay.
9. `getPublicId` stayed `Unimplemented` naming `M6-02` until `M6-02`
   implemented it (web publishing: public id allocation plus static serving
   from `sandbox/www`); the `obsolete*`
   methods report their removal (the token ones point at the account API
   tokens page after `M6-03a`, the IP ones name `M4-09`). They exist only
   because serving `HackSessionContext` requires the full method set.

### Tests

`internal/server/main/email_test.go`: `TestSendBuildsMime` (From/Reply-To/To/
Cc, RFC 2047 subject, multipart/alternative inside multipart/mixed, base64
attachment), `TestBccNotInHeaders`, `TestFromCannotBeForged`,
`TestHeaderInjectionRejected` (recipient address, subject, display name),
`TestRateLimit` (minute window, clock advance, hourly window, per-grain keys),
`TestNotConfiguredError`, `TestAuditRowWritten`, `TestOversizeRejected`
(per-attachment and whole-message), and
`TestSessionContextImplementsEmailSendPort`, which serves a real
`sessionCtxImpl` and calls `send` through an `EmailSendPort` cast while
`getSharedPermissions` still answers under `grain.SessionContext`.

RED was proven by mutating all enforcement sites at once (`hasNewline` ->
`false`, From -> the app's address, both limiter checks disabled, the audit
call removed, both size checks disabled, a Bcc header added) and confirming
each named test failed; the file was restored byte-for-byte afterwards
(md5 verified).

### Post-step line map (for later steps citing these files)

- `config.go`: `SMTPConfig` 98-102 (unchanged); new code 112-194 after
  `SendMail`; `SMTPConfigFromSettings` 196; `HTTPConfigFromSettings` 205.
  Everything after the old `SendMail` (line ~112) shifted by +78.
- `server.go`: `server.smtpSend` comment 104-106, limiter fields 110-114;
  `newServer` limiter init 231-232; the session-context construction 820-828
  (use of `hacksession` added, `p.SetContext` now converts to
  `grain.SessionContext` at 852). Additions above it are contiguous, so
  `getWebSession` moved from 700 to 710 (+10).
- `admin.go`: unchanged (`auditActionEmail` lives in `email.go` so the email
  constants stay together).
