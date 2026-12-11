# M4-03a - Persistent capabilities: save and restore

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

R1. `sandstormApiImpl` becomes
   `struct { server *server; grainID types.GrainID; mainView grain.MainView; log *slog.Logger }`
   constructed in `containerset.Get` (which has the bootstrap) and in
   `pkgController.Create`. `mainView` is `grain.MainView(c.Bootstrap.AddRef())`;
   release it when the container dies.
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
R6. Tokens are bearer secrets: store only `sha256(token)` (already the case),
   return the token once. Never log it.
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
