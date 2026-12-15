# M6-03b - API token serving

Milestone: M6 - Advanced/optional platform
Plan item: M6.3 (part b of two; part a is `M6-03a`)
Status: implemented
Depends on: M6-03a, M4-01 (identity headers), M5-06 (wildcard TLS)
Blocks: nothing
Size: 2-3 weeks

## Context

`M6-03a` creates, lists, and revokes hashed API tokens. Nothing serves grain
requests with them yet. Sandstorm's WebKey style puts the token in the host
label (`<token>.<root>`), or accepts `Authorization: Bearer`.

The `M6-03a` seam this step consumes: migration 17's `apiTokens` table and
`internal/server/database/apitokens.go` (`APIToken`, `APITokenByHash`,
`TouchAPIToken`; `Revoked()`/`Expired(now)` helpers; `ErrNoSuchAPIToken`).
Rows carry `delivery` (`host` | `bearer`, chosen at creation), a raw sha256
`tokenHash` (32 bytes; the plaintext is a 43-character base64url string), and
for account-wide rows `grainId IS NULL` with `permissions = ''`. A revoked
row stays in the table (for audit) and `APITokenByHash` returns it, so the
handler must check `Revoked()`/`Expired()`. `TouchAPIToken` is already
implemented for R8's throttled last-used update. Legacy import maps Sandstorm
webkey API tokens as `delivery = 'bearer'` rows.

## Goal

A request bearing a valid token reaches the scoped grain's HTTP API with the
token's permissions, no cookies, strict headers, CORS for browser callers, a
rate limit, and audit sampling. Revoked/expired tokens fail closed.

## Requirements

R1. Host routing: `<token>.<root>` where the label is the base64url token
   itself. A request to that host:
   - resolves the token hash, checks expiry/revocation
   - builds an anonymous-ish session for the token's account + grain with the
     token's permissions (reuse `M0-02`'s resolution shape, but use the token's
     set)
   - serves it through the grain's `WebSession` (`ServeApp`), with no cookies
   - never exposes the shell's capnp API on a token host
R2. `Authorization: Bearer <token>` on the root host is the alternative. Support
   one form per token (chosen at creation) and document it; do not silently
   accept both. The choice is already stored in `apiTokens.delivery` by
   `M6-03a` (`host` or `bearer`); honour it. A token in the wrong form is
   refused, not retried in the other.
R3. Account-wide tokens (`grainId IS NULL`) require an explicit grain in the
   path/header and re-check the account's live permissions for that grain.
   Their `permissions` column is empty by construction; it is never the
   authority for an account-wide token.
R4. CORS: `OPTIONS` preflight for API hosts with
   `Access-Control-Allow-Origin: *` only for token hosts (they are bearer
   credentials; there are no cookies to leak), `Allow-Headers:
   Authorization, Content-Type`, `Max-Age: 600`.
R5. Headers: strip `Set-Cookie`, add `X-Sandstorm-*` identity headers as for a
   normal session (`M4-01`), with the token's permissions.
R6. Audit: every 100th request per token (to bound log volume) writes an
   `auditLog` row; creation/revocation are already audited by `M6-03a`.
R7. Rate limit: 600 requests/minute per token; 429 on excess.
R8. The token's last-used timestamp is updated at most once per minute, not on
   every request.

## Design

```go
r.Host("{token:[A-Za-z0-9_-]{22,64}}." + root).HandlerFunc(s.serveApiToken)
```

Resolve -> build a `session.GrainSession`-equivalent in memory (do not seal a
cookie) -> `getWebSession` variant that accepts explicit permissions.

## Steps

1. `internal/server/main/apitoken.go`: host handler, bearer path, CORS, headers,
   rate limit, audit sampling, last-used update.
2. `server.go`: register the token host before the static/root routes.
3. Tests.
4. `make build`.

## Tests

- `TestTokenHostServesGrain`.
- `TestBearerTokenServesGrain`.
- `TestRevokedToken403`.
- `TestExpiredToken403`.
- `TestTokenPermissionsEnforced` (a read-only token cannot POST).
- `TestNoCookiesInTokenResponses`.
- `TestCORSHeaders`.
- `TestAPITokenRateLimit` (named `TestRateLimit` in the step; renamed because
  `internal/server/main` already defines `TestRateLimit` for email limits, as
  `M6-02` and `M4-09b` also had to do).
- `TestTokenHostCannotReachCapnpApi`.
- `TestAccountWideTokenChecksPerGrainPermissions`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: create a token for a grain, `curl -H 'Host: <token>.<root>' ...`
  returns the app's response; revoke and confirm 403.

## Pitfalls

- Token hosts must not be able to reach the shell's capnp API or the root
  routes. The host handler must only serve the grain.
- Wildcard TLS is required (`M5-06`); a token host under a cert that does not
  cover `*.<root>` fails before reaching your code.
- Do not log the token; log the hash prefix. Do not put the token in `Referer`
  or redirect URLs.
- A token in a hostname appears in DNS and TLS SNI; document the privacy
  trade-off and the Bearer alternative.
- `database.APITokenByHash` returns revoked and expired rows too; fail closed
  on `Revoked()`/`Expired(now)` and on `ErrNoSuchAPIToken` (403, no hint which
  check failed). Also refuse when the token's account is disabled
  (`database.AccountDisabled`) or its grain is trashed (`GrainTrashed`):
  a token bypasses the normal grant lookup, so `getWebSession` alone will not
  catch either.

## Implementation notes

Implemented on `main` as commit `1530f3b` (`M6-03b: serve grain HTTP API
through API tokens`). No database schema change, so the legacy importer and
the `M7-05a` parity table are unchanged.

Files and post-step line map:

- `internal/server/main/apitoken.go`: the serving section starts at line 56
  (`apiTokenLabelPattern` at 62, `apiTokenGrainHeader` at 82). New functions:
  `bearerTokenFromRequest` (94-119), `authenticateAPIToken` (120-181),
  `serveAPITokenHost` (182-198), `serveAPIToken` (199-259),
  `touchAPIToken` (260-284), `recordAPITokenUse` (285-321), and
  `stripSetCookieWriter` (322-360).
- `internal/server/main/server.go`: token-host route at 499-507; bearer
  dispatch wrapper wired at 841 with `dispatchBearerToken` at 847-861;
  `webSessionOptions` at 870; `getWebSession` at 863-878 now delegates to
  `getWebSessionWithOptions` (880-1093); API token limiters initialized at
  286-288.
- `internal/server/main/permissions.go`: `sizePermissions` (97-105) and
  `permissionsString` (106-123).
- `internal/server/main/session-context.go`: `permissionCap` field on
  `sessionCtxImpl`; passed into `TieToUser` (78-149) and checked in
  `ClaimRequest` (218-321).
- `internal/server/main/tied.go`: `tiedPermissions.cap` checked in `resolve`
  (145-171).
- `internal/server/main/admin.go`: `auditActionAPITokenUse = "apitoken.use"`
  at line 70.

Behavior:

- A host token is `<token>.<root>`; a bearer token is
  `Authorization: Bearer <token>` on the root host, dispatched before the
  router so no shell route shadows a grain path. Each token accepts only its
  stored `delivery`; the wrong form is refused with 403 and never retried in
  the other form.
- A grain-scoped token serves its grain with its stored permission set
  (padded/truncated to the app's current permission list), treated as the
  session's authority rather than the account's live grant. An account-wide
  token takes the grain from `X-Tempest-Grain` (see deviation 1) and
  re-resolves the account's live permissions on every request (the session
  cache key includes that live digest, so a grant change opens a new session
  and a revoked grant answers 403).
- Authentication fails closed with one generic 403 for: unknown token, wrong
  delivery, revoked, expired, disabled/deleted account, missing grain
  (account-wide without the header), unknown grain, trashed grain.
- Responses on a token host carry `Access-Control-Allow-Origin: *`; `OPTIONS`
  on a token host is answered 204 with the preflight headers without
  validating the token (a preflight carries no credential). Bearer responses
  on the root host get no wildcard origin because the root host has cookies.
- Requests are served through a `session.GrainSession` built in memory
  (`SessionID = "apitoken:<hash hex>"`, deterministic tab id, no cookie
  sealed); `UserInfo` gets the token's permission set, the M4-01 identity id
  and the account profile through the existing `newSession` path (Tempest does
  not write `X-Sandstorm-*` itself; the bridge derives them from `UserInfo`,
  as for any session). Incoming `Cookie` and `Authorization` headers are
  removed before the app sees the request and any app `Set-Cookie` is stripped
  before headers are committed.
- Rate limit: 600 requests/minute per token, keyed by token hash; excess 429.
  Audit: one `apitoken.use` row per 100 requests per token (target = hash hex,
  detail = folded `METHOD /path`, never the token). Last use: touched on the
  first valid request and at most once per minute thereafter.
- `/_capnp-api` on a token host or via a bearer request is 404. Token hosts
  and bearer requests never reach the shell's static routes or capnp API.

### Deviations

1. **Account-wide grain selection uses the `X-Tempest-Grain` request header.**
   R3 said "path/header"; the user chose a header so app paths are untouched
   and both delivery forms work. A grain-scoped token refuses a header naming a
   different grain (403). R4's `Access-Control-Allow-Headers` therefore lists
   `Authorization, Content-Type, X-Tempest-Grain` rather than only the two R4
   names, so an account-wide token works from a browser preflight.
2. **`tieToUser` and `claimRequest` are capped by the token's permission set.**
   The user chose to cap token sessions in addition to re-checking the
   account's live grant; otherwise a restricted token could borrow a wider
   live grant through a tied capability. Ordinary sessions leave the cap nil.
3. **Cookies and `Authorization` are stripped and `/_capnp-api` is blocked on
   token paths.** The clarifying question timed out, so the recommended option
   was taken: the app never sees the browser's cookies or the bearer header,
   `Set-Cookie` from the app is stripped, and `/_capnp-api` answers 404 on both
   token forms. Bearer requests are dispatched before the router so no shell
   route can shadow an app path; a Bearer header on a non-root host is ignored
   (host-delivered tokens use the host label).
4. **Token-host route pattern is `[A-Za-z0-9_-]{22,64}` and is registered after
   the public-site host route.** Generated tokens are 43 characters while a
   public id is 22; registering the public host first keeps a 22-character
   public id from ever being read as a token.
5. **`apitoken.use` is the new audit action name** (R6 did not name one); R4's
   CORS preflight is answered without token validation.
6. **Manual DoD not run** (no installed launcher / wildcard TLS setup on this
   host); the host-serving, bearer, revocation, expiry, permission, cookie,
   CORS, rate-limit, audit, capnp-block, account-wide and tied-cap paths are
   covered by tests. A baseline `./scripts/run-tests.sh` run failed only on the
   pre-existing `TestConnectProxiesBytes` TempDir-cleanup flake; the final run
   passed.

### Tests

Named tests in `internal/server/main/apitoken_serving_test.go`:
`TestTokenHostServesGrain`, `TestBearerTokenServesGrain`,
`TestRevokedToken403`, `TestExpiredToken403`,
`TestTokenPermissionsEnforced`, `TestNoCookiesInTokenResponses`,
`TestCORSHeaders`, `TestAPITokenRateLimit`, `TestAPITokenAuditSampling`,
`TestTokenHostCannotReachCapnpApi`,
`TestAccountWideTokenChecksPerGrainPermissions`, plus
`TestDisabledAccountToken403`, `TestAPITokenLastUsedThrottled` and
`TestTieToUserCappedByTokenPermissions`. RED was proven by 17 compiling
mutations (host handler, bearer dispatch, delivery-form check, revocation,
expiry, disabled account, fixed-permission authority, response and request
cookie stripping, CORS origin, rate limiter, audit sampler, capnp block,
account-wide live permissions, grain-mismatch refusal, last-used throttle and
the `tieToUser` cap). `internal/server/main/server_test.go`'s `fakeMainView`
gained an optional `webSessionServer` field so serving tests can return a
real test WebSession. `./scripts/run-tests.sh -count=1` and `make build` pass.
