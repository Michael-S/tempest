# M6-03b - API token serving

Milestone: M6 - Advanced/optional platform
Plan item: M6.3 (part b of two; part a is `M6-03a`)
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
