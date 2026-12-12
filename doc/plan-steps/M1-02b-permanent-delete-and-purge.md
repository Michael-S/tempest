# M1-02b - Permanent delete and the 30-day purge

Status: implemented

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

## Implementation notes

Post-step line numbers (tree after this step; the Context and Requirements
above stay as written):

- `internal/server/database/queries.go`: `PermanentlyDeleteGrain` 303-334,
  `GrainsTrashedBefore` 335-356. Everything after `GrainTrashed` shifted by
  +68 lines relative to the tree after `M1-02a`.
- `internal/server/main/purge.go` (new): `purgeLoop` 25-41,
  `purgeTrashedBefore` 42-58, `grainsTrashedBefore` 59-76, `purgeGrain` 77-97;
  constants `grainPurgeRetention` (30 days) and `grainPurgeInterval` (1 hour)
  at 12-21.
- `internal/server/main/server.go`: `server.purgeCancel`/`purgeDone` 71-77;
  `newServer` 108-148 starts the goroutine; `dropGrainRuntime` 624-648 now
  returns `(container.Container, bool)`; `Release` 666-681 stops and waits for
  the purge before closing the database.
- `internal/server/main/viewcontroller.go`: `DeletePermanently` 315-336;
  `errNoServer` 338-340.
- `internal/server/container/container.go`: `Wait` 61-71 (nil-safe),
  `NewTestContainer` 72-102.
- `capnp/external.capnp`: `UiView.Controller.deletePermanently @6` line 195.
- Shell: `message.go` types `DeletePermanently` line 130, `GrainPurged` 146;
  `DeletePermanently.Update` 775-795, `GrainPurged.Update` 796-802;
  `view.go`: `viewTrashedGrain` 493-521 (Delete forever + confirm).

Deviations:

1. **`dropGrainRuntime` returns the container.** R3 needs `Container.Wait()`
   before `os.RemoveAll`, and R7 forbids waiting under the state lock, so the
   container that was removed is handed back to the caller. Trash ignores the
   result; `purgeGrain` Waits on it. `container.Wait` is now nil-safe (a nil
   `exited` channel means a test double with no process), matching `Kill`'s
   nil-safety from `M1-02a`.
2. **`container.NewTestContainer` exists for tests in other packages.**
   `Container` is a struct with unexported fields, so a test in
   `servermain` cannot build one whose `Wait` returns after `Kill`.
   `TestPermanentDeleteStopsContainer` uses it and asserts the bootstrap client
   was released (Kill ran) and that the directory and row are gone. The test
   cannot observe the *order* of Wait vs. `RemoveAll` directly; the ordering is
   guaranteed by `purgeGrain`'s structure, which is the only deletion path.
3. **The purge loop calls `purgeGrain` only.** The Design sketch had the loop
   call `dropGrainRuntime` and then `purgeGrain`; `purgeGrain` drops the
   runtime itself so the two callers (loop and shell) share exactly one path.
   Calling it after a manual delete is a no-op.
4. **`PermanentlyDeleteGrain` also deletes sturdyRefs owned by the grain.**
   R3 says "the grain's sturdyRefs"; the selector is
   `grainId = ? OR (ownerType = 'grain' AND owner = ?)`, because a ref
   restorable only from the deleted grain must not outlive it. The
   keyringEntries delete uses the same selector.
5. **Authorization is a read transaction that is rolled back before any
   deletion.** `DeletePermanently` authorizes with the same
   `authorizeGrainWrite` as trash/restore, rolls the read transaction back, and
   then runs `purgeGrain`. It refuses a grain whose row is already gone with
   `ErrNoSuchGrain`; the underlying deletion path itself is idempotent, which
   is what lets a retried purge succeed.
6. **`Release` waits for the purge goroutine** (via `purgeDone`), not just
   cancels it, so the database is not closed under a purge that is in flight.
7. **Confirmation is the browser's `confirm()` again**, naming the grain and
   stating the data cannot be recovered. `M1-02a` set that precedent; there is
   still no in-app modal.
8. **Tests are split by package.** Named tests: `TestPurgeRemovesData`,
   `TestPurgeKeepsRecentTrash`, `TestPermanentDeleteRemovesKeyringEntries`,
   `TestPermanentDeleteStopsContainer`, `TestPurgeStopsOnRelease` exist as
   specified. Extras: `TestPurgeIgnoresLiveGrains`,
   `TestDeletePermanentlyController` (owner deletes, non-owner gets an error and
   the data survives), `TestPermanentDeleteKeepsOtherGrains`,
   `TestPermanentDeleteIsIdempotent`, `TestGrainsTrashedBefore` (database
   package). RED was verified by disabling the keyringEntries delete
   (`TestPermanentDeleteRemovesKeyringEntries` and
   `TestPermanentDeleteKeepsOtherGrains` failed) and by making the purge loop
   skip its candidates (`TestPurgeRemovesData` failed on both the row and the
   directory).
9. **Legacy import parity:** no schema change, so no importer change and no new
   parity row.

Manual DoD not run (no installed dev server in this environment). The
equivalent assertions are covered by the tests above, `make build` (which
type-checks the wasm shell including the new control), and the full test
script.
