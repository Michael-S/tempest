# M1-02b - Permanent delete and the 30-day purge

Milestone: M1 - Grain and app lifecycle
Plan item: M1.2 (part b of two; part a is `M1-02a`)
Depends on: M1-02a, M0-04 (migration helper)
Blocks: M1-03a, M7-01a
Size: 2 days

## Context

`M1-02a` marks a grain trashed with `grains.deletedAt` and can restore it. The
data still lives forever, and there is no way to delete it on purpose.
`sturdyRefs.grainId` claims `ON DELETE CASCADE`, but SQLite only enforces that
with `PRAGMA foreign_keys=ON`, and `keyringEntries.sha256 REFERENCES
sturdyRefs(sha256)` has no delete clause, so the cascade alone is not enough.

Containers are removed from `serverState.containers` by
`dropGrainRuntime` (`M1-02a`), which this part reuses.

## Goal

A trashed grain can be deleted permanently by its owner, and a background job
deletes trashed grains once they are 30 days old. Both paths remove the
directory, keyring entries, sturdyRefs, and the row, in an order that works
even when foreign keys are not enforced.

## Requirements

R1. `uiViewControllerImpl` gains `deletePermanently @6` (the ordinal reserved by
   `M1-02a`), authorised like trash/restore. It requires a confirmation from the
   shell.
R2. `database` methods:
   - `PermanentlyDeleteGrain(grainID)` deletes the row and its dependants
   - `GrainsTrashedBefore(t time.Time) ([]types.GrainID, error)`
R3. Permanent delete removes, in this order:
   1. the grain directory (`config.GrainsDir/<id>`, recursively) after
      `Container.Wait()` (the launcher may still be unmounting)
   2. `keyringEntries` rows whose `sha256` belongs to the grain's sturdyRefs
   3. the grain's `sturdyRefs` rows
   4. the `grains` row
   Do this explicitly; do not rely on the cascade.
R4. Purge job: a goroutine started from `newServer`, ticker every hour, calling
   `GrainsTrashedBefore(now-30d)` and then, for each id,
   `dropGrainRuntime(id)` followed by the same deletion path as R3. It must stop
   on `server.Release()` (store a `context.CancelFunc` on `server`). Log each
   purge at info level with the grain id.
R5. Expose the purge body as a function that takes `now()` and can be called
   directly in tests; the ticker only supplies the clock.
R6. Shell: "delete forever" in the trash list, with a confirmation naming the
   grain and stating that the data cannot be recovered.
R7. The purge must not hold `state` while doing filesystem I/O.

## Design

```go
ctx, cancel := context.WithCancel(context.Background())
s.purgeCancel = cancel
go func() {
    t := time.NewTicker(time.Hour)
    defer t.Stop()
    for {
        select {
        case <-ctx.Done():
            return
        case now := <-t.C:
            s.purgeTrashedBefore(now.Add(-30 * 24 * time.Hour))
        }
    }
}()

func (s *server) purgeTrashedBefore(cutoff time.Time) {
    ids, err := s.grainsTrashedBefore(cutoff)
    if err != nil { s.log.Error("listing trashed grains", "err", err); return }
    for _, id := range ids {
        s.dropGrainRuntime(id)
        if err := s.purgeGrain(id); err != nil {
            s.log.Error("purging grain", "grain", id, "err", err)
        }
    }
}
```

## Steps

1. `queries.go`: `PermanentlyDeleteGrain`, `GrainsTrashedBefore` (explicit
   ordered deletes).
2. `server.go`: purge goroutine, `purgeCancel` in `Release`, `purgeGrain`
   helper.
3. `capnp/external.capnp`: `deletePermanently @6` on `UiView.Controller`.
4. `viewcontroller.go`: implementation.
5. Shell: "delete forever" action + confirmation.
6. `make build`.

## Tests

- `TestPurgeRemovesData`: trash with `deletedAt` 31 days ago, call the purge
  function directly, assert directory gone and row gone.
- `TestPurgeKeepsRecentTrash`.
- `TestPermanentDeleteRemovesKeyringEntries`: no orphan rows in
  `keyringEntries` (this is the FK trap).
- `TestPermanentDeleteStopsContainer`: container is killed and waited before
  the directory is removed.
- `TestPurgeStopsOnRelease`: cancel the server and assert the goroutine exits.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: set `deletedAt` back 31 days in sqlite3 and call the purge once
  (temporarily shorten the ticker or use a test helper) - directory and row are
  gone. "Delete forever" removes a grain immediately.

## Pitfalls

- **Foreign keys**: `database.Open` does not set `PRAGMA foreign_keys=ON` per
  connection. The `ON DELETE CASCADE` on `sturdyRefs.grainId` has therefore
  never worked; delete `keyringEntries` -> `sturdyRefs` -> `grains` explicitly.
- `keyringEntries.sha256 REFERENCES sturdyRefs(sha256)` has no `ON DELETE`
  clause, so even with FKs on, deleting a sturdyRef fails while an entry
  references it. Order matters.
- `Container.Wait()` before `os.RemoveAll`, or the launcher races the delete.
- The purge goroutine must not hold `state` while doing filesystem I/O.
- Do not reuse `RestoreGrain` for "restore from backup" (`M1-03b`); different
  concept, different name.
