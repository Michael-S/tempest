# M4-02b - SessionContext: openView, close, subscribe

Milestone: M4 - App platform APIs
Plan item: M4.2 (part b of two; part a is `M4-02a`)
Depends on: M4-02a, M4-03a (saved object ids), M0-04 (sturdyRefs)
Blocks: M4-04a
Size: 3 days
Status: implemented (commit `ecbc6eb`); see Implementation notes at the end.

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

## Implementation notes

Implemented in `ecbc6eb`. Post-step line numbers:

- `internal/server/main/viewregistry.go` (new, 193 lines): `openedViews`,
  `sessionCtxImpl.OpenView`, `sessionCtxImpl.Close`, `debugLog`.
- `internal/server/main/permwatch.go` (new, 347 lines): `permWatchRegistry`
  (one poller per `(account, grain)` for the whole server, on
  `server.watches`/`watchMu`), `permWatch` (1 s ticker, `published` flag so the
  first poll always delivers a value even when it is the empty set),
  `permSub`, `sessionWatch` (per session context, for `Shutdown`), and
  `permWatchHandle` (`ping` + `Shutdown`).
- `internal/server/main/session-context.go`: `sessionCtxImpl` gained `opened`
  and `subs` (`:14-56`), `Shutdown` (`:60`), `permsGetter.subs` (`:150`) and
  the real `Subscribe` (`:181`). `Close`/`OpenView` stubs are gone.
- `internal/server/main/server.go:845` (`:738-745` when this step merged; later
  steps inserted lines above it): the session context is built with
  `opened: &openedViews{}` and `subs: newSessionWatch(s, accountID,
  sess.GrainID, len(permissions))`.
- `internal/server/database/queries.go`: `ErrCannotRemoveRootView` (`:1051`),
  `viewEntryID`/`viewEntryToken` (derived from account+grain+objectId),
  `Keyring.AddView` (`:1088`), `Keyring.RemoveView` (`:1179`),
  `KeyringView`/`Keyring.Views` (`:1230`), all next to `AttachGrain`.
  `types.ViewID` (`internal/common/types/types.go`) is the entry-id type; it is
  distinct from `GrainID` so a view id cannot be passed where a grain id is
  expected.

How it works:

- `openView` calls `AppPersistent.save` on the view it was handed — the same
  call `SandstormApi.save` makes — to learn the canonical object id, because a
  capability does not carry one. It then requires an existing
  `ownerType='grain'` sturdyRef for that object (`FindGrainObjectRef`); an
  unsaved view is refused with an error naming `save`. The keyring entry and
  its `userkeyring` sturdyRef are written in one transaction with
  `permissions` from `resolvePermissions` (live, sized to `len(perms)`), and a
  caller with no grant left is refused instead of getting an all-false entry.
  A null view ("the current view") is a logged no-op; the root view is already
  in the keyring.
- `close` removes the entries this session opened (tracked in memory, so two
  tabs never remove each other's) and is idempotent; a session that never
  opened one is refused with a message pointing at the trash. It never
  detaches a grain and never deletes one.
- `subscribe` registers the app's setter with the session's watcher. The
  poller resolves the account's permissions once a second; losing the last
  grant publishes the empty set (not an error), so apps can auto-revoke, and
  the value is a `capnp.BitList` built in the `set` call's params segment,
  sized to the session's permission list (`len(permissions)` from
  `getWebSession`, which is `viewInfo.Permissions().Len()`). The poller is
  dropped by: releasing the returned handle, `SessionContext.Shutdown`, or a
  failing setter call (dead app); the last subscriber stops the goroutine.
  `permsGetter` without a session watcher (bare unit-test context) refuses
  `subscribe` with `Failed` rather than installing a never-firing subscriber.

Deviations from the step text (three were raised for the user before
implementing; no answer arrived, so the recommended option was taken and is
recorded here):

1. **No `Util.Handle` from `openView`.** `SessionContext.openView @6` has no
   result in `grain.capnp` (only `Getter.subscribe @1` returns a `Handle`), so
   R1's "return a Util.Handle whose release removes the entry" is not
   expressible. The entry is removed by `close` or by deleting the grain.
   Appending a Tempest-only `openViewHandle @9` was considered and rejected:
   no existing app would call it.
2. **`close` cannot name a view.** It removes the entries the *session* opened
   and refuses when there are none, which is exactly R2's "refuse the root
   view" for today's only session type (every session is the grain's root
   view). `TestCloseRemovesOpenedView` covers the non-root path.
3. **The grain list still shows one row per grain.** `AllUiViews` joins
   `keyringEntries` to `grains` and de-dupes by grain id, and the shell's keys,
   session tokens and subdomains are per grain, so an opened view does not (yet)
   appear as a second row. The manual DoD check ("Davros documents gets a
   second entry") is therefore **not reachable and was not run**; the row is
   visible through `Keyring.Views`. A shell step that renders per-view rows
   must key them by `KeyringView.ID` and route the session to the object id.
4. The poller is per `(account, grain)` on the server, shared by all sessions
   of that grain, rather than per subscriber: R3's batching requirement is met
   without per-share/grant plumbing. Cost is two small reads per watched pair
   per second; if that ever matters, the registry is the single place to
   replace.
5. `keyringEntries` rows are not affected by `AccountGrainPermissions`, which
   deliberately counts only `objectId IS NULL` (root) entries. An opened view
   neither widens nor narrows the account's grain permissions; `AllUiViews`
   includes the row (de-duped), so opening a view cannot give access the
   account did not already have.
6. `Keyring.Views` was added for the tests and for the future shell listing; it
   returns every non-root entry of the account, with the canonical object id
   decoded from the database.

Tests added:

- `internal/server/database/view_test.go`: `TestAddViewInsertsKeyringEntry`,
  `TestAddViewIsIdempotent`, `TestAddViewIsPerAccount`,
  `TestRemoveViewDeletesEntryAndRef`, `TestRemoveViewRootRefused`,
  `TestRemoveViewOnlyTouchesOwnEntry`, `TestAddViewExpiresNever`.
- `internal/server/main/viewregistry_test.go`: `TestOpenViewAddsKeyringEntry`,
  `TestOpenViewIsIdempotent`, `TestOpenViewRequiresPersistableView`,
  `TestOpenViewRefusedWithoutGrant`, `TestOpenViewUsesCallerPermissions`,
  `TestOpenViewNullViewIsNoop`, `TestCloseRefusesRootView`,
  `TestCloseRemovesOpenedView`, `TestSubscribeSendsCurrentValue`,
  `TestSubscribeSendsEmptySet`, `TestSubscribeFiresOnPermissionChange`,
  `TestSubscribeStopsAfterHandleRelease`,
  `TestSubscribeStopsOnSessionShutdown`,
  `TestSubscribeSharesWatchPerAccountGrain`,
  `TestSubscribeWithoutSessionWatchFails`.
- `TestGetSharedPermissionsSubscribeUnimplemented` was replaced by
  `TestGetSharedPermissionsBareContextHasNoObserver` (the failure type is now
  `Failed`, not `Unimplemented`).

Test notes: the subscribe tests use `openTestDBFile` rather than the in-memory
database. The poller queries from its own goroutine, and every `:memory:`
connection in this suite gets its own empty schema, so a second pooled
connection would see "no such table". `TestAddViewExpiresNever` compares the
stored `expires` against `math.MaxInt64` rather than building a `time.Time`:
`time.Unix(math.MaxInt64, 0)` overflows.

The manual DoD check (Davros, second grain-list entry) was not run: it needs an
installed launcher and a real app, and the entry cannot appear in the grain
list yet (deviation 3).

Definition of done: `./scripts/run-tests.sh -race` passes (all packages) and
`make build` passes. No schema change, so no legacy-import mapping was needed;
the `M7-05a` parity table is unchanged.
