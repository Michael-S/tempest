# M6-03a - API tokens: model and management

Milestone: M6 - Advanced/optional platform
Plan item: M6.3 (part a of two; part b is `M6-03b`)
Depends on: M3-09 (admin), M0-07
Blocks: M6-03b
Size: 1-2 weeks

## Context

`capnp/api-session.capnp` exists and nothing implements it. `capnp/hack-session.capnp`
is implemented to the extent `M4-07` needed: every web session's
`SessionContext` is served as `HackSessionContext`, whose `send` is live and
whose token methods (`obsoleteGenerateApiToken`/`ListApiTokens`/
`RevokeApiToken`) are `Unimplemented` stubs naming this step.
Sandstorm's WebKeys let a user mint a bearer token that gives
an external program access to a specific grain over HTTP. This part adds the
data model and management UI; serving requests with the token is `M6-03b`.

## Goal

A user can create an API token scoped to one grain (or their whole account),
see it once, list it, and revoke it. Only the hash is stored, and all
mutations are audited.

## Requirements

R1. Table:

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
R3. Tokens are shown once; only the hash is stored (`sha256`, same convention as
   `sturdyRefs`). Never log the token, only the hash prefix.
R4. `ApiSession`/`HackSession` servers: implement the minimal methods the
   schemas define for creating tokens from within an app (read the schemas;
   `HackSession` is a legacy/testing interface - return Unimplemented with a
   message unless an app in the matrix needs it).
R5. Audit: every token creation/revocation writes an `auditLog` row
   (`M3-07b`).
R6. Validate permissions against the app's current permission list, exactly as
   `M0-02`'s resolution does; never store a token with more permissions than the
   creator holds at creation time.

## Design

The create path resolves the creator's permissions, intersects with the
requested set, and stores the result as the same `t/f` string used by
`keyringEntries`. The plaintext token is generated once and returned in the
create response only.

## Steps

1. `schema.go`: `apiTokens` (+ migration helper).
2. `queries.go`: create/list/revoke/lookup by hash.
3. `internal/server/main/apitoken.go`: management handlers.
4. `capnp/external.capnp`: token management methods for the shell; ApiSession
   server.
5. Shell: tokens page.
6. `make build`.

## Tests

- `TestCreateTokenShowsOnceAndStoresHash`.
- `TestCreateTokenClampsPermissions`.
- `TestRevokeToken`.
- `TestListTokensOmitsToken`.
- `TestTokenCreationAudited`.
- `TestAccountWideVsGrainScoped`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: create a grain token, copy it once, refresh the page and confirm it is
  no longer shown; revoke it and see the audit row.

## Pitfalls

- A token in a hostname appears in DNS queries and TLS SNI. That is Sandstorm's
  design; document it and prefer `Authorization: Bearer` over TLS for sensitive
  deployments. Do not offer both silently - pick one per token at creation.
- Do not log the token; log the hash prefix.
- Account-wide tokens still need per-grain permission checks at request time
  (`M6-03b`); do not treat the token's stored set as authority for every grain.
