# M1-02 - Trash, restore, and the 30-day purge

Milestone: M1 - Grain and app lifecycle
Plan item: M1.2
Depends on: M1-01 (Controller pattern), M0-02
Blocks: M1-03, M7-01
Size: 3-4 days

## Context

There is no soft delete. `grains` has no `deletedAt`; the only deletion anywhere
is `sturdyRefs.grainId REFERENCES grains(id) ON DELETE CASCADE`
(`schema.go:120`), which nothing triggers.

`AllUiViews` (`queries.go:357-401`) selects every grain joined through the
keyring, so any row we keep for undo would appear in the list unless filtered.

Containers live in `serverState.containers` (`containerset.go`) and are only
killed at shutdown (`ContainerSet.Release`). Deleting a grain while its
container runs would leave an orphan process holding a deleted directory.

## Goal

Trashing a grain removes it from every list immediately, stops its container,
and keeps the data for 30 days, during which the owner can restore it. After 30
days a background job deletes the data permanently. Permanent deletion is also
available immediately, with a confirmation.

## Requirements

R1. Schema: `grains.deletedAt INTEGER` (nullable, Unix seconds). Add to the
   `CREATE TABLE` and to the idempotent `addColumnIfMissing` helper introduced
   in `M0-04`.
R2. `AllUiViews` filters `grains.deletedAt IS NULL`. Add a sibling
   `AllTrashedViews` (or a bool parameter) for the trash view.
R3. `getWebSession` (`server.go:332` as of M0-02; `:317` on `54663de`)
   refuses a trashed grain with 410 Gone
   (distinct from 403), so an open tab stops working on the next request.
R4. `database` methods:
   - `TrashGrain(grainID, now)` sets `deletedAt`
   - `RestoreGrain(grainID)` sets it to NULL
   - `PermanentlyDeleteGrain(grainID)` deletes the row
   - `GrainsTrashedBefore(t time.Time) ([]types.GrainID, error)`
   All idempotent where it makes sense (trashing twice keeps the first
   timestamp; restoring a non-trashed grain is a no-op).
R5. `uiViewControllerImpl` gains `trash @4`, `restore @5`, `deletePermanently @6`
   (append after `rename @3`), authorised by the same `authorize` helper.
R6. Trash must stop the container first: kill it, wait, remove it from
   `state.containers.containersByGrainID`, and drop any `grainSessions` entries
   for that grain. Implement as `s.dropGrainRuntime(grainID)` in
   `internal/server/main`, used by trash, permanent delete and restart (`M1-04`).
R7. Permanent delete removes: the grain directory
   (`config.GrainsDir/<id>`, recursively), `keyringEntries` rows for its
   sturdyRefs (no cascade exists - see Pitfalls), the sturdyRefs (cascade from
   `grains` handles this if the FK is enforced), and the `grains` row.
R8. Purge job: a goroutine started from `newServer`, ticker every hour, calling
   `GrainsTrashedBefore(now-30d)` and `PermanentlyDeleteGrain` for each. Must
   stop on `server.Release()` (use a `context.CancelFunc` stored on `server`).
   Log each purge at info level with grain id.
R9. Shell: trash button with confirmation, a "Trash" list view with restore and
   "delete forever", and the item count. Trashed grains must not be openable.
R10. Deleting must be safe against concurrent access: take `state` mutex while
   removing the container entry, and accept that an in-flight request may get a
   500/410 - document it.

## Design

Runtime drop:

```go
func (s *server) dropGrainRuntime(grainID types.GrainID) {
    s.state.With(func(st *serverState) {
        if c, ok := st.containers.containersByGrainID[grainID]; ok {
            c.Kill()
            delete(st.containers.containersByGrainID, grainID)
            // do not Wait() under the lock
        }
        for k := range st.grainSessions {
            if k.grainID == grainID { st.grainSessions[k].Release(); delete(st.grainSessions, k) }
        }
    })
}
```

Collect the container first, kill outside the lock if you care about latency;
correctness only needs the map mutation under the lock.

Purge loop:

```go
ctx, cancel := context.WithCancel(context.Background())
s.purgeCancel = cancel
go func() {
    t := time.NewTicker(time.Hour); defer t.Stop()
    for {
        select {
        case <-ctx.Done(): return
        case now := <-t.C:
            for _, id := range s.grainsTrashedBefore(now.Add(-30*24*time.Hour)) {
                s.dropGrainRuntime(id)
                if err := s.purgeGrain(id); err != nil { s.log.Error("purge", "grain", id, "err", err) }
            }
        }
    }
}()
```

## Steps

1. `schema.go`: column + helper call.
2. `queries.go`: filters and the four methods.
3. `server.go`: 410 for trashed grains; `dropGrainRuntime`; purge goroutine +
   cancel in `Release`.
4. `capnp/external.capnp`: three Controller methods.
5. `viewcontroller.go`: implementations.
6. `internal/browser/main/{model,message,view}.go`: trash list, actions,
   confirmations.
7. `make build`.

## Tests

- `TestTrashHidesFromKeyring`: trash, `AllUiViews` excludes it,
  `AllTrashedViews` includes it.
- `TestTrashStopsContainer`: with the M0-05 factory fake, trash removes the
  entry from `state.containers`.
- `TestTrashedGrainSessionIs410`.
- `TestRestoreReturnsToKeyring`: trash, restore, visible again, `deletedAt` NULL.
- `TestRestoreKeepsOriginalTrashTime`: restore then trash again -> new
  timestamp (documented choice).
- `TestPurgeRemovesData`: trash with `deletedAt` 31 days ago, run the purge
  function once (call it directly, not via the ticker), assert directory gone
  and row gone.
- `TestPurgeKeepsRecentTrash`.
- `TestPermanentDeleteRemovesKeyringEntries`: no orphan rows in
  `keyringEntries` (this is the FK trap).

## Legacy import parity

`grains.deletedAt` is nullable; `importGrains` does not set it, so imported
grains are live. That is correct - Sandstorm's trash state is not in the export.
Add an import test asserting imported grains have `deletedAt IS NULL`, and a
row in `M7-05`'s parity table saying trash state is not imported (acceptable:
Sandstorm's export drops trashed grains).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: trash a grain, confirm it disappears and its iframe tab shows 410;
  restore it; confirm it runs again. Set `deletedAt` back 31 days in sqlite3 and
  run the purge once (temporarily shorten the ticker or expose a
  `purgeNow` helper in a test) - directory and row are gone.

## Pitfalls

- **Foreign keys**: SQLite does not enforce FKs unless `PRAGMA foreign_keys=ON`
  is set per connection. The driver (`mattn/go-sqlite3`) accepts
  `?_foreign_keys=on`. Check whether `database.Open` sets it; if not, the
  `ON DELETE CASCADE` on `sturdyRefs.grainId` has never worked, and permanent
  delete must explicitly delete `keyringEntries` -> `sturdyRefs` -> `grains`
  in that order. Do that explicitly regardless; it is cheap and correct.
- `keyringEntries.sha256 REFERENCES sturdyRefs(sha256)` has no `ON DELETE`
  clause, so even with FKs on, deleting a sturdyRef fails while an entry
  references it. Order matters.
- Killing a container and immediately deleting its directory races the launcher
  (it may still be unmounting). `Container.Wait()` before `os.RemoveAll`.
- The purge goroutine must not hold `state` while doing filesystem I/O.
- Do not reuse `RestoreGrain` for "restore from backup" (`M1-03`); different
  concept, different name.
