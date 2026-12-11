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
   accept both.
R3. Account-wide tokens (`grainId IS NULL`) require an explicit grain in the
   path/header and re-check the account's live permissions for that grain.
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
- `TestRateLimit`.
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
