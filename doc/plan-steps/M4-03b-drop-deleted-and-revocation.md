# M4-03b - Persistent capabilities: drop, deleted, and revocation

Milestone: M4 - App platform APIs
Plan item: M4.3 (part b of two; part a is `M4-03a`)
Depends on: M4-03a
Blocks: M4-05
Size: 2 days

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
   objectId remain for this grain (count rows by objectId).
R2. `deleted(ref)`: delete all sturdyRefs for this grain whose `objectId` equals
   `ref`, drop any in-memory cached clients for them, and call
   `MainView.drop(ref)` once if this removed the last external ref. Idempotent.
R3. `database`: `CountRefsToObject(grainID, objectIDCanonical)`,
   `DeleteRefsToObject(grainID, objectIDCanonical)`, and a delete by token.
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
- `TestDropCallsMainViewDropOnlyWhenLastRef`: two tokens for one object, drop
  one -> no `MainView.drop`; drop the second -> called once.
- `TestDeletedRemovesAllRefs`.
- `TestDeletedIsIdempotent`.
- `TestDropDoesNotDeleteOtherObjects`.
- `TestGrainSavedCapabilitiesOmitsToken`.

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
