# M4-03a - Persistent capabilities: save and restore
Status: implemented

Milestone: M4 - App platform APIs
Plan item: M4.3 (part a of two; part b is `M4-03b`)
Depends on: M4-01, M0-04 (sturdyRefs)
Blocks: M4-03b, M4-04a, M4-05
Size: 3-4 days

## Context

`internal/server/main/sandstorm-api.go` is all stubs. The schema
(`capnp/grain.capnp:32-140`) defines:

- `save @8 (cap, label) -> (token :Data)` - persist a capability, return a token
- `restore @4 (token) -> (cap)` - get it back, possibly after a restart
- `drop @5 (token)` / `deleted @6 (ref)` - part b
- `MainView.restore @0 (objectId) -> (cap)` and `MainView.drop @1 (objectId)`

The storage already exists: `sturdyRefs` with `ownerType='grain'`, `owner` =
grain id, `grainId`, and `objectId` (a capnp `AppObjectId`), plus
`SaveSturdyRef`/`RestoreSturdyRef`/`DeleteSturdyRef` (`queries.go:501-587` as of
M0-02; `:500-586` on `54663de`).

The blocker: `sandstormApiImpl` is an empty struct constructed in two places
(`containerset.go:48`, `external-api.go:413` as of M0-02; `:408` before it) with
no access to the DB, the grain id, or the grain's `MainView`.

## Goal

An app can save a capability, be restarted, and restore it. Saved capabilities
survive server restarts. Dropping and `deleted` are `M4-03b`.

## Requirements

R1. `sandstormApiImpl` gains access to the DB, the session store, the grain id
   and the grain's live `MainView` (see Implementation notes; it is constructed
   per container in `ContainerSet.Start`, and the view is attached through
   `container.Command.OnBootstrap`). Release the `MainView` when the container
   dies.
R2. `save`:
   - downcast `cap` to `grain.AppPersistent` (`grain.AppPersistent(cap.AddRef())`)
   - call `save()` -> `(objectId, label)`
   - if an identical `objectId` already exists for this grain (capnp
     canonicalisation comparison), reuse its token (the schema requires dedupe
     by canonical object id)
   - otherwise mint a token (`tokenutil.Gen128Base64()`), `SaveSturdyRef` with
     `OwnerType: "grain"`, `Owner: string(grainID)`, `GrainID`,
     `ObjectID: objectId`, `Expires: maxInt64`
   - store the label: add `sturdyRefs.label TEXT` (nullable) so the owner UI can
     show it
   - return `[]byte(token)`
R3. `restore`:
   - `RestoreSturdyRef(SturdyRefKey{Token, OwnerType:"grain", Owner: grainID})`
   - call `mainView.restore(objectId)` -> capability
   - return it. If the object is gone (`MainView.restore` throws), return a
     clear exception, not a null client.
R4. `restore` must verify the capability was saved *by this grain*: the owner
   type/owner check does that. A token from another grain must fail.
R5. Concurrency: two concurrent `save` calls for the same object id must not
   create two tokens. Use a transaction and a unique index on
   `(grainId, objectId)` - `objectId` is a BLOB and SQLite compares blobs
   bytewise. Add
   `CREATE UNIQUE INDEX sturdyrefs_grain_object ON sturdyRefs(grainId, objectId)
   WHERE ownerType='grain'` (partial index) and handle the conflict by
   re-reading.
R6. Tokens are bearer secrets: store only `sha256(token)` plus, for
   grain-owned refs, a copy sealed with the session-store key so a repeat save
   can return the same token (see Implementation notes deviation 1 and
   `sturdyRefs.token`). Return the token once per call; never log it.
R7. Release `AppPersistent`/`MainView` clients on every path (defer).

## Design

```go
func (api sandstormApiImpl) Save(ctx context.Context, p grain.SandstormApi_save) error {
    return exn.Try0(func(throw exn.Thrower) {
        capArg, err := p.Args().Cap(); throw(err)
        persist := grain.AppPersistent(capArg.AddRef())
        defer persist.Release()
        fut, rel := persist.Save(ctx, nil); defer rel()
        res, err := fut.Struct(); throw(err)
        oid, err := res.ObjectId(); throw(err)
        label, err := res.Label(); throw(err)
        // tx: look for existing (grainId, canonical oid)
        // if none: token := Gen128Base64(); SaveSturdyRef(...)
        out, err := p.AllocResults(); throw(err)
        throw(out.SetToken([]byte(token)))
    })
}
```

Canonical comparison: `capnp.Canonicalize(capnp.Struct(oid))` then compare
bytes, because the app may return semantically identical structs with different
pointers.

## Steps

1. `schema.go`: `label` column + partial unique index (+ migration helper).
2. `queries.go`: `FindGrainObjectRef(grainID, objectIDCanonical)`,
   `LabelSturdyRef`.
3. `sandstorm-api.go`: struct + `Save`/`Restore`; `containerset.go` /
   `external-api.go`: construct with server/grain/mainView.
4. `make build`.

## Tests

- `TestSaveRestoreRoundTrip`: fake `AppPersistent` returning a fixed object id
  and a fake `MainView.restore` returning a capability; save, restore, assert
  the same capability brand.
- `TestSaveDedupesByObjectID`: two saves of the same object -> same token, one
  row.
- `TestSaveConcurrent` (`-race`): 10 goroutines -> one row, all same token.
- `TestRestoreWrongGrainFails`.
- `TestSaveSurvivesServerRestart`: new `server` instance, same DB -> restore
  works (the app's `MainView.restore` is the only live dependency).

## Legacy import parity

Sandstorm stores saved capabilities in its `grains`/`apiTokens` collections with
object ids. Importing them is **not feasible** (the object ids are app-defined,
the apps' data is in `/var`, which is imported; the refs themselves are server
state). Do not import `sturdyRefs` rows of owner type `grain`. Add a `M7-05`
row: "saved capabilities are not imported; apps re-save on first run" - and
verify with an app that survives it (Wekan re-saves its board references on
startup; document any app that does not).

## Definition of done

- `./scripts/run-tests.sh -race ./internal/server/main/ ./internal/server/database/` passes.
- `make build` passes.
- Manual: with an app that uses save/restore (Wekan), create data, restart the
  server, confirm the app reconnects to its data without user action.

## Pitfalls

- `SandstormApi` is per-grain, not per-session. Do not construct it per session
  (the current `external-api.go:413` as of M0-02; `:408` before it - fix it).
- `mainView.restore` must be called on the *live* bootstrap connection; after a
  container restart the old client is dead. Rebuild `mainView` when the
  container is (re)created; never cache it across restarts.
- `objectId` is `AppObjectId` = `AnyPointer`; canonicalise before comparing or
  storing. `capnp.Canonicalize` returns a message whose data you must copy.
- Do not use `RestoreSturdyRef` for this: it checks `expires > now` and the
  `ownerType` you pass must match exactly `"grain"`.

## Implementation notes

Implemented 2026-12-13. `save`/`restore` work; `drop`/`deleted` were
`M4-03b`'s and are now implemented there.

Deviations and the choices behind them:

1. **R6 vs R2: the token is stored, sealed, not only hashed.** A second save
   of the same object must return the same token, but a sha256 cannot be
   inverted after a restart. `sturdyRefs.token BLOB` holds the token encrypted
   with the session-store key (`session.Store.SealToken`/`UnsealToken`, with a
   purpose-bound AD and every configured key accepted so a future key rotation
   keeps working). A database leak alone still does not yield a usable token.
   `FindGrainObjectRef` unseals it on dedupe.
2. **`sandstormApiImpl` carries `db`/`sessions`/`log`, not `server`.** The
   construction sites have what they need directly: `ContainerSet.Start` gets
   the DB and log per call, and `session.Store` is now a `ContainerSet` field
   set by `newServer`. There is no other use for the whole server here; `M4-03b`
   did not need one either.
3. **The API is constructed in `ContainerSet.Start`, not `Get`, and the view is
   attached through a new `container.Command.OnBootstrap` hook.** The bootstrap
   client (`grain.MainView`) exists only after `Command.Start` has established
   the RPC connection, which is also why the step's "constructed in `Get`, which
   has the bootstrap" cannot be literal. The hook runs before the app can issue
   its first call. `grainMainView` (in `containerset.go`) holds the client under
   a mutex, `get` hands out an `AddRef`, and `dropGrainRuntime`/`Release` clear
   it so a dead connection is never used for `restore`.
4. **App object ids must be structs.** `AppObjectId` is `AnyPointer`, but
   canonicalisation and `sturdyRefs.objectId` (`SturdyRefValue.ObjectID
   capnp.Struct`) are struct-shaped. A non-struct id is refused with a clear
   exception instead of being stored under a colliding empty struct.
5. **Dedupe compares the stored encoding.** Both `FindGrainObjectRef` and
   `SaveSturdyRef` run the object id through `encodeCapnp` (canonicalise +
   packed), so comparison is bytewise on the same canonical form. The partial
   unique index `sturdyrefs_grain_object ON sturdyRefs(grainId, objectId)
   WHERE ownerType='grain' AND objectId IS NOT NULL` enforces one row;
   a concurrent loser re-reads the winner in a fresh transaction and returns its
   token. The label stored is `AppPersistent.save`'s `defaultText`; a later save
   with a different label keeps the first one.

Schema: `sturdyRefs.label TEXT` and `sturdyRefs.token BLOB` are added through
`addColumnIfMissing`, plus the partial unique index, so pre-existing databases
migrate in place.

Tests added in `internal/server/main/save_restore_test.go`:
`TestSaveRestoreRoundTrip`, `TestSaveDedupesByObjectID`, `TestSaveConcurrent`
(`-race`; each goroutine gets its own client because go-capnp's in-process
server shares one args buffer), `TestRestoreWrongGrainFails`,
`TestSaveSurvivesServerRestart` (closes and reopens the on-disk DB). The fake
`MainView` in `server_test.go` gained an optional `restoreFunc`.

DoD: `./scripts/run-tests.sh -race ./internal/server/main/
./internal/server/database/` and `make build` pass. The manual Wekan
restart check was **not run** (it needs an installed launcher and a real app);
the restart path is covered by `TestSaveSurvivesServerRestart`.

Legacy import: `sturdyRefs` rows of owner type `grain` are not imported, as the
step specifies; the `M7-05a` "saved capabilities" row already names `M4-03a`
and stays an accepted gap.
