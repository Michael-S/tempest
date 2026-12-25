# M17-15 - Hand Identity capabilities to app sessions

Milestone: M17 - Sandstorm parity completion
Plan item: M17.15
Depends on: M4-01, M4-06a
Blocks: nothing
Size: 1-2 days
Status: planned

## Context

`identityImpl` and `identityForAccount` exist (`internal/server/main/
identity.go`), and activity/notification code resolves identities from the
account id (`activity.go`), but app sessions receive only an id/header; no
`Identity` capability is handed in the session/context. Sandstorm apps use an
Identity capability to mention users and render profiles. Line numbers are as
of Tempest commit `9e1fb85`.

## Goal

An app session receives the acting user's Identity capability where the
sandbox schema allows it, with profile access and permission semantics that do
not expose other users unexpectedly; activity mentions work end-to-end.

## Requirements

R1. Determine the schema path for the Identity capability in the session
   (existing `UserInfo`/`SessionContext` fields; append an additive field only
   if absent and document the ordinal). Wire it from the session creation path
   using `identityForAccount` and release it on session teardown.
R2. Preserve current identity behavior: `getIdentityId`/headers remain stable;
   only add the capability. The capability exposes the acting account's
   profile and stable id; it must not allow enumerating other accounts or
   changing roles.
R3. Ensure activity `Users`/mentions resolve an Identity capability minted by
   this server (`accountIDForIdentity`) and reject foreign/malformed
   capabilities cleanly. Add a test that a mention by an app reaches the
   mentioned user's feed and digest.
R4. Revocation/session closure must drop the capability; revoked accounts
   get no identity on new sessions. Do not leak profile fields beyond what
   the existing profile API allows.
R5. Update `doc/develop/api-compat.md` and add an app fixture/test using the
   new field.

## Design

Reuse `identityImpl`; add a session-scoped capability in the session
construction response and release it in the session registry cleanup. If the
schema already has a field, no capnp append is needed; otherwise append and
regenerate generated Go (gitignored). Avoid putting a capability in a context
message after it has been released.

## Steps

1. Locate the session DTO/capnp path and add the Identity field if needed.
2. Wire creation/teardown and release paths.
3. Add activity mention end-to-end test.
4. Update docs.

## Tests

- `TestSessionReceivesIdentityCapabilityForActingUser`.
- `TestIdentityCapabilityProfileCannotEnumerateOthers`.
- `TestActivityMentionResolvesIdentityAndDelivers`.
- `TestSessionReleaseDropsIdentityCapability`.
- `TestForeignIdentityRejectedByActivity`.

## Legacy import parity

No database schema change; no import mapping. If a capnp-only field is
appended, say so explicitly in this section.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not expose an account-id-only identity as a full capability without a
  stable id; apps compare `getIdentityId` and identity results.
- A capability passed in a results message must be reference-managed correctly.
- Never let an app-supplied Identity capability drive server-side user lookup
  unless it is minted by this server.
