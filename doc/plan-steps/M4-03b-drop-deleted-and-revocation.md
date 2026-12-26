# M4-03b - Persistent capabilities: drop, deleted, and revocation

Milestone: M4 - App platform APIs
Plan item: M4.3 (part b of two; part a is `M4-03a`)
Depends on: M4-03a
Blocks: M4-05
Size: 2 days
Status: implemented

## Context

`M4-03a` makes `save`/`restore` work and adds `sturdyRefs.label`, the sealed
`sturdyRefs.token` (for dedupe across restarts) and the `(grainId, objectId)`
unique index. Still stubs:

- `drop @5 (token)` - forget a saved capability (idempotent)
- `deleted @6 (ref :AppObjectId)` - the app's object was deleted; drop incoming
  refs
- `MainView.drop @1 (objectId)` - the app side: called only when no external
  refs remain

The grain owner must eventually be able to see and revoke saved capabilities;
this part makes the data support that, even if the owner UI lands later.

## Goal

`drop` and `deleted` correctly remove references, call `MainView.drop` exactly
when the last reference goes away, and are safe to repeat.

## Requirements

R1. `drop`: delete the sturdyRef; idempotent (deleting a missing row is not an
   error). Do **not** call `MainView.drop` unless no other refs to that
   objectId remain for this grain (count rows by objectId, **including** the
   `ownerType='userkeyring'` rows a user's open view creates — that is the only
   second reference kind the schema allows).
R2. `deleted(ref)`: delete the grain's sturdyRefs whose `objectId` equals
   `ref`, and call `MainView.drop(ref)` once if this removed the last external
   ref. Users' keyring views of the object are left in place (they are not the
   grain's to delete) but still count as references. Idempotent.
R3. `database`: `CountRefsToObject(grainID, objectIDCanonical)`,
   `DeleteRefsToObject(grainID, objectIDCanonical)`, and a delete by token
   scoped to `(ownerType='grain', owner=grainID)` (`DeleteGrainRefByToken`,
   which also returns the deleted row's object id).
R4. Call `MainView.drop` outside the database transaction, after the row is
   gone, so a slow app cannot hold the transaction open.
R5. Never delete the app's data or object; only the server's references.
R6. Owner revocation support: the sturdyRef rows carry `label` and `objectId`,
   so a future owner UI can list them. Do not add a UI in this step, but add
   the query `GrainSavedCapabilities(grainID)` returning token hash prefix,
   label, object id, and creation time (no token).

## Design

```go
func (api sandstormApiImpl) Drop(ctx context.Context, p grain.SandstormApi_drop) error {
    // tx: delete ref by token hash
    // if DeleteRefsToObject removed the last row: mainView.Drop(ctx, ref)
}
```

`MainView.drop` is advisory and may be called more than once by a buggy client;
the app must make it idempotent (schema comment). Still avoid calling it when
other refs remain, or the app deletes data another view is using.

## Steps

1. `queries.go`: count/delete by object id, delete by token,
   `GrainSavedCapabilities`.
2. `sandstorm-api.go`: `Drop`, `Deleted`.
3. `make build`.

## Tests

- `TestDropIsIdempotent`.
- `TestDropCallsMainViewDropOnlyWhenLastRef`: two references to one object
  (the grain's token plus a user's keyring view — two *tokens* for one object
  cannot exist, `M4-03a`'s unique index forbids it), drop the token -> no
  `MainView.drop`; the same drop on an object nothing else refers to -> called
  once.
- `TestDeletedRemovesAllRefs`.
- `TestDeletedIsIdempotent`.
- `TestDropDoesNotDeleteOtherObjects`.
- `TestGrainSavedCapabilitiesOmitsToken`.
- `database` package: `TestDeleteGrainRefByTokenIsScopedToGrain`,
  `TestCountRefsToObjectIncludesKeyringViews`,
  `TestGrainSavedCapabilitiesListsOnlyThisGrain`.

## Definition of done

- `./scripts/run-tests.sh -race ./internal/server/main/ ./internal/server/database/` passes.
- `make build` passes.
- Manual: with an app that saves two capabilities and drops one, the other still
  restores; dropping the last one causes the app's `MainView.drop` to run (log
  it at debug to observe).

## Pitfalls

- `drop` must not delete the app's own data - only the reference.
- The last-ref count must be computed in the same transaction as the delete, or
  two concurrent drops can both think they are last.
- `deleted` may arrive for an object with no refs; treat it as a no-op and do
  not call `MainView.drop` twice unnecessarily.
- A token is a bearer secret; the owner listing returns a hash prefix, never the
  token.

## Implementation notes

Implemented 2026-12-13. `Drop` and `Deleted` are real; the `MainView.drop` call
is made through the same per-container `grainMainView` that `restore` uses, and
nothing else in `sandstorm-api.go` was stubbed for this step.

Where things live:

- `internal/server/database/queries.go`, next to `SturdyRefs`:
  `DeleteGrainRefByToken`, `CountRefsToObject`, `DeleteRefsToObject`,
  `SavedCapability` and `GrainSavedCapabilities`. No schema change, so no
  legacy-import mapping was needed.
- `internal/server/main/sandstorm-api.go`: `Drop`, `Deleted`, plus the private
  `lastRefGone` (count inside the deleting transaction) and
  `notifyObjectDropped` (the `MainView.drop` call, outside the transaction,
  logged at debug as the DoD asks).
- Tests: the six named ones in `save_restore_test.go` (helpers `dropCap`,
  `deletedObject`, `addKeyringView`, `countRefs`); the three database ones in
  `sturdyref_test.go`. `fakeMainView` in `server_test.go` now records the
  object ids `MainView.drop` was called with (`droppedIDs()`) instead of
  returning "unimplemented".

Deviations:

1. **"Two tokens for one object" cannot exist.** R1 and the original
   `TestDropCallsMainViewDropOnlyWhenLastRef` assume two grain-held tokens can
   point at one object. `M4-03a` makes `save` return the existing token for an
   object it already stores and backs that with the partial unique index
   `sturdyrefs_grain_object(grainId, objectId) WHERE ownerType='grain'`, so a
   second grain-held row for one object is rejected. The only second reference
   kind is a user's keyring entry (`ownerType='userkeyring'`, same `grainId`
   and `objectId`, written by `Keyring.AddView`, `M4-02b`). Agreed with the
   user: `CountRefsToObject` counts every row for `(grainId, objectId)`
   regardless of `ownerType`, and the last-ref test uses a keyring view. The
   "drop the second token" half of the old test is unreachable and is replaced
   by the two-object form: dropping the object with no other refs calls
   `MainView.drop` exactly once.
2. **`deleted` leaves users' keyring rows alone.** R2 said "delete all
   sturdyRefs for this grain"; implemented as the grain-held rows only, as
   agreed with the user. A keyring entry is another account's row, and deleting
   the `sturdyRefs` row it joins by would strand the `keyringEntries` row
   (SQLite foreign keys are not enforced here, so nothing would clean it up).
   Such a leftover entry is not user-visible: the shell's grain list joins
   `grains`, and `restore` on a deleted object fails cleanly. The count still
   includes them, so `MainView.drop` is not called while one exists.
3. **R2's "drop any in-memory cached clients" had no target.** `restore` never
   caches a capability: it reads the row and calls `MainView.restore` on each
   call, so there are no clients to release. Nothing was added for it.
4. **The owner listing returns an 8-byte sha256 prefix** (`TokenHashPrefix`),
   not a token; `CreatedAt` is the zero time for rows that predate the column.
   No UI is added, per R6.

DoD: `./scripts/run-tests.sh -race ./internal/server/main/
./internal/server/database/` and `make build` pass. **The manual check was not
run** (it needs an installed launcher and a real app that saves two
capabilities); its observable behaviour is covered by `TestDropIsIdempotent`
(`MainView.drop` runs once), `TestDropDoesNotDeleteOtherObjects` (the other
token still restores after a sibling is dropped) and
`TestDropCallsMainViewDropOnlyWhenLastRef` (no `drop` while another reference
exists).

Left open by this step (not its scope): an already-open capnp connection keeps
the capabilities it was handed after the holder logs out. The `M3-01` and index
notes that assigned that to `M4-03b` were wrong — this step removes stored
references, not live handles — and were corrected. `M17-16` has since added
prompt revocation for the capabilities the platform hands to app connections
(session context, tied/claimed capabilities, restored saved views including
this step's `drop`/`deleted` paths, `shareCap` and session `Identity`); calls
already in flight when revocation lands may still complete.
