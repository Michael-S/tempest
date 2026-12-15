# M6-03a - API tokens: model and management

Milestone: M6 - Advanced/optional platform
Plan item: M6.3 (part a of two; part b is `M6-03b`)
Depends on: M3-09 (admin), M0-07
Blocks: M6-03b
Size: 1-2 weeks
Status: implemented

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
   message unless an app in the matrix needs it). The shipped schemas define
   no token-creating methods: `HackSessionContext` has only the `obsolete*`
   markers (upstream removed them) and `ApiSession` adds nothing to
   `WebSession`. The markers report removal; serving `ApiSession` is `M6-03b`.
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

## Implementation notes

Implemented on `main` as commit `8125575` (`M6-03a: API token model, management
endpoints, and shell page`), migration version **17**; next free migration is
**18**. Files: `internal/server/database/migrations.go` (`upgradeAPITokens`),
new `internal/server/database/apitokens.go` (`APIToken`, `AddAPIToken`,
`APITokenByHash`, `APITokensForAccount`, `RevokeAPIToken`, `TouchAPIToken`,
`ValidAPITokenDelivery`), new `internal/server/main/apitoken.go` (JSON
handlers), routes in `internal/server/main/server.go:701-706`, audit actions in
`internal/server/main/admin.go`, cleanup in `PermanentlyDeleteGrain`
(`queries.go:911-918`) and `DeleteAccount` (`admin.go:352-356`), new
`internal/browser/main/apitokens.go` plus model/view/message wiring, legacy
mapping in `internal/server/database/legacy/import.go:807-953`.

### Deviations

1. **Transport is JSON HTTP routes + wasm shell page, not capnp methods.**
   The design question (Step 4 named `external.capnp` token-management methods;
   `M6-02` used HTTP routes + shell page) was put to the user and timed out, so
   the recommended option was taken: `GET/POST /account/api-tokens`,
   `POST /account/api-tokens/{id}/revoke`, and the `#/api-tokens` page. No
   `UserSession`/`ExternalApi` ordinal was consumed (`UserSession` next free is
   still `@9`, `ExternalApi` `@9`).
2. **`apiTokens.delivery` column added to R1's table.** `M6-03b` R2 and this
   step's Pitfall require each token's request form chosen at creation, so
   migration 17 adds `delivery TEXT NOT NULL DEFAULT 'host'` (`host` |
   `bearer`). The create UI selects it; the value is returned in the listing.
3. **Account-wide tokens store an empty permission set.** The question was put
   to the user and timed out; the recommended option was taken: `grainId` NULL
   implies `permissions = ''` and creation rejects a non-empty `permissions`
   array (400). `M6-03b` R3 re-resolves the account's live permissions for the
   named grain (the account question timed out, recommended option).
4. **A grain token needs the app's permission list first.** Tempest knows it
   only from the grain's cached ViewInfo (written after the app first boots by
   `getWebSession`, `server.go:920`). The question timed out; the recommended option
   was taken: creating a grain token for a grain with no cached ViewInfo
   returns 409 `"open the grain once so Tempest learns the app's permissions,
   then try again"`. With a cache, the stored set is the requested bits
   intersected with the creator's live `resolvePermissions` result and
   truncated/padded to the app list width (R6); an all-access owner requesting
   more bits than the app defines stores only the app width. An account with
   no access gets 403, an unknown/trashed grain 404.
5. **Creating a token requires the user role.** Visitors get 403
   `ErrInsufficientRole` (same rule as sharing links, `M2-05` R6); listing and
   revoking are login-only and account-scoped. This role gate was not in the
   step's Requirements but follows the existing sharing policy.
6. **R4: no token-creating schema methods exist.** `HackSessionContext`'s
   `obsoleteGenerateApiToken`/`obsoleteListApiTokens`/`obsoleteRevokeApiToken`
   are removal markers (upstream throws); the stubs in `email.go` now say the
   method was removed and point at the account page instead of naming this
   step. `ApiSession` extends `WebSession` and adds no methods; serving it was
   left to `M6-03b`, which serves the grain `WebSession` and leaves
   `ApiSession` stubbed.
7. **Legacy import maps Sandstorm webkey API tokens.** Sandstorm's `apiTokens`
   collection `_id` is `base64(sha256(token))`; the importer decodes it to the
   raw 32-byte `tokenHash`, takes `accountId` as the creator, `petname` as the
   label (fallback `"Imported Sandstorm API token"`), permissions from
   `roleAssignment` resolved against `cachedViewInfo`, `expires`/`created`, and
   sets `delivery = 'bearer'` (Sandstorm's `host#token` fragment URL is not a
   Tempest route). Docs with `forSharing: true` (share links, the existing
   accepted gap), `objectId`, `revoked`/`suspended`/`trashed`, past expiry, a
   non-conforming `_id`, or an unknown creator are skipped. Covered by
   `TestImportAPIWebkeyTokens`; the `M7-05a` parity table has the new row.

### Seam for M6-03b

- `database.APITokenByHash(hash []byte)` returns the row even when revoked or
  expired (`ErrNoSuchAPIToken` when absent); check `tok.Revoked()` and
  `tok.Expired(now)`. `tok.AccountID`, `tok.GrainID` (empty = account-wide),
  `tok.Permissions` (empty for account-wide) and `tok.Delivery` are what the
  router needs. `tok.TokenHash` is the raw sha256 (32 bytes); plaintext tokens
  are 43-character base64url strings (32 random bytes), inside M6-03b's
  `{22,64}` host-label pattern.
- `TouchAPIToken(hash, at)` records R8's last-used time (already implemented
  and tested; M6-03b should call it at most once per minute).
- Tokens removed when their grain is permanently deleted or their account is
  deleted; revoked rows stay for the audit trail and are omitted from
  `APITokensForAccount` (which includes expired live rows).
- The create/list response shapes are in `internal/server/main/apitoken.go:70-87`; listing returns `id` = full hash hex, `hashPrefix` = first 12 hex
  chars, never the plaintext. Audit actions: `apitoken.create` (target = full
  hash hex, detail = `label=... delivery=... scope=... expires=...`) and
  `apitoken.revoke` (target = full hash hex).

### Tests

`internal/server/main/apitokens_test.go`: `TestCreateTokenShowsOnceAndStoresHash`,
`TestCreateTokenClampsPermissions`, `TestRevokeToken`,
`TestListTokensOmitsToken`, `TestTokenCreationAudited`,
`TestAccountWideVsGrainScoped`, `TestAPITokenCreateRequiresUserRole`,
`TestAPITokenCreateValidation`; `internal/server/database/apitokens_test.go`:
`TestAPITokenCRUD`, `TestAPITokenCleanup`; legacy:
`TestImportAPIWebkeyTokens`. RED was proven by seven mutations (permission
clamp, hash storage, create audit call, revoke account scope, account-deletion
cleanup, `forSharing` skip, account-wide permission rejection); the mutated
tree was restored and checked.
`./scripts/run-tests.sh -count=1` and `make build` pass (baseline also passed).
The manual DoD (copy a token, refresh, revoke, see the audit row) was not run
in a browser; the HTTP endpoints are covered by the tests and the page was
verified by reading `internal/browser/main/apitokens.go`: navigating to
`#/api-tokens` loads the list, `CreateAPIToken` stores the show-once token in
`APITokenShown`, and `APITokenShown` is cleared by dismiss, reload, or
navigation away (the list response never contains the token).
