# M17-24 - Admin system-log download with single-use tokens

Milestone: M17 - Sandstorm parity completion
Plan item: M17.24
Depends on: M3-07b, M5-02
Blocks: nothing
Size: 1-2 days
Status: planned

## Context

Tempest logs through journald/`tempest logs` and has per-grain debug rings,
but no admin browser download of system logs. Sandstorm `dev` uses single-use
Map-backed tokens for system-log downloads (commit `fc11776b0`) to avoid a
static secret URL. The admin panel and CSRF/audit patterns are in
`internal/server/main/admin*.go` and templates. Line numbers are as of commit
`9e1fb85`.

## Goal

An admin can click a log-download control, receive a short-lived single-use
URL, and download a bounded current system log without putting a reusable
secret in browser history or logs.

## Requirements

R1. Capture or read a bounded system log source: prefer recent journald/systemd
   output via the existing service/log helper, falling back to the server's
   stdout ring/file; cap size and line count. Never read arbitrary paths.
R2. Add `POST /admin/logs/token` (admin + CSRF) that mints a random 128-bit
   token stored hashed in memory with TTL (e.g. 5 minutes), bound to the admin
   account/session. `GET /admin/logs/download/{token}` validates once, streams
   the bounded log with `text/plain`, `nosniff`, `Content-Disposition:
   attachment`, and consumes the token even if streaming fails.
R3. Add admin UI link/button that requests a token and navigates/opens the
   one-use URL; warn that the file may contain sensitive operational data.
   Audit token creation/download (never the token value) with actor.
R4. Ensure logging itself redacts secrets and does not log the token; rate
   limit token minting and cap concurrent downloads. Compatible with non-systemd
   deployments via the fallback.
R5. Add tests for admin/auth/CSRF, single use, expiry, bound size, and audit;
   document in `doc/troubleshoot.md`/`doc/configure.md`.

## Design

Implement a small `logDownloadTokens` registry on the server (same patterns as
powerbox token registries): mutex, hash key, expiry sweep, bounded entries,
consume on first valid request. The streaming handler reads the log through an
injectable `LogSource` interface so tests assert bounds without touching the
host.

## Steps

1. Add log source interface and token registry.
2. Add admin routes/templates and audit.
3. Add tests and operator docs.

## Tests

- `TestAdminLogTokenSingleUseAndExpires`.
- `TestAdminLogTokenRequiresAdminAndCSRF`.
- `TestAdminLogDownloadBoundedAndAttachment`.
- `TestAdminLogTokenNotLoggedAndAuditRecorded`.
- `TestAdminLogFallbackWithoutSystemd`.

## Legacy import parity

No schema change; no import mapping. Audit rows use existing `auditLog` and are
not imported from Sandstorm (documented).

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh` if shell
changed; `./scripts/doc-check.sh`.

## Pitfalls

- A static token URL leaks through logs/referrers; make it single-use and
  short-lived.
- A log read must be bounded and never follow symlinks or arbitrary paths.
- Consuming the token must happen even if the client disconnects.
