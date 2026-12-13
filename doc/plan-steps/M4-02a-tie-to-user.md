# M4-02a - SessionContext: tieToUser

Milestone: M4 - App platform APIs
Plan item: M4.2 (part a of two; part b is `M4-02b`)
Depends on: M0-03, M4-01
Blocks: M4-02b
Size: 1-2 days
Status: implemented

## Context

`internal/server/main/session-context.go` implements only
`getSharedPermissions` (after `M0-03`). `tieToUser @1 (cap,
requiredPermissions, displayInfo) -> (tiedCap)` is still `Unimplemented`; apps
use it for "this editor session belongs to Alice" auto-revocation.

`openView`, `close`, and `getSharedPermissions().subscribe` are `M4-02b`.
`offer`/`request`/`claimRequest` are `M4-04`.

## Goal

`tieToUser` returns a working attenuated capability: calls forward while the
user holds the required permissions and fail with a clear exception once they
are revoked, then work again if the grant returns.

## Requirements

R1. `sessionCtxImpl` carries `{accountID, grainID, perms []bool, server *server}`
   (extend `M0-03`'s struct, which already holds `perms`; it is constructed in
   `getWebSession` at `server.go:411` from the resolved permission slice) and is
   wired from `getWebSession`.
R2. **tieToUser**: wrap `cap` in a `capnp.ClientHook` that, before every
   `Send`, checks the current permissions of `accountID` on `grainID` against
   `requiredPermissions`:
   - if satisfied: forward the call
   - if not: return `exc.New(exc.Failed, "tieToUser", "permission revoked")`
   Cache the permission check for 5 seconds to avoid a DB query per call; a
   revoked grant takes effect within that window (document it). Inject the
   clock so tests do not sleep.
R3. The returned client must be released properly (implement `Shutdown` on the
   hook; delegate `Recv`, `Resolve`, `AddRef`, `Snapshot` to the inner hook).
R4. Log at debug with grain/account ids; never log capability contents.

## Design

Hook skeleton (go-capnp v3):

```go
type tiedHook struct {
    inner capnp.ClientHook
    check func() bool
}
func (h *tiedHook) Send(ctx context.Context, s capnp.Send) (*capnp.Answer, capnp.ReleaseFunc) {
    if !h.check() {
        return capnp.ErrorAnswer(exc.New(exc.Failed, "tieToUser", "permission revoked")), func() {}
    }
    return h.inner.Send(ctx, s)
}
func (h *tiedHook) Brand() capnp.Brand { return capnp.Brand{Value: h} }
func (h *tiedHook) Shutdown()          { h.inner.Shutdown() }
```

Check the exact `ClientHook` interface in the pinned go-capnp version
(`go.mod`); it has grown methods over time. Implement all of them by
delegating.

## Steps

1. Extend `sessionCtxImpl`; wire from `getWebSession`.
2. `internal/server/main/tied.go`: hook + cached permission check.
3. `session-context.go`: `TieToUser`.
4. `make build`.

## Tests

- `TestTieToUserForwardsWhenAllowed`.
- `TestTieToUserBlocksAfterRevoke`: revoke grant, call, expect exception;
  restore grant, advance the injected clock, call succeeds again.
- `TestTieToUserReleasesInner`.

## Definition of done

- `./scripts/run-tests.sh -race ./internal/server/main/` passes.
- `make build` passes.
- Manual: an app that calls `tieToUser` (Davros does for shares) keeps working;
  revoking a share kills the tied capability within 5s.

## Pitfalls

- `ClientHook.Send` is the hot path for every RPC; a DB query per call will
  destroy throughput. The 5-second cache is not optional.
- `capnp.Client` wrapping: use `capnp.NewClient(hook)` and make sure `AddRef`
  semantics are right, or you will get use-after-free panics under `-race`.
- Do not cache the permission result on the client; cache only the boolean with
  a timestamp, or a revocation will never be seen on a long-lived hook.

## Implementation notes

Implemented in `361d977`. Post-step line map:

- `internal/server/main/session-context.go`: `sessionCtxImpl` at `:14-36`
  (gained `accountID`, `grainID`, `server`, `now`), `TieToUser` at `:47-107`,
  `permsGetter` at `:141-171` (unchanged; moved down by the insertions).
- `internal/server/main/tied.go` (new): `tiedPermissionTTL` at `:21`,
  `tiedHook`/`Send` `:34-53`, `Recv` `:54-64`, `tiedPermissions` `:92-113`,
  `Allow` `:115-140`, `resolve` `:141-161`.
- `internal/server/main/server.go`: the session context is constructed at
  `:729-735` with `accountID`, `grainID: sess.GrainID`, `server: s` (the step's
  Context said `server.go:411`; that line moved in earlier steps).

Tests added in `internal/server/main/tied_test.go`:
`TestTieToUserForwardsWhenAllowed`, `TestTieToUserBlocksAfterRevoke`,
`TestTieToUserReleasesInner`, `TestTiedHookRecvRejectsAfterRevoke`. All four
fail against the pre-step `TieToUser` (RED verified by restoring the old
`Unimplemented` body and disabling the `Recv` guard).

Deviations:

1. **`Recv` is enforced too, not only `Send`.** R2 names `Send`, which is the
   path for calls made by local code. The tied capability is handed to the
   grain's app, so calls arrive through the RPC system's `Recv` path
   (`Client.RecvCall` -> `ClientHook.Recv`); enforcing only `Send` would leave
   every app call unchecked. Both refuse with the same exception.
2. **The `ClientHook` interface in go-capnp v3.1.0-alpha.2 is
   `{Send, Recv, Brand, Shutdown, String}`.** `AddRef`, `Resolve` and
   `Snapshot` live on `Client`, not the hook: the wrapper stores a
   `*capnp.ClientSnapshot` as its inner hook, so client-level reference
   counting handles them and `Shutdown` reaches the inner capability. There is
   no `AddRef`/`Resolve`/`Snapshot` hook method to delegate.
3. **An empty `requiredPermissions` list does not bypass the grant check.** The
   account must still hold *some* grant on the grain, matching
   `getWebSession`, which refuses to open a session without one. A grant that
   is revoked entirely therefore kills a tied capability even if the app asked
   to tie to "no permissions".
4. **A database error is cached as "denied"** for the same 5-second TTL, so a
   broken database fails closed without turning the RPC hot path into a query
   storm; the error is logged once per TTL at warn.
5. **`displayInfo` is accepted and ignored.** It feeds the sharing
   visualization, which has no surface yet; nothing is stored or logged (R4
   forbids logging capability contents).
6. **`Shutdown` on a local `capnp.Server` is asynchronous** (it closes a call
   queue that a goroutine drains), so `TestTieToUserReleasesInner` polls the
   spy flag with `require.Eventually` rather than asserting immediately.

Manual DoD not run: it needs a privileged `make dev` with Davros installed;
the capnp-level tests cover the same seam (forward, refuse after revoke, work
again after the TTL).
