# M17-16 - Revoke capabilities on already-open connections

Milestone: M17 - Sandstorm parity completion
Plan item: M17.16
Depends on: M4-03b, M17-17 (optional shared registry)
Blocks: nothing
Size: 2-3 days
Status: planned

## Context

Revoking a saved sturdyRef drops future restoration, and `tieToUser` rechecks
permissions on calls behind a tie membrane, but a capability already handed to
an open Cap'n Proto connection remains callable until the connection closes
(documented gap in `doc/develop/api-compat.md`). Session/capability registries
and drop paths exist in `internal/server/main/session-context.go`, `tied.go`,
and `viewcontroller.go`. Line numbers are as of commit `9e1fb85`.

## Goal

When a grant is revoked, a view is dropped/deleted, a session is revoked, or
a grain is trashed/purged, capabilities already held by an open app connection
are invalidated promptly (next RPC fails with a clear capability error) and
their references are released.

## Requirements

R1. Add a per-server registry that maps a capability/connection identity to
   the live session/tied capabilities issued for a grain/account, with
   thread-safe add/remove/release. Every capability returned to an app
   (session context, openView/saved view, shareCap, powerbox claim, Identity)
   registers its release handle; removal calls `capnp.Client.Release` and
   closes any membrane hooks.
R2. On grant removal, account disable/delete, session revocation, view
   drop/delete, grain trash/purge, and subscription cancellation, iterate the
   registry for the affected (grain, account, session) keys and invalidate.
   A tied capability's next `Call` must return a permission/revoked error, not
   use cached permissions. Do not drop capabilities for unrelated grains/users.
R3. Ensure idempotent cleanup when a connection closes or the same capability
   is removed twice; no double-release or panic. Bound registry memory with
   release on normal session/tab teardown and on server shutdown.
R4. Add race-safe tests using in-process capnp connections: issue a capability,
   call it, revoke grant, call again and assert failure; close session and
   assert release. Test an unrelated grant remains callable.
R5. Update `doc/develop/api-compat.md` and operator notes to state the new
   prompt revocation guarantee and any unavoidable in-flight-call boundary.

## Design

Reuse the existing tie-membrane check on each call for permission changes and
add registry-driven invalidation for capabilities not wrapped in a tie. Track
keys by `grainID/accountID/sessionID` and store a small `capLifecycle` entry
with a `capnp.Client` plus a `revoked` atomic/closed flag checked by hooks.
Expose a single `revokeCapabilities(filter)` method from the server so every
mutation path calls it through a shared helper.

## Steps

1. Add lifecycle registry and register all capability creation sites.
2. Call revoke from all grant/session/view/grain mutation paths.
3. Add in-flight behavior and release handling.
4. Add tests and docs.

## Tests

- `TestRevokeGrantInvalidatesOpenCapabilityNextCall`.
- `TestSessionRevocationInvalidatesAllCapabilitiesForSession`.
- `TestViewDropInvalidatesOnlyThatView`.
- `TestTrashGrainDropsOpenCapabilities`.
- `TestUnrelatedGrainCapabilitySurvivesRevoke`.
- `TestCapabilityRegistryReleaseIdempotent` and `-race`.

## Legacy import parity

No schema change; no import mapping. State that imported saved capabilities
are not restored (existing limitation), so no migration change.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.

## Pitfalls

- Calling `Release` twice on a capnp client can panic or corrupt reference
  counts; guard with an owned flag.
- A check that only runs at connection setup does not revoke an already-open
  connection; test the second RPC on the same connection.
- Do not hold the registry lock while invoking a hook that can re-enter the
  server; snapshot the entries and release outside the lock.
