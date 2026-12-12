# M1-04 - Restart a grain's app

Milestone: M1 - Grain and app lifecycle
Plan item: M1.4
Depends on: M1-01 (Controller pattern), M1-02a (`dropGrainRuntime`)
Blocks: M1-08, M1-09
Size: half a day
Status: implemented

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

## Implementation notes

R1-R6 are implemented as written, with these clarifications:

1. **`Server` was already on the impl.** `M1-02b` added `Server *server` to
   `uiViewControllerImpl` and set it at all three construction sites in
   `external-api.go`, so this step only adds `Restart`; no struct or
   construction changes were needed.
2. **`restart @7`** is appended to `UiView.Controller` after
   `deletePermanently @6` (`capnp/external.capnp:203`). `make build`
   regenerates the gitignored `external.capnp.go`.
3. **Trashed grains return `ErrGrainTrashed`, not `ErrNoAccess`.** It is the
   exact error the HTTP layer maps to 410 (`server.go:253`), so a restart of a
   trashed grain answers like every other request for it. The authorization
   check runs first, so a caller without a grant still gets 403/`ErrNoAccess`.
4. **The test double cannot record `Kill`/`Wait` itself.** `container.Container`
   is a concrete struct, not an interface. `TestRestartKillsContainer` uses
   `container.NewTestContainer`, keeps a copy of the container, and asserts
   after `Restart` that the map entry is gone and the bootstrap client was
   released (proving `Kill` ran); `Restart` returning at all proves `Wait`
   returned, because `NewTestContainer` only closes `exited` after `Kill`'s
   cancel. The drop was temporarily made a no-op and all three behaviour tests
   failed, then passed again after restoring it.
5. **Iframe reload is URL-driven.** `OpenGrain.ReloadCount` is bumped by
   `GrainRestarted`; `viewGrainIframe` adds `sandstorm-reload=<n>` to the
   `/_sandstorm-init` URL only when it is non-zero. The init handler drops that
   parameter in its redirect to `path`, so the app never sees it. Changing the
   `src` makes the browser navigate the existing iframe (order and DOM
   attachment are unchanged), which is required because the grain lives on a
   different origin and cannot be reloaded from the shell by script.
6. **Manual DoD not run** (no installed, privileged dev server here). The
   shell-side behaviour has no automated test because `internal/browser` is
   `GOOS=js` only and is outside `scripts/run-tests.sh`; `make build`
   type-checks it. The server side is covered by the four tests below.

Tests added (`internal/server/main/restart_test.go`):
`TestRestartKillsContainer`, `TestRestartDropsSessions` (other grains'
sessions survive), `TestRestartSpawnsOnNextRequest` (factory call count 2),
`TestRestartTrashedGrainFails` (no spawn, `ErrGrainTrashed`).

Legacy import parity: no schema change.

Post-step line-number map for later steps: `viewcontroller.go` `Restart`
345-370 (`Server` field at 27); `capnp/external.capnp` `restart` at 203;
`model.go` `OpenGrain` 122-133; `message.go` `RestartGrain` 152-156,
`GrainRestarted` 158-163, `RestartGrain.Update` 870-890,
`GrainRestarted.Update` 891-899 (types below 146 shift +16); `view.go`
`viewOpenGrainMenu` 472-488, `viewRestartGrainMenuItem` 489-510,
`viewGrainIframe` 619-642. `RestoreBackupFile`'s type moves from 193 to 206
and its `Update` from 680 to 696. Steps that cite those files "as of" an older
commit stay anchored to that commit.
