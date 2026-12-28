# M17-24 - Admin system-log download with single-use tokens

Milestone: M17 - Sandstorm parity completion
Plan item: M17.24
Depends on: M3-07b, M5-02
Blocks: nothing
Size: 1-2 days
Status: implemented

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

## Implementation notes

Implemented in `internal/server/main/systemlog.go` (with tests in
`systemlog_test.go`, template `templates/admin-logs.html`, and the admin-home
link).

- **Log source (R1).** There was no existing server-side service/log helper;
  the step's "existing helper" premise was stale (only the CLI `tempest logs`
  runs `journalctl -u tempest`). The server now has `systemLogSource`:
  `journalRunner` runs `journalctl -u tempest -n 1000 --no-pager
  --output=short-iso` with a 10 s timeout and a 256 KiB tail buffer, and
  `systemLogReader` prefers it and falls back to `ringLogSource` when
  journalctl is missing, fails, or returns nothing. `Main` now wraps the
  logger's writer in `io.MultiWriter(os.Stdout, ring.WriterFor("stdout"))` with
  a `logging.NewRing(logging.DefaultMaxLines)` and passes it to the server via
  the new `Config.SystemLogRing` field. Bounds are 1000 lines (`maxSystemLogLines`,
  the ring's `DefaultMaxLines`) and 256 KiB (`maxSystemLogBytes`, the ring's
  `DefaultMaxBytes`); `boundSystemLog` re-applies both to the source's result,
  keeping the tail and starting at a complete line. No filesystem path is ever
  read.
- **Token registry (R2).** `systemLogTokenRegistry` keeps sha256 hashes of
  128-bit base64url tokens (`tokenutil.Gen128Base64`) in memory, TTL 5 minutes,
  at most 32 entries (expired entries swept on issue, closest-to-expiry evicted
  when full), bound to the admin account id and `session.IDKey(sessionID)`.
  `Take` deletes a known entry on every attempt, so a token is single use even
  when expired or presented by another session; the download handler checks
  the admin session with `requireAdmin` first and answers 404 for any invalid,
  expired, foreign or already-used token. The token is consumed before the
  log source is read, so a read failure or client disconnect cannot replay it.
- **Routes and UI (R2/R3).** `GET /admin/logs` renders the warning ("sensitive
  operational data"), the explanation and a CSRF-protected form posting to
  `POST /admin/logs/token`; the POST audits `log.token` (target = admin
  account, detail empty) and answers 303 to
  `/admin/logs/download/{token}`. `GET /admin/logs/download/{token}` audits
  `log.download` (same shape) before reading and streams `text/plain;
  charset=utf-8` with `X-Content-Type-Options: nosniff`,
  `Content-Disposition: attachment; filename="tempest.log"`, `Cache-Control:
  no-store` and an exact `Content-Length`. A new **System log** link was added
  to `/admin`, and i18n keys (`admin.logs.*`, `admin.nav.logs_desc`) were added
  to `en.json`.
- **Limits and redaction (R4).** Minting is rate limited by the existing
  `rateLimiter` at 10/minute per admin account (429), and at most 4 downloads
  stream concurrently (429; the check runs before `Take`, so a refusal does not
  burn the token). Neither handler logs the token or request URL; audit details
  never carry it. Secret redaction stays in `logging.RedactAttr` (unchanged).
- **Tests.** All five named tests plus `TestAdminLogDownloadConcurrencyCap`
  in `internal/server/main/systemlog_test.go` (single use, expiry, session
  binding, admin/CSRF/unauthenticated refusals, size and line bounds plus
  attachment headers and 503-on-read-error, audit rows and no-token-in-log,
  journald preference and ring fallback). RED proven by eight mutations of
  `systemlog.go` (keep-on-take, ignore expiry, ignore binding, disable byte
  bound, disable line bound, log the token, disable fallback, disable CSRF).
- **Deviations.** (1) R1 named an "existing service/log helper" that did not
  exist; the journald runner and stdout ring were added instead. (2) The
  registry stores hashed tokens in memory as required, but binding is to both
  account and session, so a copied link from a different admin session is
  refused. (3) A dedicated `GET /admin/logs` page was added (R2 only named the
  two endpoints); the POST redirects to the download URL, which is usable once
  and only in the minting session. (4) The bounded entry cap (32) is an
  addition beyond the step's wording.
- **Definition of done.** `make build`, `./scripts/run-tests.sh -count=1`,
  `./scripts/doc-check.sh` pass. The shell was not changed, so
  `./scripts/run-js-tests.sh` was not required. The manual browser/systemd
  download was not run (no installed systemd layout on this host) and is
  covered by the handler tests with injected log sources.
- **Legacy import parity.** No database schema change and no new table; the
  audit rows use the existing `auditLog`. `import.go` and the `M7-05a` parity
  table are unchanged.
