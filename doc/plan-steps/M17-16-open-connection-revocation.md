# M17-16 - Revoke capabilities on already-open connections

Milestone: M17 - Sandstorm parity completion
Plan item: M17.16
Depends on: M4-03b, M17-17 (optional shared registry)
Blocks: nothing
Size: 2-3 days
Status: implemented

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

## Implementation notes

Implemented in `internal/server/main/capregistry.go` (new) and
`capregistry_test.go` (new). The per-server registry maps live `capLifecycle`
entries keyed by `(grainID, sourceGrain, accountID, sessionID, objectID)`;
each lifecycle carries a revoked/released flag and an idempotent release
handle. `capRegistry.revokeMatching(filter)` snapshots and removes matching
entries under the lock, then revokes them outside it (Pitfall). A grain filter
matches entries on that grain and cross-grain attachments whose `sourceGrain`
is it; other non-empty filter fields match exactly.
`server.trackCapability`/`server.revokeCapabilities` are the shared helpers;
the registry is created lazily for bare unit-test servers, and
`server.Release` revokes everything left.

Tracked capabilities and keys:

- Session contexts created by `getWebSessionWithOptions` and
  `ensureHackEmailSession` (`grainID`/`accountID`/`sessionID`). Every
  `SessionContext`, `HackSessionContext` and `EmailSendPort` method checks
  `ensureLive` and returns `this session has ended or been revoked`; `Shutdown`
  routes through the lifecycle so the registry entry is dropped once.
- Tied capabilities from `tieToUser`/`claimRequest` and claimed
  `attenuatedUIView` membranes (`grainID`/`accountID`/`sessionID`). The tied
  hook checks its lifecycle before consulting the 5s `tiedPermissions` cache,
  so grant removal invalidates the next call without waiting out the TTL.
- Restored saved views: `SandstormApi.restore` wraps the app's capability in a
  generic `revocableHook` keyed by `grainID` + canonical object id
  (`objectIDKey`, same canonical struct encoding the DB uses). Cross-grain
  attachment restores register their `attenuatedUIView` with target grain,
  source grain, account and object id. `revocableHook` is only used when
  `api.server != nil`; the bare-API unit tests (`newSaveTestAPI`) keep the
  direct capability identity, so `TestSaveRestoreRoundTrip` is unchanged.
- `shareCap` membranes (`grainID` + owner account) and the session `Identity`
  capability (`grainID`/`accountID`/`sessionID`, attached only when actually
  handed to a session).

Revocation triggers: grant removal in `uiViewControllerImpl.RemoveGrant` and
the shell `grants/remove` endpoint (`grainID`+grantee); logout, session revoke
and revoke-all (`sessionID`); `adminChangeDisabled`/`setAdminDisabled`,
`AdminSession.Disable` and `adminDeleteUser` (account filter); demo reset
(all); `SandstormApi.drop` (only when the dropped row was the last reference,
matching `MainView.drop`), `SandstormApi.deleted` (when all refs are gone) and
`uiViewControllerImpl.revokeCapability` (`grainID`/`sourceGrain`+`objectID`);
grain `Trash` and `purgeGrain` (`grainID`); server `Release` (all). Session
context teardown sweeps only its own `grainID`+`sessionID` entries so a grant
removal on one grain cannot revoke the same user session's other grain
sessions.

Hooks use a `sync.RWMutex`: `Send`/`Recv` hold the read lock across forwarding
and teardown takes the write lock before grabbing the inner reference, so a
revocation cannot release the inner snapshot under an in-flight call; every
teardown is guarded (`sync.Once`/shutDown flag) so double revocation, double
`Shutdown` and double `Client.Release` cannot release twice.

Deviations and interpretations:

1. **No strong `capnp.Client` stored in `capLifecycle`** (the Design sketch
   named one). Holding a registry reference to a handed-out capability would
   keep the server implementation alive after the app released it or its
   connection closed, leaking both the capability and the entry; capnp also
   cannot un-export a capability. `capLifecycle` therefore stores the keys,
   revoked/released flags and a release handle; each hook enforces the revoked
   flag on every call and the handle releases the inner references it owns.
2. **"openView/saved view":** `SessionContext.openView` returns no capability
   in `grain.capnp` (M4-02b), so the saved-view part is implemented as the
   restored saved-view membrane above. Keyring view drop via
   `SessionContext.close` keeps its existing per-session attenuated-capability
   revoke.
3. **"Subscription cancellation":** dropping the `Util.Handle` from
   `getSharedPermissions().subscribe` cancels that observer only; revoking all
   the app's capabilities there would be wrong. Session teardown
   (`sessionWatch.close` + registry sweep) is the cancellation path that drops
   the tracked capabilities for the ending session.
4. **Shell/bridge capabilities are out of scope:** `ExternalApi`
   capabilities (`UserSession`, controllers, `AdminSession`) are not registered;
   this step covers capabilities handed to app connections. The shell keeps its
   existing handshake/page-reload boundary.
5. **M17-17's optional shared registry was not implemented.** The registry
   lives in `capregistry.go` and M17-17 can reuse or replace it; no dependency
   blocked this step.
6. **Session teardown filter narrowed** from `sessionID` alone to
   `grainID`+`sessionID` after a test caught a grant removal on one grain
   revoking another grain's capabilities in the same user session.

Tests (`capregistry_test.go`): the six named tests
(`TestRevokeGrantInvalidatesOpenCapabilityNextCall`,
`TestSessionRevocationInvalidatesAllCapabilitiesForSession`,
`TestViewDropInvalidatesOnlyThatView`,
`TestTrashGrainDropsOpenCapabilities`,
`TestUnrelatedGrainCapabilitySurvivesRevoke`,
`TestCapabilityRegistryReleaseIdempotent`) plus
`TestAdminDisableInvalidatesOpenCapabilities`. The first drives a real
in-process Cap'n Proto RPC connection (`net.Pipe` + `rpc.NewConn`) and asserts
the second call on the same connection fails immediately after grant removal
without advancing the 5s permission cache; the session test revokes over HTTP
and checks session context, tied capability, identity, inner-reference release
and that another session survives; the idempotence test runs concurrent double
revocation under `-race` and double `Release` on a revoked hook. RED was proven
by seven mutations (RemoveGrant revoke disabled, session-revoke call disabled,
`Drop` revoke disabled, `Trash` revoke disabled, grain filter ignored,
lifecycle released guard disabled, `AdminSession.Disable` revoke disabled); a
tied-hook `Recv` lifecycle-check mutation was discarded because teardown's
`shutDown` flag already enforces the same outcome — the cached-permission
bypass is covered by the RemoveGrant mutation.

No database schema change, so `import.go` and the `M7-05a` parity table are
unchanged. Imported saved capabilities remain unrestorable (existing
limitation). `doc/develop/api-compat.md`, `doc/sharing.md` and
`doc/roadmap.md` were updated in the code commit; the plan-doc updates
(`00-index.md`, this file and the M17-15/M3-01/M4-03b/M8-02 notes) are in the
separate docs commit. `make build`, `./scripts/run-tests.sh` and
`./scripts/doc-check.sh` pass. **`M17-17` followed it (implemented); `M17-18`,
`M17-19` and `M17-20` have since been
implemented; `M17-21` is next in plan order.**
