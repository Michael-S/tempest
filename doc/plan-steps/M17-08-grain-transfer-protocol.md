# M17-08 - Server-to-server grain transfers

Milestone: M17 - Sandstorm parity completion
Plan item: M17.8
Depends on: M17-07, M2-01, M5-01
Blocks: M17-09
Size: 3-4 days
Status: implemented (2026-12-25); see Implementation notes.

## Context

Sandstorm has a transfers flow (`shell/imports/server/transfers-server.js`):
an outgoing token lets another server list/pull a user's grains, and an
incoming token lets this server download a grain backup from a remote source
(`/transfers/list`, `/downloadBackup/<token>`), with destination validation
and SSRF-safe address pinning. Tempest has no transfer protocol; it only has
local grain backup/restore (M17-07). Line numbers are as of commit `9e1fb85`.

## Goal

Two Tempest servers can transfer selected grains in either direction using
short-lived user-authorized tokens, with SSRF-safe downloads, quota checks,
and the same backup/restore integrity rules as local backups.

## Requirements

R1. Add database tables for incoming/outgoing transfers (tokens stored only
   as SHA-256 hashes, user id, destination/source, created/expires, status,
   optional selected grain ids; cancel/cleanup on user request and expiry).
   Transfer tokens are single-use-per-operation or short-lived as specified by
   the design choice; never log raw tokens.
R2. Add authenticated JSON endpoints on the root host:
   - `POST /transfers/outgoing` creates an outgoing authorization for the
     caller's grains and returns a token and URL-safe list URL;
   - `GET /transfers/list` (Bearer token) lists eligible grain metadata
     (id, appId, appVersion, packageId, title, size, lastUsed) and only the
     owner's non-trashed grains;
   - `GET /transfers/backup/{grainId}` (Bearer token) streams a Sandstorm-
     format backup after ownership/token checks;
   - `POST /transfers/incoming` accepts `{source, token}` and pulls the list,
     validates source URL (`http`/`https`, no path/query/userinfo),
     resolves addresses through the existing SSRF policy, and pins the
     socket to the checked address during download (no DNS rebinding);
   - `POST /transfers/incoming/{id}/cancel` and listing/detail routes.
R3. Enforce destination/source allowlist policy, HTTPS requirement outside
   localhost, max transfer size/time, per-user quota, and concurrent transfer
   limit. Do not auto-install apps: if the grain's appId/package is absent,
   reject that grain with a clear per-grain status and leave existing grains
   untouched.
R4. Download to a temp file/staging dir with bounded size, validate the
   Sandstorm zip/metadata, then restore via M17-07; on any error remove the
   staging file and never leave a partial grain row. Record transfer status
   and audit events (no tokens/URLs with secrets).
R5. Use the server's existing origin/CSRF/session rules for user-facing routes;
   Bearer token routes reject cookies/alternate auth and compare hashes with
   constant-time handling. Expire tokens and purge unclaimed transfers.
R6. Add docs describing firewall/MX-like reachability, that both servers need
   compatible app packages installed, and that transfer does not import
   sharing links.

## Design

Put the HTTP protocol in `internal/server/main/transfers.go` and backup/zip
logic in `internal/server/main/backup.go`; add a `database/transfers.go`
package. Use an injectable HTTP client/dialer (resolver + pinned address) so
tests can assert the address check without a real network. Model transfer
states in the DB so a restart does not execute a lost token.

## Steps

1. Add schema and DB methods/V1 migration with import note.
2. Add token endpoints/list/backup and authorization checks.
3. Add incoming download, staging, restore, cancellation, cleanup.
4. Add SSRF pinning tests and policy integration.
5. Add docs and tests.

## Tests

- `TestTransferListOnlyOwnedLiveGrains`.
- `TestTransferTokenHashedAndExpiredRejected`.
- `TestTransfersRejectPrivateNetworkAndDnsRebinding` (fake resolver/dial).
- `TestTransferMissingAppRejectedWithoutDbChange`.
- `TestTransferRestoreStagingCleansOnFailure`.
- `TestTransferCrossUserTokenCannotList`.
- `TestTransferCancelledBeforeDownload`.

## Legacy import parity

Add a schema migration and map Sandstorm `incomingTransfers`/
`outgoingTransfers` if they exist in snapshots (likely no portable data; if no
source, record "no source mapping" and add a fixture assertion). Do not import
raw tokens; imported tokens must be expired/removed.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Tests run two in-process servers over httptest with temp directories and a
fake container/DB; no external network or privileged sandbox.

## Pitfalls

- Never fetch a source URL without checking every resolved address and
  pinning the connection; a second DNS lookup can imply SSRF.
- Do not accept a backup that names an app not installed and create a broken
  grain; report per-grain status.
- Tokens in query strings can leak in logs; use headers where the protocol
  allows and redact everywhere.

## Implementation notes

Implemented 2026-12-25. New files: `internal/server/database/transfers.go`
(`Transfer`/`TransferGrain`/`LiveGrain` types and queries), migration **22**
(`transfers` and `transferGrains` tables; next free version is **23**),
`internal/server/main/transfers.go` (policy/settings helpers, token hashing,
the `/transfers/...` handlers, SSRF-pinned client, background worker and purge
hook), and `internal/server/main/transfers_test.go`. `server.go` registers the
routes, lets `/transfers/` past `dispatchBearerToken` (so an outgoing token is
not mistaken for an API token), caches the transfer policy transport, and
cancels/waits transfer workers in `Release`; `purge.go` runs
`expireAndCleanupTransfers` hourly; `backup.go` factors
`encodeGrainBackupMetadataForFormat` out of `authorizeGrainBackup`;
`database/admin.go`'s `DeleteAccount` deletes the account's transfers;
`capnp/settings.capnp` adds five transfer settings (documented in
`doc/configure.md` and `env.sh.example`), `settings.Validate` checks the two
numeric limits, and `doc/transfers.md` (linked from `doc/index.md`,
`mkdocs.yml`, `doc/backup.md`, `doc/configure.md`) documents the protocol,
reachability and policy.

Protocol summary: `POST /transfers/outgoing` returns a 64-hex token once and
stores only its SHA-256 hash (`tokenHash`); `GET /transfers/list` and
`GET /transfers/backup/{grainId}` authenticate only the Bearer header (an
opaque 403 for missing/invalid/expired/cancelled tokens or a cookie alone),
list only the owner's selected live grains, and stream the grain in the
Sandstorm format (M17-07). `POST /transfers/incoming` previews the remote list
without storing anything; with `grains` selected it creates an incoming
transfer with per-grain `pending` rows and a background worker downloads each
grain to a temp file bounded by `TRANSFERS_MAX_BYTES`, validates it as a
Sandstorm backup, checks the app is installed via `packageForRestore`, and
restores via `restoreGrainData`. `GET /transfers` and `GET /transfers/{id}`
list/read the caller's transfers, and `POST /transfers/{incoming,outgoing}/{id}/cancel`
cancels idempotently (the incoming worker's context is cancelled). Audit
actions are `transfer.outgoing.create`, `transfer.incoming.create`,
`transfer.backup`, `transfer.cancel`, `transfer.complete`, carrying transfer
or grain ids and host/count details, never tokens.

- **Settings (deviation 1).** R3 requires allowlist/size/concurrency policy,
  so M17-08 adds the five settings M17-09 R1 named (`TRANSFERS_ENABLED`
  default true, `TRANSFERS_ALLOW_PRIVATE` default false,
  `TRANSFERS_MAX_BYTES` default 2 GiB, `TRANSFERS_MAX_ACTIVE` default 1,
  `TRANSFERS_ALLOWED_HOSTS` empty). They are live-editable; invalid numeric
  values fall back to the default with a warning and `settings.Validate`
  rejects them on save. M17-09's R1 is updated to expose them in the admin
  page rather than add them again.
- **Incoming token storage (deviation 2).** R1 says tokens are stored only as
  SHA-256 hashes. Outgoing tokens are hash-only; an incoming transfer must
  present the remote bearer token again for every per-grain download, so the
  remote token is stored sealed under the session key (`tokenSealed`, the
  `sturdyRefs.token` precedent from M4-03a) and never logged. A database leak
  alone cannot use it.
- **Per-user quota (deviation 3).** Tempest has no account-level storage
  quota (`DISK_QUOTA_BYTES` is per grain), so R3's quota/limit is enforced as
  the per-transfer byte cap (`TRANSFERS_MAX_BYTES`), the per-account
  concurrent incoming limit (`TRANSFERS_MAX_ACTIVE`, 429), and the normal
  per-grain disk quota on restored grains.
- **Token lifetime and cleanup (deviation 4).** Tokens expire after 24 hours
  (package variable `transferTokenTTL`, shortened in tests) and can be
  cancelled early. The hourly purge marks expired outgoing tokens expired and
  deletes finished transfers (and their grain rows) older than 7 days.
- **Incoming API shape (deviation 5).** `POST /transfers/incoming` is
  two-phase: without `grains` it returns the remote list as a preview (nothing
  stored), with `grains` it starts the pull (202). This serves M17-09's select
  flow. An outgoing cancel route (`POST /transfers/outgoing/{id}/cancel`) is
  added symmetrically although R2 named only the incoming one.
- **Format (deviation 6).** The incoming worker requires a Sandstorm-format
  backup (R4) and rejects a legacy `var/` backup; `/transfers/backup` always
  writes Sandstorm format. Restore reuses M17-07's reader and staging path, so
  traversal entries are rejected and a failure removes the temp download,
  staging directory and any partial grain row.
- **Metadata limits (deviation 7).** `lastUsed` is derived from the sandbox
  directory mtime (`grains` has no lastUsed column) and `size` from
  `grains.diskUsed` (which updates on the 5-minute disk-quota pass).
- **Restart (deviation 8).** In-flight incoming transfers are not resumed: the
  workers stop on `Release`, and their rows finish as cancelled/failed. The
  remote token is never re-executed from a previous process.
- **Test seam (deviation 9).** `transferHTTPTransport` (nil = the SSRF-policy
  transport, same seam pattern as `installURLTransport`) lets the two-server
  `httptest` round trip run over loopback. The production policy is tested
  separately: private/loopback/link-local refusals via `transferPolicy()`,
  DNS-rebinding pinning via a fake resolver and recording dialer, allowlist
  and URL-shape rules, and a handler refusal with no transport injected.
- **Legacy import parity.** Migration 22 adds the tables with no source
  mapping: Sandstorm snapshots carry no exportable transfer records and raw
  tokens are never imported. `TestImportDoesNotCreateTransfers` asserts the
  migrated target has both tables and zero rows; the M7-05a parity table row
  and `doc/migrate-from-sandstorm.md` row are added. `DeleteAccount` deletes
  the account's transfers.
- **Tests.** The seven named tests: `TestTransferListOnlyOwnedLiveGrains`,
  `TestTransferTokenHashedAndExpiredRejected`,
  `TestTransfersRejectPrivateNetworkAndDnsRebinding`,
  `TestTransferMissingAppRejectedWithoutDbChange`,
  `TestTransferRestoreStagingCleansOnFailure`,
  `TestTransferCrossUserTokenCannotList`,
  `TestTransferCancelledBeforeDownload`, plus
  `TestTransferEndToEndRestoresGrain` (two in-process servers over httptest,
  preview -> select -> restored sandbox file, audit rows without the token),
  `TestTransfersDisabledAndOffline`, `TestTransferSettings` and the legacy
  `TestImportDoesNotCreateTransfers`. RED proven by seven compiling
  mutations: disabling the expiry check, dropping the `deletedAt` filter from
  `OwnedLiveGrains`, using `ALLOW_PRIVATE_NETWORK` for the transfer policy,
  disabling the restore traversal check, fabricating a package when none is
  installed, disabling the cancel worker signal, and writing the legacy backup
  format from the transfer backup route.
- **Verification.** `make build`, `./scripts/run-tests.sh -count=1`,
  `./scripts/doc-check.sh` pass; `go test -race ./internal/server/main -run
  TestTransfer` passes. The manual two-host/firewall DoD was not run (no
  second host or public DNS); it is covered by the in-process two-server test
  and the policy tests. **`M17-09` is next in plan order.**
