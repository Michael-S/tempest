# M6-03 - HTTP APIs and WebKeys

Milestone: M6 - Advanced/optional platform
Plan item: M6.3
Depends on: M3-09 (admin), M4-01, M0-07
Blocks: nothing
Size: 4-6 weeks

## Context

`capnp/api-session.capnp` and `capnp/hack-session.capnp` exist; nothing
implements them. Sandstorm's WebKeys let a user mint a bearer token that gives
an external program (a CLI, a mobile app) access to a specific grain over HTTP
at `https://<token>.<root>` or via `Authorization: Bearer`.

## Goal

A user can create an API token scoped to one grain (or to their whole account),
see it once, revoke it, and use it with `curl` against the grain's HTTP API.
Tokens are hashed at rest and audited.

## Requirements

R1. Tables:

```sql
CREATE TABLE IF NOT EXISTS apiTokens (
  tokenHash BLOB PRIMARY KEY, accountId TEXT NOT NULL, grainId TEXT,  -- NULL = account-wide
  label TEXT NOT NULL, permissions VARCHAR NOT NULL, createdAt INTEGER NOT NULL,
  expiresAt INTEGER, lastUsedAt INTEGER, revokedAt INTEGER
);
```

R2. UI: "API tokens" page with create (label, grain or account-wide, expiry,
   permissions), show-once token, list (hash prefix, label, grain, last used),
   revoke.
R3. Host routing: `<token>.<root>` where the token label is the base64url token
   itself (Sandstorm's WebKey style). A request to that host:
   - resolves the token hash, checks expiry/revocation
   - builds an anonymous-ish session for the token's account + grain with the
     token's permissions (reuse `M0-02`'s resolution, but take the token's set)
   - serves it through the grain's `WebSession` (`ServeApp`), with no cookies
   - `Authorization: Bearer <token>` on the root host is an alternative; support
     one form and document it (host form is simpler and matches Sandstorm)
R4. `ApiSession`/`HackSession` servers: implement the minimal methods the
   schemas define for creating tokens from within an app (read the schemas;
   `HackSession` is a legacy/testing interface - return Unimplemented with a
   message unless an app in the matrix needs it).
R5. CORS: `OPTIONS` preflight for API hosts with
   `Access-Control-Allow-Origin: *` only for token hosts (they are bearer
   credentials; there are no cookies to leak), `Allow-Headers:
   Authorization, Content-Type`, `Max-Age: 600`.
R6. Headers: strip `Set-Cookie`, add `X-Sandstorm-*` identity headers as for a
   normal session (`M4-01`), with the token's permissions.
R7. Audit: every token creation/revocation and every 100th request per token
   (to bound log volume) writes an `auditLog` row.
R8. Rate limit: 600 requests/minute per token.
R9. Tokens are shown once; only the hash is stored (`sha256`, same convention as
   `sturdyRefs`).

## Design

```go
r.Host("{token:[A-Za-z0-9_-]{22,64}}." + root).HandlerFunc(s.serveApiToken)
```

Resolve -> build a `session.GrainSession`-equivalent in memory (do not seal a
cookie) -> `getWebSession` variant that accepts explicit permissions.

## Steps

1. `schema.go`: `apiTokens`.
2. `internal/server/main/apitoken.go`: create/list/revoke, host handler, CORS.
3. `capnp/external.capnp`: token management methods for the shell.
4. Shell: tokens page.
5. `make build`.

## Tests

- `TestCreateTokenShowsOnceAndStoresHash`.
- `TestTokenHostServesGrain`.
- `TestRevokedToken403`.
- `TestExpiredToken403`.
- `TestTokenPermissionsEnforced` (a read-only token cannot POST).
- `TestNoCookiesInTokenResponses`.
- `TestCORSHeaders`.
- `TestRateLimit`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: create a token for a grain, `curl -H 'Host: <token>.<root>' ...`
  returns the app's response; revoke and confirm 403.

## Pitfalls

- A token in a hostname appears in DNS queries and TLS SNI. That is Sandstorm's
  design; document it and prefer `Authorization: Bearer` over TLS for sensitive
  deployments. Do not offer both silently - pick one per token at creation.
- Token hosts must not be able to reach the shell's capnp API. The host handler
  must only serve the grain, nothing else.
- Wildcard TLS is required (`M5-06`); a token host under a cert that does not
  cover `*.<root>` fails before reaching your code.
- Do not log the token; log the hash prefix.
