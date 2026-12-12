# M1-04 - Restart a grain's app

Milestone: M1 - Grain and app lifecycle
Plan item: M1.4
Depends on: M1-01 (Controller pattern), M1-02a (`dropGrainRuntime`)
Blocks: M1-08, M1-09
Size: half a day

## Context

Containers are created lazily by `ContainerSet.Get`
(`internal/server/main/containerset.go:41-57`) and killed only by
`ContainerSet.Release` at server shutdown. There is no way to restart one, and
no way to clear the cached `WebSession` for a grain without a server restart.

`state.grainSessions` is keyed by `grainSessionKey` and holds a
`thunk.Thunk[orerr.OrErr[websession.WebSession]]`. Dropping the entry is
sufficient to force a new `newSession` call on the next request.

## Goal

An owner can click "Restart app"; the container is killed, the cached sessions
for that grain are dropped, and the next request starts a fresh container and
session. In-flight requests fail cleanly.

## Requirements

R1. `uiViewControllerImpl` gains `restart @7` (after `deletePermanently @6`),
   authorised by `authorize`.
R2. Implementation calls `s.dropGrainRuntime(grainID)` (from `M1-02`) which
   kills the container, deletes the container entry and drops all
   `grainSessions` for the grain. Since `M1-02b` it returns the removed
   container and a found flag; the caller waits on that container (see R3).
R3. Return only after the process is actually dead (`Container.Wait()`), so a
   subsequent request cannot race the old process for the sandbox directory.
   Do the `Wait` outside the state mutex.
R4. Shell: a restart button on the grain page with a confirmation ("unsaved
   state in the app will be lost"), and a reload of the iframe afterwards.
R5. Restarting a trashed grain is a no-op error (`ErrNoAccess`/410), not a
   spawn.
R6. Log at info: `restarting grain`, with grain id and whether a container was
   actually running.

## Design

```go
func (c uiViewControllerImpl) Restart(ctx context.Context, p external.UiView_Controller_restart) error {
    var ctr container.Container
    var had bool
    c.DB // not needed
    c.server.state.With(func(st *serverState) {
        ctr, had = st.containers.containersByGrainID[c.GrainID]
        delete(st.containers.containersByGrainID, c.GrainID)
        for k := range st.grainSessions { if k.grainID == c.GrainID { ... delete } }
    })
    if had { ctr.Kill(); ctr.Wait() }
    return nil
}
```

`uiViewControllerImpl` does not currently hold a `*server`; it holds `DB` and
`Session` (`viewcontroller.go:14-18`). Add `Server *server` to the struct and
set it at the three construction sites in `external-api.go`. That is also
needed by `M1-05` and `M1-02`'s runtime drop.

## Steps

1. `viewcontroller.go`: add `Server *server`; implement `Restart`.
2. `external-api.go`: pass `Server: c.server` (the impls there are
   `uiViewControllerImpl{...}`; the field is `api.server` / `vp.server`).
3. `capnp/external.capnp`: `restart @7`.
4. `internal/browser/main/{message,view}.go`: button + confirmation + iframe
   reload.
5. `make build`.

## Tests

- `TestRestartKillsContainer`: fake container records `Kill`/`Wait`; after
  restart the map has no entry.
- `TestRestartDropsSessions`: pre-populate `state.grainSessions`; after restart
  it is empty for that grain and other grains are untouched.
- `TestRestartSpawnsOnNextRequest`: after restart, `getWebSession` creates a new
  container (factory call count 2) and a new session.
- `TestRestartTrashedGrainFails`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: open a grain, note the app's PID in its log, restart, confirm a new
  PID and that the page reloads into a working app.

## Pitfalls

- `Container.Kill` releases the bootstrap client and cancels the context;
  `Wait` blocks on the `exited` channel. Both are safe to call once. Do not call
  `Kill` twice (the second `Release` on a released client panics in some
  capnp-go versions).
- The `grainSession.Release()` method calls `Force()` on the thunk, which can
  block if the thunk is still running. Dropping the map entry is the important
  part; call `Release` after removing it from the map, and consider doing it
  asynchronously if it blocks in practice.
- Do not delete the grain directory on restart. That is `M1-02`/`M1-09`.
