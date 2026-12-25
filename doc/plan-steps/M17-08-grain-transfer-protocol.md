# M17-08 - Server-to-server grain transfers

Milestone: M17 - Sandstorm parity completion
Plan item: M17.8
Depends on: M17-07, M2-01, M5-01
Blocks: M17-09
Size: 3-4 days
Status: planned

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
