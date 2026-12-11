# M4-02 - SessionContext: tieToUser, openView, close, subscribe

Milestone: M4 - App platform APIs
Plan item: M4.2
Depends on: M0-03, M4-01
Blocks: M4-04
Size: 4-5 days

## Context

`internal/server/main/session-context.go` implements only
`getSharedPermissions` (after `M0-03`). Still `Unimplemented`:

- `tieToUser @1 (cap, requiredPermissions, displayInfo) -> (tiedCap)` -
  a capability that stops working when the user loses permissions and starts
  again when they regain them. Apps use it for "this editor session belongs to
  Alice" auto-revocation.
- `offer @2`, `request @3`, `claimRequest @7` - powerbox, `M4-04`.
- `close @?`, `openView @?`, `activity @?` - read the ordinals from
  `capnp/grain.capnp:454-560` before implementing; `openView` creates a new
  `UiView` in the user's keyring (e.g. "open this document in a new tab"),
  `close` tears down a view/session, `activity` is `M4-06`.
- `getSharedPermissions().subscribe` - `M0-03` returns Unimplemented.

## Goal

`tieToUser` returns a working attenuated capability, `openView` adds a view to
the keyring and returns a usable handle, `close` removes it, and
`getSharedPermissions().subscribe` notifies on permission changes.

## Requirements

R1. `sessionCtxImpl` carries `{accountID, grainID, perms []bool, server *server}`
   (extend `M0-03`'s struct).
R2. **tieToUser**: wrap `cap` in a `capnp.ClientHook` that, before every
   `Send`, checks the current permissions of `accountID` on `grainID` against
   `requiredPermissions`:
   - if satisfied: forward the call
   - if not: return `exc.New(exc.Failed, "tieToUser", "permission revoked")`
   Cache the permission check for 5 seconds to avoid a DB query per call; a
   revoked grant takes effect within that window (document it).
   The returned client must be released properly (implement `Shutdown` on the
   hook).
R3. **openView**: signature per schema. Behaviour: register the view in the
   user's keyring as a non-root entry:
   - mint a sturdyRef with `ownerType='userkeyring'`, `grainId`, and
     `objectId` = the view's `AppObjectId` (the app must have saved it via
     `AppPersistent.save`, `M4-03`; if the app passes an unsaved view, call
     `SandstormApi.save` semantics first or reject with a clear error)
   - insert a `keyringEntries` row with a new id (not the grain id, to avoid
     colliding with the root view)
   - return a `Util.Handle` whose release removes the entry
   - permissions: the caller's current set
R4. **close**: remove the keyring entry and the sturdyRef; idempotent. If the
   handle is for the root view, refuse (use trash, `M1-02`).
R5. **subscribe**: implement `Getter.subscribe(setter)` by keeping a list of
   setters per `(accountID, grainID)` in a server-side registry, and calling
   `setter.set(value)` when `M0-02`'s permission resolution changes for that
   pair. Trigger points: share creation/revocation (`M0-04`, `M2-02`), grant
   add/remove (`M2-04`). If wiring every trigger is too invasive, implement a
   1-second poller per subscriber instead, and say so in the code - but do not
   leave it Unimplemented, because apps that use it will hang.
R6. All methods log at debug with grain/account ids and never log capability
   contents.

## Design

Hook skeleton (go-capnp v3):

```go
type tiedHook struct {
    inner capnp.ClientHook
    check func() bool
}
func (h *tiedHook) Send(ctx context.Context, s capnp.Send) (*capnp.Answer, capnp.ReleaseFunc) {
    if !h.check() { return capnp.ErrorAnswer(exc.New(exc.Failed, "tieToUser", "permission revoked")), func(){} }
    return h.inner.Send(ctx, s)
}
func (h *tiedHook) Brand() capnp.Brand { return capnp.Brand{Value: h} }
func (h *tiedHook) Shutdown() { h.inner.Shutdown() }
```

Check the exact `ClientHook` interface in the vendored go-capnp version
(`go.mod` pins `capnproto.org/go/capnp/v3`) - it has grown methods over time
(`Recv`, `Resolve`, `AddRef`, `Snapshot`). Implement all of them by delegating.

Registry for subscribe:

```go
type permWatchers struct {
    mu sync.Mutex
    m  map[accountGrain][]identity.PermissionSet_Setter
}
```

## Steps

1. Extend `sessionCtxImpl`; wire from `getWebSession`.
2. `internal/server/main/tied.go`: hook + permission cache.
3. `internal/server/main/viewregistry.go`: openView/close + handle type.
4. `internal/server/main/permwatch.go`: subscribe registry + trigger calls.
5. Call the triggers from `M0-04`/`M2-04` mutations.
6. `make build`.

## Tests

- `TestTieToUserForwardsWhenAllowed`.
- `TestTieToUserBlocksAfterRevoke`: revoke grant, call, expect exception;
  restore grant, call succeeds again (after the cache window - inject a clock).
- `TestTieToUserReleasesInner`.
- `TestOpenViewAddsKeyringEntry` and `TestHandleReleaseRemovesIt`.
- `TestOpenViewRequiresPersistableView` (unsaved object id -> clear error).
- `TestCloseRootViewRefused`.
- `TestSubscribeFiresOnPermissionChange`.
- `TestSubscribeStopsAfterHandleRelease`.

## Definition of done

- `./scripts/run-tests.sh -race ./internal/server/main/` passes.
- `make build` passes.
- Manual: an app that calls `tieToUser` (EtherCalc does not; Davros does for
  shares) keeps working; revoking a share kills the tied capability within 5s.

## Pitfalls

- `ClientHook.Send` is the hot path for every RPC; a DB query per call will
  destroy throughput. The 5-second cache is not optional.
- `capnp.Client` wrapping: use `capnp.NewClient(hook)` and make sure `AddRef`
  semantics are right, or you will get use-after-free panics under `-race`.
- `openView` object ids come from the app and are opaque; store them with
  `encodeCapnp` like other object ids. Do not try to interpret them.
- The `Util.Handle` returned by `openView` is a capability with a `release`
  method; implement `Release` and `AddRef` correctly or the keyring entry leaks.
- Do not implement `close` as "delete the grain".
