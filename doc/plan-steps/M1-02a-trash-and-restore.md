# M1-02a - Trash and restore

Milestone: M1 - Grain and app lifecycle
Plan item: M1.2 (part a of two; part b is `M1-02b`)
Depends on: M1-01 (Controller pattern), M0-02
Blocks: M1-02b, M1-03a, M1-04
Size: 2 days

## Context

There is no soft delete. `grains` has no `deletedAt`; the only deletion anywhere
is `sturdyRefs.grainId REFERENCES grains(id) ON DELETE CASCADE`
(`schema.go:120`), which nothing triggers.

`AllUiViews` (`queries.go:357-401`) selects every grain joined through the
keyring, so any row we keep for undo would appear in the list unless filtered.

Containers live in `serverState.containers` (`containerset.go`) and are only
killed at shutdown (`ContainerSet.Release`). Trashing a grain while its
container runs would leave a process holding a directory the user thinks is
gone.

## Goal

Trashing a grain removes it from every list immediately and stops its
container, while keeping the data so the owner can restore it. Restoring
returns it to every list and lets the next request start it again. Permanent
deletion and the 30-day purge are `M1-02b`; this part only marks and unmarks the
row.

## Requirements

R1. Schema: `grains.deletedAt INTEGER` (nullable, Unix seconds). Add to the
   `CREATE TABLE` and to the idempotent `addColumnIfMissing` helper introduced
   in `M0-04`.
R2. `AllUiViews` filters `grains.deletedAt IS NULL`. Add a sibling
   `AllTrashedViews` (or a bool parameter) for the trash view.
R3. `getWebSession` (`server.go:332` as of M0-02; `:317` on `54663de`)
   refuses a trashed grain with 410 Gone (distinct from 403), so an open tab
   stops working on the next request.
R4. `database` methods, both idempotent:
   - `TrashGrain(grainID, now)` sets `deletedAt`; trashing twice keeps the
     first timestamp
   - `RestoreGrain(grainID)` sets it to NULL; restoring a live grain is a no-op
R5. `uiViewControllerImpl` gains `trash @4` and `restore @5` (append after
   `rename @3`), authorised by the same `authorize` helper as rename. The
   `deletePermanently @6` ordinal is reserved for `M1-02b`.
R6. Trash must stop the container: kill it, remove it from
   `state.containers.containersByGrainID`, and drop any `grainSessions` entries
   for that grain. Implement as `s.dropGrainRuntime(grainID)` in
   `internal/server/main`, used by trash and by `M1-04`'s restart.
R7. Shell: a trash button with confirmation, a "Trash" list view with restore,
   and the item count. Trashed grains must not be openable.
R8. Concurrency: take the `state` mutex while removing the container entry;
   accept that an in-flight request may get a 500/410 and document it.

## Design

Runtime drop:

```go
func (s *server) dropGrainRuntime(grainID types.GrainID) {
    var killed container.Container
    s.state.With(func(st *serverState) {
        if c, ok := st.containers.containersByGrainID[grainID]; ok {
            killed = c
            delete(st.containers.containersByGrainID, grainID)
        }
        for k := range st.grainSessions {
            if k.grainID == grainID {
                st.grainSessions[k].Release()
                delete(st.grainSessions, k)
            }
        }
    })
    killed.Kill() // outside the lock
}
```

`Container.Wait()` is deliberately not here; callers that remove the directory
(`M1-02b`) must wait first, outside the lock.

## Steps

1. `schema.go`: column + helper call.
2. `queries.go`: `AllUiViews` filter, `AllTrashedViews`, `TrashGrain`,
   `RestoreGrain`.
3. `server.go`: 410 for trashed grains; `dropGrainRuntime`.
4. `capnp/external.capnp`: `trash @4`, `restore @5` on `UiView.Controller`.
5. `viewcontroller.go`: implementations.
6. `internal/browser/main/{model,message,view}.go`: trash/restore actions,
   trash list, confirmations.
7. `make build`.

## Tests

- `TestTrashHidesFromKeyring`: trash, `AllUiViews` excludes it,
  `AllTrashedViews` includes it.
- `TestTrashStopsContainer`: with the M0-05 factory fake, trash removes the
  entry from `state.containers`.
- `TestTrashedGrainSessionIs410`.
- `TestRestoreReturnsToKeyring`: trash, restore, visible again, `deletedAt`
  NULL.
- `TestRestoreKeepsOriginalTrashTime`: trash, restore, trash again -> new
  timestamp (documented choice).
- `TestTrashRestoreAreIdempotent`.

## Legacy import parity

`grains.deletedAt` is nullable; `importGrains` does not set it, so imported
grains are live. That is correct - Sandstorm's trash state is not in the export.
Add an import test asserting imported grains have `deletedAt IS NULL`, and a
row in `M7-05`'s parity table saying trash state is not imported (acceptable:
Sandstorm's export drops trashed grains).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: trash a grain, confirm it disappears and its iframe tab shows 410;
  restore it, confirm it is listed and runs again.

## Pitfalls

- The container may be referenced by an in-flight session; kill after releasing
  the state lock and let the request fail with 410/500 (documented).
- This part does not delete directories (that is `M1-02b`), but
  `dropGrainRuntime` must not `Wait()` under the state lock.
- Keep `dropGrainRuntime` free of any assumption that the grain is being
  permanently deleted; `M1-02b` calls it for purge.
