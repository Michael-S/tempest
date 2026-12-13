# M4-02b - SessionContext: openView, close, subscribe

Milestone: M4 - App platform APIs
Plan item: M4.2 (part b of two; part a is `M4-02a`)
Depends on: M4-02a, M4-03a (saved object ids), M0-04 (sturdyRefs)
Blocks: M4-04a
Size: 3 days

## Context

`sessionCtxImpl` (`internal/server/main/session-context.go:14-36`) already
carries the account/grain/server fields from `M4-02a` and implements
`tieToUser`. Reuse its `server` and injected `now`; do not add a second source
of truth for either. Still `Unimplemented`:

- `openView @?` - create a new `UiView` in the user's keyring ("open this
  document in a new tab")
- `close @?` - tear down a keyring view/session
- `getSharedPermissions().subscribe` - `M0-03` returns Unimplemented; the
  getter is `permsGetter` in `session-context.go` (`:141-171` after `M4-02a`),
  a per-session snapshot of `sessionCtxImpl.perms`

Read the ordinals from `capnp/grain.capnp:454-560` before implementing.

## Goal

`openView` adds a view to the keyring and returns a usable `Util.Handle`,
releasing the handle (or calling `close`) removes it, and `subscribe` notifies
apps when the user's permissions on the grain change.

## Requirements

R1. **openView**: signature per schema. Behaviour:
   - mint a sturdyRef with `ownerType='userkeyring'`, `grainId`, and
     `objectId` = the view's `AppObjectId` (the app must have saved it via
     `AppPersistent.save`, `M4-03a`; if the app passes an unsaved view, reject
     with a clear error naming `save`)
   - insert a `keyringEntries` row with a new id (not the grain id, to avoid
     colliding with the root view)
   - return a `Util.Handle` whose release removes the entry
   - permissions: the caller's current set
R2. **close**: remove the keyring entry and the sturdyRef; idempotent. If the
   handle is for the root view, refuse (use trash, `M1-02a`).
R3. **subscribe**: implement `Getter.subscribe(setter)` by keeping a list of
   setters per `(accountID, grainID)` in a server-side registry and calling
   `setter.set(value)` when `M0-02`'s permission resolution changes for that
   pair. A 1-second poller per subscriber is acceptable (and avoids wiring
   every share/grant mutation); say which you chose in the code. Do not leave
   it Unimplemented: apps that use it will hang.
   Publish the value the same way `permsGetter.Get` does: a `capnp.BitList`
   built in the setter call's params segment, sized to the app's current
   permission list (`resolvePermissions` with
   `viewInfo.Permissions().Len()`), not to the raw grant length.
R4. Stop the poller when the setter handle is released; never leak goroutines.
R5. Log at debug with grain/account ids; never log capability contents.

## Design

Registry:

```go
type permWatchers struct {
    mu sync.Mutex
    m  map[accountGrain][]identity.PermissionSet_Setter
}
```

`openView` reuses `database.SaveSturdyRef` with a generated keyring id; store the
object id with `encodeCapnp` like other saved capabilities. The `Util.Handle`
server must implement `Release` and `AddRef` correctly or the keyring entry
leaks.

## Steps

1. `internal/server/main/viewregistry.go`: openView/close + handle type.
2. `internal/server/main/permwatch.go`: subscribe registry + poller.
3. `session-context.go`: `OpenView`, `Close`, `GetSharedPermissions.Subscribe`.
4. `make build`.

## Tests

- `TestOpenViewAddsKeyringEntry` and `TestHandleReleaseRemovesIt`.
- `TestOpenViewRequiresPersistableView` (unsaved object id -> clear error).
- `TestCloseRootViewRefused`.
- `TestSubscribeFiresOnPermissionChange`.
- `TestSubscribeStopsAfterHandleRelease`.
- `TestOpenViewUsesCallerPermissions`.

## Definition of done

- `./scripts/run-tests.sh -race ./internal/server/main/` passes.
- `make build` passes.
- Manual: an app that opens a saved view (Davros documents) gets a second
  entry in the grain list; closing it removes the entry and does not delete
  the grain.

## Pitfalls

- `openView` object ids come from the app and are opaque; store them with
  `encodeCapnp` like other object ids. Do not try to interpret them.
- Do not implement `close` as "delete the grain".
- A subscriber that never releases its setter must still be cleaned up when the
  session ends; tie the watcher to the session context.
- Do not query the database on every poller tick for every subscriber at scale;
  batch by `(account, grain)` if more than a handful subscribe.
