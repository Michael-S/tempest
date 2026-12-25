# M17-04 - Inbound email addresses and mailbox model

Milestone: M17 - Sandstorm parity completion
Plan item: M17.4
Depends on: M4-06a, M5-03
Blocks: M17-05, M17-06
Size: 1-2 days
Status: implemented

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

## Implementation notes

Implemented in plan order. Summary:

- **Settings** (appended to `capnp/settings.capnp`): `INBOUND_MAIL_DOMAIN`
  (text, empty), `INBOUND_EMAIL_ENABLED` (bool, false),
  `INBOUND_EMAIL_MAX_MESSAGES` (text, `1000`), `INBOUND_EMAIL_MAX_BYTES`
  (text, `536870912` = 500 MiB). All are read live. `INBOUND_EMAIL_ENABLED`
  defaults to false unless `INBOUND_MAIL_DOMAIN` is set: when the flag is left
  at its schema default and a domain is configured, inbound mail is enabled;
  an explicitly stored or env `false` keeps it off even with a domain. An
  empty domain always disables all addresses.
- **Migration 21 (`mailboxes`)** in `migrations.go`: creates `mailboxes`
  (`id`, `grainId REFERENCES grains(id) ON DELETE CASCADE`, `createdAt`,
  `revokedAt`, `rotatedFrom`) with `mailboxes_grain` and a partial unique index
  `mailboxes_one_active` on `(grainId) WHERE revokedAt IS NULL` (one active
  address per grain, R4), and `mailMessages` (`id`, `mailboxId REFERENCES
  mailboxes(id) ON DELETE CASCADE`, `grainId`, `receivedAt`, `size`, `path`,
  `messageId`, `sender`, `subject`, `readAt`) with
  `mailMessages_mailbox_received(mailboxId, receivedAt)` and
  `mailMessages_grain`. Next free migration is **22**. The migration runs on
  fresh and upgraded (version 20) databases (`TestMailboxMigrationUpgradesVersion20`).
  `PermanentlyDeleteGrain` deletes `mailMessages` and `mailboxes` explicitly
  before the grain row; `purgeGrain` removes the grain's mail directory after
  the transaction commits.
- **Database API** in `internal/server/database/mailboxes.go`: `Mailbox`,
  `MailMessage`, `CreateMailbox`, `RotateMailbox`, `RevokeMailbox`,
  `MailboxByLocalPart` (live only), `MailboxByID`, `ActiveMailboxForGrain`,
  `MailboxesForGrain`, `InsertMailMessage`, `MailMessageByID`,
  `MailMessagesForMailbox`, `MailMessagesForGrain`, `MailboxMessageStats`,
  `EvictMailboxMessages`, `MarkMailMessageRead`, `DeleteMailMessage` and
  `DeleteMailbox`. `id` is 16 random bytes in unpadded base64url
  (`tokenutil.Gen128Base64`), never derived from grain/account ids. Revoked
  addresses are invisible to `MailboxByLocalPart`, so rotation/revocation
  takes effect immediately with no cache to invalidate.
- **Storage/eviction** in new `internal/server/mail`: `Store` owns a mail root
  directory and the database, with `Config{Domain, MaxMessages, MaxBytes,
  Enabled}`. `ResolveAddress` requires an active config, an exact domain match
  and a live mailbox (unknown/revoked/disabled all return `ok=false`).
  `StoreMessage` writes `<dir>/<grain>/<mailbox>/<message>.eml` via
  temp+rename with 0700 directories and 0600 files *before* inserting the
  row, evicts the oldest messages beyond the count/byte limits, and removes
  evicted files only after the transaction commits. `DeleteMessage` and
  `DeleteMailbox` remove rows first and files after the commit;
  `RemoveGrainFiles` removes a deleted grain's tree. No startup reconciler was
  needed because the write-before-insert order already guarantees no row can
  point at a missing file; orphan files from a crash are harmless.
- **Owner-facing API** in `internal/server/main/mail.go` (routes registered in
  `server.go`): `GET /grain/{id}/mailbox`, `POST
  /grain/{id}/mailbox/rotate`, `POST /grain/{id}/mailbox/enable`, `POST
  /grain/{id}/mailbox/disable`. All are JSON and owner-only
  (`requireGrainOwner`); mutations require the `X-Tempest-CSRF` header via
  `requireShellCSRF`. Responses include the enabled state, domain, current
  address and the full address history (revoked rows included). Mutations
  return 409 when inbound mail is disabled. The shell controls are completed
  in `M17-06` (implemented).
- **Legacy parity**: `M7-05a` gained `mailboxes` and `mailMessages` rows (no
  source mapping; imported grains start with no address) and
  `doc/migrate-from-sandstorm.md` carries the matching rows.
  `TestImportDoesNotCreateMailboxes` asserts both tables exist in a migrated
  target and the fixture import creates no rows.

Choices and deviations (numbered):

1. **Enabled default.** `INBOUND_EMAIL_ENABLED` is a bool whose schema default
   is `false`; the server treats the *default* (neither env nor DB set) as
   "enabled iff a domain is configured", which implements "default false
   unless domain set" while still letting an explicit `false` disable inbound
   mail with a domain configured. `settings.Origin` distinguishes the two.
2. **Endpoint shape.** The owner API is `/grain/{id}/mailbox` with
   `/rotate`, `/enable`, `/disable` sub-routes (the M17-06 planned route
   name), rather than `/account/...`; it reuses the existing session and
   CSRF header checks. The shell UI was added by `M17-06` (implemented).
3. **Storage path in the database.** `mailMessages.path` stores the path
   relative to `<localstatedir>/sandstorm/mail` so the database remains valid
   if the localstatedir moves; `mail.Store` validates the path stays inside
   its root.
4. **Text numeric settings.** `INBOUND_EMAIL_MAX_MESSAGES` and
   `INBOUND_EMAIL_MAX_BYTES` are text settings (like the other byte/count
   settings in `settings.capnp`); non-positive or unparseable values fall
   back to the defaults.
5. **Message reclamation on revoke.** Revoking/rotating keeps the old
   mailbox's stored messages (rows and files) for history, as R4 asks for
   revoked rows; only deleting a mailbox or the grain removes the files.
6. **No `Reconcile` call at startup.** The file-before-row write order makes
   a row pointing at a missing file impossible; the optional reconciler was
   not added, so a crash may leave an unreferenced `.eml` until the grain is
   purged.

Tests (all pass; RED proven by mutations of the live-lookup predicate and
eviction loop):

- `internal/server/mail/mail_test.go`: `TestMailboxRoundTripAndLookup`,
  `TestMailboxRotateRevokesOldAddressImmediately`,
  `TestMailMessageEvictionByCountAndBytes`,
  `TestGrainDeleteCascadesMailboxAndFiles`,
  `TestMailboxUnknownWhenDomainDisabled`,
  `TestMailboxAddressNotDerivedFromIDs`.
- `internal/server/main/mail_test.go`:
  `TestMailboxEndpointsRequireOwnerAndCSRF`,
  `TestMailboxDisabledWhenDomainUnset`.
- `internal/server/database/migrations_test.go`:
  `TestMailboxMigrationUpgradesVersion20` (the fresh-database path is
  covered by `TestFreshDatabaseMigratesToLatest`).
- `internal/server/database/legacy/mail_import_test.go`:
  `TestImportDoesNotCreateMailboxes`.

Definition of done: `make build`, `./scripts/run-tests.sh`,
`./scripts/doc-check.sh` (plus the full `make check` run). The manual
browser/API walkthrough was not run; the handler path is covered by the
HTTP tests above.
