# M6-04 - Inbound email and per-grain mailboxes

Milestone: M6 - Advanced/optional platform
Plan item: M6.4
Depends on: M4-07, M5-02
Blocks: nothing
Size: 6-8 weeks (only if required)

## Context

Sandstorm can route inbound mail to grains (an app gets a mailbox address and
receives messages as activity/notifications). Tempest has `capnp/email.capnp`
and, since `M4-07`, sending: an app downcasts its session context to
`HackSessionContext`/`EmailSendPort` and calls `send`. There is still no SMTP
listener, no mailboxes, no storage. `capnp/hack-session.capnp` also defines
`HackEmailSession` (`extends Grain.UiSession, Email.EmailSendPort`), the
upstream shape for an app that *receives* mail; a receive implementation should
grow there or in a designed interface rather than inventing a port.

This is a large feature with a large abuse surface. The plan says "only if
required". Do not start it speculatively.

## Goal

If required: `<random>@<mailDomain>` addresses route mail into a grain, the app
sees it via an activity/notification or a capability, and the owner can disable
or rotate the address.

## Requirements (if scheduled)

R1. Setting `INBOUND_MAIL_DOMAIN` (empty = disabled) and
   `INBOUND_SMTP_LISTEN` (default `127.0.0.1:2525`, never public by default).
R2. SMTP server: `github.com/emersion/go-smtp` (mature, supports STARTTLS,
   limits, and per-session context). Enforce:
   - max message 25 MiB, max 100 recipients, max 1 message/second per sender
   - recipient addresses must be known mailbox ids, else 550
   - no open relay: only accept mail addressed to the mail domain
R3. Table `mailboxes(id TEXT PRIMARY KEY, grainId TEXT, createdAt, revokedAt)`
   with `id` = base64url; the address is `id@INBOUND_MAIL_DOMAIN`.
R4. Storage: raw message at
   `<localstatedir>/sandstorm/mail/<grainID>/<id>/<timestamp>.eml`, with a
   `mailboxes` index; cap 1000 messages / 500 MiB per grain, oldest evicted.
R5. Delivery to the app: use the existing activity mechanism (`M4-06`) with a
   `notification` pointing at the message path, plus an HTTP endpoint
   `GET /grain/<id>/mail/<messageId>` available to the grain's session so the
   app can fetch it. `HackEmailSession` in `capnp/hack-session.capnp` is the
   schema's receive shape, but it needs a session of its own and a mail source;
   do not reinvent it, and do not add a new capnp interface without a design
   review.
R6. Spam/abuse: require SPF/DKIM validation (or document that the upstream MTA
   must do it), reject mail from the server's own domain, and rate-limit per
   mailbox.
R7. UI: per-grain "Email address" with copy/rotate/disable.

## Steps (if scheduled)

1. `capnp/email.capnp`: only if a receive interface is approved (design review
   first).
2. `schema.go`: `mailboxes` table.
3. `internal/server/mail/inbound.go`: SMTP server, limits, storage.
4. `internal/server/main/mail.go`: delivery into activity + the fetch endpoint.
5. Shell: address management.
6. `make build`.

## Definition of done (if scheduled)

Not applicable until the feature is approved. The gate: a named deployment
requires inbound mail and accepts the operational burden (MX record, TLS cert
for the mail domain, spam handling).

## Pitfalls

- Running an SMTP listener on the public internet without SPF/DKIM/DMARC and
  spam filtering makes the server a spam relay and gets the IP blocklisted.
  Terminate SMTP at a real MTA and deliver to Tempest over localhost, or do not
  ship this.
- Mail content is attacker-controlled and often hostile; never render it in the
  shell without sanitisation, and never execute attachments.
- Message storage grows without bound; the eviction policy is mandatory, not a
  nice-to-have.
