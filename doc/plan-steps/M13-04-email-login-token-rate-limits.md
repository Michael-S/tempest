# M13-04 - Rate-limit email login-token delivery

Milestone: M13 - Security audit hardening
Plan item: M13.4 (audit finding 3)
Depends on: nothing
Blocks: M13-06 (both touch the login-email flow; M13-06 sets Depends on this step)
Size: half a day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). `sendEmailAuthToken`
(`internal/server/main/shell_bridge_auth.go:34-133`) validates the address,
stores a single-use sturdy ref and sends the magic-link mail through the
configured SMTP relay. It has no rate limit. Its two callers are:

- `POST /shell/api/login/email` (`shell_bridge_auth.go:142-173`), which requires
  a live session plus the `X-Tempest-CSRF` header (a guest session is live);
- `Authenticator.sendEmailAuthToken` over the browser capnp API
  (`internal/server/main/external-api.go:326-331`), reachable with the same
  guest/user session.

Guest-session creation is limited to 10 per hour per IP
(`internal/server/main/anonymous.go:20-22`), but one guest session can call the
login-email endpoint without limit and mail arbitrary addresses through the
server's SMTP relay. The server already has in-memory limiters for app email
and admin SMTP tests (`server.go:105-135`, `333-352`; implementation in
`ratelimit.go`), and `smtpLimiter` (`admin_apps.go:434`) is the closest
precedent for a 429 response on a mail-sending endpoint.

Line numbers are as of commit `1efc46f`.

## Goal

Both login-email entry points refuse with a rate-limit error (HTTP 429 on the
shell bridge; a failed capnp exception on the Authenticator) when one target
address or one source session exceeds documented per-window quotas, before a
new sturdy ref is stored or a message is sent. Single sends and the existing
token flow are unchanged.

## Requirements

R1. Add two in-memory `rateLimiter`s to the `server` struct, initialised in
   `newServer` beside `anonLimiter`/`smtpLimiter` (`server.go:333-352`):

   - `loginEmailAddressLimiter`: 5 requests per 15 minutes, keyed by the
     normalized target address (`strings.ToLower(addr)` after
     `sanitizeEmailLoginAddress` succeeds);
   - `loginEmailSourceLimiter`: 10 requests per hour, keyed by the calling
     session key.

   Put the constants beside the other mail limits, e.g. in
   `shell_bridge_auth.go` or `server.go`:

   ```go
   const (
       loginEmailAddressLimit  = 5
       loginEmailAddressWindow = 15 * time.Minute
       loginEmailSourceLimit   = 10
       loginEmailSourceWindow  = time.Hour
   )
   ```

R2. Define `var errLoginEmailRateLimited = errors.New("too many login email
   requests; try again later")` (or a `shellEmailLoginError` with status 429).
   `sendEmailAuthToken` must:

   1. keep the demo-mode and address-validation checks first (an invalid
      address must not consume quota);
   2. check the source limiter first, then the address limiter, before storing
      a sturdy ref or calling SMTP (a spamming session must not burn target
      addresses' quota);
   3. charge the source attempt first; a refused source must not consume the
      target address's quota. A target-address refusal still leaves the
      source attempt charged (this is that session's own budget). Use the
      same check order on every call and test refused/refused cases.

R3. Change the internal signature to carry a source key, e.g.
   `sendEmailAuthToken(ctx context.Context, rawAddress, sourceKey string)`.
   Callers:

   - shell bridge handler: `sourceKey` from the live session
     (`sessionRateKey(sess)`; use base64url of `sess.SessionID`, with a
     stable fallback such as `"unknown"` if empty);
   - capnp Authenticator: `sessionRateKey(api.userSession)`.

   Do not key on the target address alone for both limits: the finding is
   also a single-session spam vector against many recipients.

R4. Shell handler maps `errLoginEmailRateLimited` to
   `s.writeJSONError(w, http.StatusTooManyRequests, err.Error())` and logs at
   debug (no stack trace, no address in the log unless the existing debug
   convention logs it). Do not treat rate limiting as a 500. The capnp path
   returns the error message through `exc.Failed` like other failures.

R5. Existing server tests that create a `&server{}` literal and do not go
   through `newServer` must not panic if they call login-email; either
   initialise the fields in `newServer` only (then all real/test servers via
   `newTestServer` are covered) and guard nil with a clear comment, or use a
   lazy helper. Prefer `newServer` initialisation plus an assertion in the
   test fixture; grep `sendEmailAuthToken` callers (there are only two
   production callers above).

R6. Do not add a persistent database table or a new setting; losing the
   limiter on restart is acceptable, matching `anonLimiter`/`smtpLimiter`.
   Do not change email content or token lifetime.

## Design

```go
func sessionRateKey(sess session.UserSession) string {
    if len(sess.SessionID) == 0 {
        return "unknown"
    }
    return base64.RawURLEncoding.EncodeToString(sess.SessionID)
}
```

Place the checks after `sanitizeEmailLoginAddress`:

```go
addr, err := sanitizeEmailLoginAddress(rawAddress)
if err != nil { ... }
if !s.loginEmailAddressLimiter.Allow(strings.ToLower(addr)) {
    return errLoginEmailRateLimited
}
if !s.loginEmailSourceLimiter.Allow(sourceKey) {
    return errLoginEmailRateLimited
}
```

Both limiters are in-memory and keyed maps are bounded by `rateLimiter`
(`M13-09` changes its full-map behaviour; do not duplicate that logic here).
If the address limiter allows a request and the source limiter refuses it,
that is a refusal for that request; document whether the address attempt
should be counted on a source-refused call (recommended: check the source
limiter first, then address, to avoid burning target quota from a spamming
source — pick one order and test it).

## Steps

1. Add the two limiters and constants; initialise in `newServer`
   (`server.go:333-352`).
2. Add `sessionRateKey` and the rate-limit error; thread `sourceKey` through
   `sendEmailAuthToken` and both call sites.
3. Map the error to 429 in `handleShellLoginEmail`; keep the capnp error path.
4. Add tests in `internal/server/main/shell_bridge_auth_test.go` (extend the
   existing fixture style at `:89-146` using `srv.smtpSend`, `csrfFor`,
   `addLiveSession`, `serveHTTP`).
5. Run the focused tests and the full package suite.

## Tests

- `TestShellLoginEmailRateLimitedByAddress`: with one live session and a
  recording `smtpSend`, five `POST /shell/api/login/email` requests for the
  same address return 200 and send five mails; the sixth returns 429 with
  `{"error": ...}` and does not call `smtpSend`. A different address from a
  different session is still allowed until its own address limit.
- `TestShellLoginEmailRateLimitedBySession`: one live session sends to ten
  distinct valid addresses (200, ten sends); the eleventh distinct address
  returns 429; a different live session can still send to a fresh address.
- `TestShellLoginEmailInvalidAddressNotCounted`: invalid addresses return 400
  and do not consume the address/source quota (prove by sending the allowed
  number of valid requests afterwards).
- `TestShellLoginEmailUnauthenticatedUnaffected`: no session still returns
  401 before any limiter check (no panic with nil session).
- Re-run `TestShellLoginEmailSendsToken` and `TestShellLoginEmailDemoRefused`
  unchanged (the demo check must run before the limiter).

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l` clean on touched files; `go test ./internal/server/main/ -run
  'TestShellLoginEmail' -count=1` passes.
- `go test ./internal/server/main/ -count=1` passes, including
  `TestDemoModeDisablesEmail`.
- `make check` passes.

## Pitfalls

- Several existing tests share one process and can inherit limiter state if
  they build a server once; each test creates a new `newTestServer`, so the
  limiters are fresh, but package-level constants must not be mutated by
  tests. To exercise limits without sleeping, use `SetClock` on the server's
  limiter fields (as `anonymous_test.go:248-260` does) or construct the server
  in the test after changing documented window variables only if you make
  them variables; do not shorten production windows silently.
- `sanitizeEmailLoginAddress` returns the parsed bare address; normalize case
  for the key so `Alice@Example.com` and `alice@example.com` share the quota.
  Keep the original address in the mail/token row (do not rewrite the mail
  recipient).
- Check both limits before opening the DB transaction or generating the sturdy
  ref. A rate-limited call must leave no row and send no mail.
- The shell bridge error body is JSON; use `writeJSONError`, not `http.Error`,
  so the shell's `apiFetch` surfaces the message.
- `api.userSession` may be zero for a connection that never authenticated;
  `sessionRateKey` must not slice a nil ID.
- Do not count the *same* request twice because the shell handler and
  `Authenticator` both call the shared function; charge the limiters once
  inside `sendEmailAuthToken`, not in each caller.
- `M13-06` adds a confirmation POST to the same login flow; keep the limiter
  applied to the *send* endpoint, not the token-consumption endpoint, so a
  user clicking the link is unaffected.

## Implementation notes

Implemented as specified; no database schema change, so the importer and
`M7-05a` parity table are untouched.

- `internal/server/main/server.go` adds `loginEmailAddressLimiter` and
  `loginEmailSourceLimiter` to `server`, initialised in `newServer` beside
  `smtpLimiter`.
- `internal/server/main/shell_bridge_auth.go` holds the four limit constants,
  `errLoginEmailRateLimited`, and `sessionRateKey` (base64url of
  `sess.SessionID`, `"unknown"` when the id is empty). `sendEmailAuthToken`
  now takes `sourceKey` and checks the demo-mode and address-validation rules
  first, then charges the source limiter, then the address limiter keyed by
  `strings.ToLower(addr)`; both checks happen before the transaction and
  SMTP. A refused source attempt leaves the target address's quota untouched.
  The limiter fields are nil-guarded so a bare `&server{}` fixture cannot
  panic, though all servers built through `newServer`/`newTestServer` have
  them.
- The shell handler passes `sessionRateKey(sess)` and maps
  `errLoginEmailRateLimited` to HTTP 429 via `writeJSONError` with a debug
  log (no stack trace or address); the capnp `Authenticator` passes
  `sessionRateKey(a.api.userSession)` and surfaces the message through
  `exc.Failed` as before.
- Tests added in `internal/server/main/shell_bridge_auth_test.go`:
  `TestShellLoginEmailRateLimitedByAddress` (including case-insensitive
  address sharing and a second session), `TestShellLoginEmailRateLimitedBySession`
  (including a refused source not consuming the target address's quota),
  `TestShellLoginEmailInvalidAddressNotCounted`,
  `TestShellLoginEmailUnauthenticatedUnaffected` (plus `sessionRateKey`
  empty/id cases); `TestShellLoginEmailSendsToken` and
  `TestShellLoginEmailDemoRefused` pass unchanged. RED proven by four
  mutations (source limiter disabled, address limiter disabled, address
  checked before source, 429 remapped to 500).
- `gofmt -l` clean on touched files; focused tests, the full
  `internal/server/main` package, and `make check` pass.
  `M13-06`'s dependency on this step is satisfied; `M13-05` was next in plan
  order and has since been implemented; `M13-06` is next.
