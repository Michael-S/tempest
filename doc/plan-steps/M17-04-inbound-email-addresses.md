# M17-04 - Inbound email addresses and mailbox model

Milestone: M17 - Sandstorm parity completion
Plan item: M17.4
Depends on: M4-06a, M5-03
Blocks: M17-05, M17-06
Size: 1-2 days
Status: planned

## Context

Outbound app email exists (`M4-07`, `capnp/email.capnp`), but there is no
inbound address, mailbox, or SMTP listener. The deferred `M6-04` file fixes
the mailbox shape and the operational warnings (SPF/DKIM/DMARC, hostile
attachments, bounded storage). Use `capnp/hack-session.capnp`
`HackEmailSession` as the receiving shape rather than inventing a second
receive interface. Line numbers are as of Tempest commit `9e1fb85`.

## Goal

Each grain can own one or more public mail addresses when inbound mail is
enabled, with a durable mailbox record, owner controls, and storage quotas;
no SMTP listener is required yet.

## Requirements

R1. Append settings: `INBOUND_MAIL_DOMAIN` (empty disables all inbound mail),
   `INBOUND_EMAIL_MAX_MESSAGES` (default 1000),
   `INBOUND_EMAIL_MAX_BYTES` (default 500 MiB per grain), and
   `INBOUND_EMAIL_ENABLED` (default false unless domain set).
R2. Add migration tables:
   - `mailboxes(id TEXT PRIMARY KEY, grainId TEXT NOT NULL REFERENCES grains(id) ON DELETE CASCADE, createdAt INTEGER NOT NULL, revokedAt INTEGER, rotatedFrom TEXT)`;
   - `mailMessages(id TEXT PRIMARY KEY, mailboxId TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE, grainId TEXT NOT NULL, receivedAt INTEGER NOT NULL, size INTEGER NOT NULL, path TEXT NOT NULL, messageId TEXT, sender TEXT, subject TEXT, readAt INTEGER)`.
   Indexes for eviction (`mailboxId, receivedAt`) and lookup by address.
   `id` is 16 random bytes base64url, no padding; the address is
   `id@INBOUND_MAIL_DOMAIN`.
R3. Provide database methods (in `internal/server/database`, never SQL in
   handlers): create/rotate/revoke mailbox, lookup live mailbox by local part,
   list addresses for a grain, insert message, list/evict oldest beyond
   count/byte limits, mark read, delete message/files. Deleting a grain or
   mailbox removes its stored messages and files.
R4. Enforce one active address per grain unless `M17-06` adds aliases; rotating
   creates a new id and revokes the old immediately so an old address stops
   resolving. Revoked rows stay for audit/history; a revoked address returns
   unknown to SMTP.
R5. Storage layout `<localstatedir>/sandstorm/mail/<grainID>/<mailboxID>/<messageID>.eml`,
   created with owner-only permissions. The file is written via temp+rename
   before the DB row is inserted; a crash cannot leave a row pointing at a
   missing file (reconcile on startup if needed).
R6. Add per-grain public address support in the database for the shell/admin
   to read; a disabled domain means no addresses are active and the later SMTP
   listener does not start.

## Design

Represent a mailbox independently of the grain's keyring so revoking an email
address does not alter sharing. The local part is an opaque random token; do
not derive it from grain id or account id. Keep the address lifecycle in the
database and the filesystem helper in a small `internal/server/mail` package
so `M17-05` can call it without importing HTTP handlers.

## Steps

1. Add settings and migration DDL; extend import parity.
2. Add database queries and tests.
3. Add `internal/server/mail` mailbox/store helpers and eviction.
4. Add shell API / owner-facing address endpoints (display can be completed in
   M17-06); ensure CSRF and owner authorization.
5. Add tests for rotation, revocation, cascade deletion, and eviction.

## Tests

- `TestMailboxRoundTripAndLookup`.
- `TestMailboxRotateRevokesOldAddressImmediately`.
- `TestMailMessageEvictionByCountAndBytes` (oldest evicted, files removed).
- `TestGrainDeleteCascadesMailboxAndFiles`.
- `TestMailboxUnknownWhenDomainDisabled`.
- `TestMailboxAddressNotDerivedFromIDs`.

## Legacy import parity

Add rows to `M7-05a-import-fixtures-and-mappings.md` for `mailboxes` and
`mailMessages`: Sandstorm has no equivalent durable mailbox table in the
snapshot (record "no source mapping; imported grains start with no address")
and add a test asserting imported data does not create mailboxes. The new
tables must be present in a migrated target.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Migration test covers fresh and upgraded databases; filesystem tests use a
temp localstatedir seam, not the host install.

## Pitfalls

- A revoked address must not be accepted by a cached lookup; always resolve
  live or invalidate on rotate.
- Do not delete the `.eml` files before the DB transaction commits.
- Do not make the random mailbox id guessable or use the grain id.
