# M4-07 - Email from apps (EmailSendPort)

Milestone: M4 - App platform APIs
Plan item: M4.7
Depends on: M4-06b, M3-07a (settings store)
Blocks: nothing
Size: 2-3 days

## Context

`capnp/email.capnp` defines `EmailSendPort` with a `send(message :EmailMessage)`
method (`EmailMessage` has from/to/cc/bcc/replyTo/subject/text/html/
attachments/date/messageId/references/inReplyTo). Nothing implements it, and
there is no way for an app to send mail.

The plan's compatibility matrix includes ttrss, which sends email
notifications; without this it fails.

## Goal

An app that is granted the `EmailSendPort` capability can send mail through the
server's configured SMTP, with the sender forced to a platform-controlled
address, rate limits, and an audit trail. Apps without the grant get nothing.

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
R3. Capability delivery: apps get the port through the powerbox
   (`M4-04a` descriptor matching) or through a manifest `powerboxApis` entry
   (`capnp/package.capnp` `PowerboxApi{name, displayInfo, path, tag,
   permissions}`). For release 1, support the manifest path: when a package
   declares an email API, the platform offers the capability at session start
   via `SessionContext.offer` semantics, or the app requests it. Implement the
   simplest correct route and document it in `doc/powerbox.md`.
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
