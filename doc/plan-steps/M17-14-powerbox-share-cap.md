# M17-14 - Implement SandstormApi.shareCap

Milestone: M17 - Sandstorm parity completion
Plan item: M17.14
Depends on: M17-12
Blocks: nothing
Size: 1-2 days
Status: planned

## Context

`internal/server/main/sharing.go` has `sandstormApiImpl.ShareCap` returning
`Unimplemented`. The shared view model and named grants exist from M2/M4, and
powerbox request/offer infrastructure exists. Sandstorm apps call `shareCap`
to share a capability with another user or mint a shareable reference. Line
numbers are as of commit `9e1fb85`.

## Goal

An app can share a capability with a named account or create a share link
through `shareCap`, with permission checks and revocation matching the shell's
existing sharing semantics.

## Requirements

R1. Implement `ShareCap` with the schema's permission/display parameters:
   - accept only a capability/object the calling grain's session is allowed
     to share (owner or grant with share permission);
   - resolve a target account by identity/email only through existing account
     lookup rules, or mint a link token with existing token hashing/expiry;
   - enforce the requested permission subset of the caller's grant;
   - refuse cross-account unauthenticated/share-by-default behavior.
R2. Persist named grants/share links using existing database methods so the
   shell sharing UI sees the same row; return the capability/token shape the
   schema requires. Do not store plaintext tokens.
R3. Revoke/expiration, account deletion, and outside-collaboration org policy
   apply exactly as shell-created shares. Add audit events for app-created
   sharing (actor/grain/action, no token).
R4. Do not allow a restricted API-token session to widen its permission cap
   via shareCap. Add tests for owner, grantee, visitor, admin, unauthorized,
   org-policy refusal, and revoked capability.
R5. Update `doc/develop/api-compat.md` and `doc/powerbox.md`; remove the
   unimplemented note in the roadmap only after tests pass.

## Design

Factor the shell's create-grant/create-link logic into a shared
transaction-scoped function used by both the HTTP handler and `ShareCap`
(`internal/server/main/sharing.go`), as required by the plan's no-duplicate-
rule pitfall. The capability's live permissions are resolved with
`resolvePermissions`; use the same `tiedPermissions` membrane for returned
caps. If the schema's `shareCap` shape differs from the existing grant API,
map it at the boundary and record the mapping in implementation notes.

## Steps

1. Extract shared sharing mutation/validation helper.
2. Implement `ShareCap` including link/identity variants and token hashing.
3. Add audit and policy checks.
4. Add tests and docs.

## Tests

- `TestShareCapOwnerCreatesNamedGrant`.
- `TestShareCapCannotEscalatePermissions`.
- `TestShareCapVisitorAndNonOwnerRefused`.
- `TestShareCapLinkTokenStoredHashedAndRevocable`.
- `TestShareCapRespectsOutsideCollaboration`.
- `TestShareCapRestrictedApiTokenCannotWiden`.

## Legacy import parity

No schema change; uses existing grants/apiTokens tables. No new import mapping;
document app-created shares map to same tables after creation.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not implement a second sharing path with different revocation semantics.
- A return capability must be ownership-managed (release on every error).
- Sharing must respect the caller's live grant, not the session's stale list.
