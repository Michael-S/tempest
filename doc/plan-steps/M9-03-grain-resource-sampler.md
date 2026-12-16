# M9-03 - Periodic grain resource sampler with bounded history

Milestone: M9 - Resource monitoring
Plan item: M9.3 (option A2 from `doc/resource-monitoring-options.md`)
Depends on: M9-02 (extended `cgroup.Usage` with memory details and events)
Blocks: M9-04
Size: 2 days
Status: implemented

## Context

Grain usage is polled on demand by the shell only for the focused grain
(`UiView.Controller.getUsage`, 5 s poll) and by nothing at all for unfocused
grains. `ContainerSet` and the server state live in
`internal/server/main/server.go` (`serverState.containers`,
`containersByGrainID`, `grainSessions`, `rings`) and
`internal/server/main/containerset.go` (`ContainerSet.Start`). Background
loops follow the pattern of the disk-quota loop in
`internal/server/main/diskquota.go` (`diskQuotaInterval`, `diskQuotaCancel`,
`diskQuotaDone`, started in `newServer`, stopped/waited in `Release`).

On container exit, `pkgCommand.reportCgroupExit` in
`internal/server/container/container.go` reads `memory.events` via
`cgroup.ReadOOMEvents`, logs it, returns the `oom_kill` count, and calls
`cgroup.Remove`, deleting `/sys/fs/cgroup/tempest/<id>`. After that, the final
memory snapshot is lost unless captured before `Remove`.

`container.Command` (`internal/server/container/container.go`) is the seam
between `servermain` and the supervisor (`ContainerSet.Start` builds it).
`container.NewTestContainer` is the test double used by many server tests and
has no cgroup.

M9-02 extended `cgroup.ReadUsage` with `memory.peak`, `memory.stat` fields,
`memory.events` fields (including internal `MemoryEventsOOMGroupKill`), and
`SampledAt`.

## Goal

The server samples every running grain's cgroup every 15 s (test-adjustable),
retains a bounded history (120 samples per grain) in memory, captures a final
sample just before the cgroup directory is removed on exit, and forgets a
grain's history when the grain is trashed or purged. History survives container
restarts/exits (until forget) so the admin overview (M9-04) can show peaks and
recent state for grains that are no longer running. The history is bounded and
its memory cost is part of the server's accounted state.

## Requirements

R1. Add a host-testable `resourceSampler` in a new
   `internal/server/main/grainresources.go` (or in
   `internal/server/resourcemon` if it stays free of `servermain` types; either
   is fine, but tests must not require a running sandbox):
   - types:
     ```go
     type GrainSample struct {
         At    time.Time       `json:"at"`
         Usage cgroup.Usage    `json:"usage"`
         Final bool            `json:"final,omitempty"`
     }
     ```
   - `resourceSampler` holds `mu sync.Mutex`, `histories map[types.GrainID][]GrainSample`,
     `maxSamples int` (default `grainHistoryMax = 120`), and test seams
     `now func() time.Time` and `readUsage func(types.GrainID) (cgroup.Usage, error)`
     (defaults `time.Now` and `cgroup.ReadUsage`).
   - methods: `sample(grainID) (GrainSample, bool)` (read usage, skip if
     `Available=false`, append with `Final=false`, enforce ring bound by
     dropping oldest); `recordFinal(grainID, usage)` (append with `Final=true`;
     if the sample is unavailable, skip); `latest(grainID) (GrainSample, bool)`;
     `history(grainID) []GrainSample` (copy); `overview() map[types.GrainID][]GrainSample`
     (copy for rendering); `forget(grainID)`.
   - `sampleRunning(ids []types.GrainID, log *slog.Logger)`: iterate; on read
     error log at Debug (or Warn rate-limited by caller is unnecessary; use
     Debug for missing-cgroup races) and continue.
   - Cap the number of tracked grains if practical (e.g. 4096 histories; when
     full, forget the oldest/least-recently-updated entry) and document it;
     total memory = grains × 120 × small struct.

R2. Wire the sampler into `server`:
   - add `resources *resourceSampler` to `server`, initialized in `newServer`
     (`s.resources = newResourceSampler()`), plus
     `grainResourcesCancel context.CancelFunc`,
     `grainResourcesDone chan struct{}`, and `grainResourcesInterval time.Duration`
     defaulting to `15 * time.Second` (package-level
     `grainResourceSampleInterval = 15 * time.Second`).
   - start a loop in `newServer` like `diskQuotaLoop`:
     `grainResourceLoop(ctx)` ticks on `grainResourcesInterval`; each tick
     snapshots the running grain ids under `s.state.With` (copy ids only, do
     not hold the lock during reads) and calls `sampleRunning`.
   - stop it in `Release()` (cancel and wait on `grainResourcesDone`, following
     the `diskQuotaCancel`/`diskQuotaDone` pattern) before closing the DB or
     releasing containers.
   - in `dropGrainData(grainID)` (trash/purge path) call
     `s.resources.forget(grainID)`. Keep history on `dropGrainRuntime` (restart)
     so the next admin view keeps the prior peak until new samples arrive.
   - expose a `sampleResourcesOnce()` method for tests (snapshot ids + sample
     running) so tests do not depend on ticker timing.

R3. Capture the final sample on container exit:
   - add `OnCgroupExit func(grainID types.GrainID, usage cgroup.Usage)` to
     `container.Command` (nil-safe; existing tests constructing `Command` are
     unaffected because the zero value is nil).
   - add a matching field/hook on `ContainerSet` (e.g.
     `onCgroupExit func(types.GrainID, cgroup.Usage)`, set to `nil`-safe) and
     set it in `newServer` to call `s.resources.recordFinal`.
   - in `pkgCommand.reportCgroupExit`: read the final usage with
     `cgroup.ReadUsage(cmd.GrainID)` before `cgroup.Remove`; derive
     `oomKills`/log lines from its events when readable, falling back to
     `cgroup.ReadOOMEvents` when `ReadUsage` fails (so existing behaviour and
     `TestReportCgroupExitReadsOOMKillsAndRemovesDir`, which writes only
     `memory.events`, still pass). Invoke `OnCgroupExit` (if non-nil and the
     usage is `Available`) before `Remove`, then remove as before.
   - `ContainerSet.Start` passes the hook into `container.Command`.
   - `dropGrainData`/purge already kills containers; final sample is recorded
     by the exit path before `forget` in `dropGrainData`? Order matters:
     `dropGrainData` currently forgets ring after `dropGrainRuntime` returns,
     but container exits asynchronously after `Kill()`; a final sample could
     arrive after `forget`, recreating an entry for a deleted grain. To avoid
     this, have `recordFinal` ignore grains marked forgotten or have
     `dropGrainData` forget *after* waiting for the killed container
     (`killed.Wait()`), or add a `forgotten map[types.GrainID]bool` cleared
     on next `sample`/`recordFinal`? Choose the simplest correct approach:
     wait for `killed.Wait()` outside the lock before `forget` in
     `dropGrainData` (or check the DB/no-resurrection rule) and document it.

R4. Tests (host-buildable, no privileged sandbox):
   - `TestResourceSamplerBoundedHistory`: set maxSamples=3; record 5 samples;
     history length 3 with the newest retained; timestamps/seam `now` used.
   - `TestResourceSamplerSkipsUnavailable`: readUsage returns zero `Usage{}`
     (Available false) -> no history; errors are skipped.
   - `TestResourceSamplerFinalSample`: recordFinal appends `Final=true` and
     `latest` returns it.
   - `TestResourceSamplerForget`: forget removes the entry; forget unknown is
     a no-op.
   - `TestResourceSamplerConcurrentAccess`: many goroutines sample/history —
     run under `-race` (the test script may or may not enable race; at least
     ensure locks are correct).
   - `TestServerSampleResourcesOnce`: fake `cgroup.BasePath` temp dir with a
     grain cgroup and a `container.NewTestContainer` in
     `state.containers.containersByGrainID` (id must be a valid 22-char
     base64url `types.GrainID`), call `srv.sampleResourcesOnce()`, assert
     `srv.resources.latest(id)` has the fake counters; a grain without cgroup
     is skipped.
   - `TestDropGrainDataForgetsResourceHistory`: place a history entry, call
     `dropGrainData`, assert gone; no container is needed (or use a test
     container).
   - `TestReportCgroupExitRecordsFinalUsage` (container package or main): fake
     cgroup files with memory.current/max/cpu/pids/events and a hook captures
     the final usage before cgroup removal; existing
     `TestReportCgroupExitReadsOOMKillsAndRemovesDir` still passes.

R5. Documentation: no user-visible page in this step; no schema change. Keep
   the in-memory bounds documented in code comments. `doc/resource-monitoring-options.md`
   already describes A2.

## Design

The loop does tiny cgroup file reads once per tick per running grain. Do not
keep `container.Container` values or hold `s.state`'s mutex while doing file
I/O; copy grain ids, release the lock, read concurrently? Sequential is fine
for tens of grains; stay simple and deterministic.

The ring bound is simple append-and-drop:
```go
h = append(h, sample)
if len(h) > maxSamples { h = h[len(h)-maxSamples:] }
```
Force a copy when returning `history`/`overview` so callers cannot mutate the
sampler's slice under its lock.

Final sample ordering with `dropGrainData`: `dropGrainData` returns the killed
container and its bool. Currently callers may ignore it; change it carefully
without breaking `trash`/`purge` callers. One safe pattern: inside
`dropGrainData`, after `dropGrainRuntime`, if `killed` found, call
`killed.Wait()` before `forget`. Check callers (`viewcontroller.go` Trash/
delete, tests) for blocking expectations; if waiting is undesirable, add a
`forgotten` check. Document the choice in Implementation notes.

Ticker lifecycle mirrors `diskQuotaLoop`: use `time.NewTicker`,
`defer close(s.grainResourcesDone)`, select on `ctx.Done()`. Set an initial
sample? No — wait for the first tick (or sample immediately then tick; either
is acceptable, pick immediate so the admin page has data quickly; if immediate,
call `sampleResourcesOnce` before the ticker loop). Keep tests using
`sampleResourcesOnce` deterministic.

## Steps

1. `internal/server/main/grainresources.go` + `grainresources_test.go`:
   sampler and unit tests.
2. `internal/server/main/server.go`: fields, init in `newServer`, loop,
   `Release` wait, `dropGrainData` forget.
3. `internal/server/container/container.go`: `OnCgroupExit` field, hook call
   in `reportCgroupExit` before `Remove`; `containerset.go` field/wiring;
   tests.
4. `internal/server/main/server.go` `newServer` wiring of
   `ContainerSet.onCgroupExit` to `s.resources.recordFinal`.
5. Run tests/build/lint; commit/merge; update status/index.

## Tests

Listed in R4; also ensure `TestReportCgroupExitReadsOOMKillsAndRemovesDir`
and existing container tests still pass. `TestServerSampleResourcesOnce`
must use a valid 22-character base64url grain id in `cgroup.BasePath` and
restore `cgroup.BasePath` via `t.Cleanup`.

## Legacy import parity

No database schema or column change. The importer and `M7-05a` parity table
are untouched; resource history is runtime state and is not persisted.

## Definition of done

- `make build` passes.
- `./scripts/run-tests.sh -count=1` passes (including the new sampler and
  container hook tests).
- `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, `scripts/ci-lint.sh`
  pass.
- With a running dev server and a started grain (if a sandbox is available),
  the sampler's history is populated and a grain stop records a final sample;
  if a sandbox cannot run here, the fake-cgroup tests cover the same code path
  and note that in Implementation notes.
- Commit/merge as `M9-03: ...`; update `Status:` and `00-index.md`.

## Pitfalls

- Do not read cgroup files while holding `s.state`'s mutex or while a
  container is being killed; `cgroup.Dir` validation exists for a reason.
- `container.NewTestContainer` has pid 0 and no cgroup; `ReadUsage` returns
  `Available=false` and the sampler must skip it rather than storing zero
  samples.
- The cgroup directory is removed by `reportCgroupExit` after Wait; the final
  read must happen before `cgroup.Remove`. Keep the `ReadOOMEvents` fallback so
  the existing test that only writes `memory.events` still reports OOM kills.
- A killed container can exit asynchronously after `dropGrainData` returns;
  do not let `recordFinal` resurrect a forgotten grain. Wait before `forget`
  or track forgotten ids.
- `Release` ordering: stop/wait the sampler loop before closing/releasing
  state; do not let a tick call into a closed DB (the sampler does not use
  the DB, but follow the existing diskQuota pattern).
- Keep all maps/slices guarded by the sampler's own mutex; return copies.

## Implementation notes

Implemented as specified: `internal/server/main/grainresources.go` holds
`GrainSample` and `resourceSampler` (120 samples per grain, 4096 tracked
grains, least recently updated history evicted when full, `now`/`readUsage`
seams, `sample`/`recordFinal`/`latest`/`history`/`overview`/`forget`/
`sampleRunning`, plus `sampleWithError` so `sampleRunning` can log read errors
at Debug). `server.go` gains `resources`, `grainResourcesCancel`/
`grainResourcesDone`/`grainResourcesInterval`, a 15 s `grainResourceLoop`,
`sampleResourcesOnce`, a synchronous initial sample in `newServer`, a stop/wait
in `Release`, and `forget` in `dropGrainData`. `container.Command` gains
`OnCgroupExit`; `reportCgroupExit` reads the final `cgroup.ReadUsage` before
`cgroup.Remove`, invokes the hook when available, and falls back to
`cgroup.ReadOOMEvents` when `ReadUsage` cannot read the directory (the
existing memory.events-only test still passes). `ContainerSet.onCgroupExit` is
wired in `newServer` to `s.resources.recordFinal` and passed into
`container.Command` by `Start`.

Deviations/choices:

1. Order with `dropGrainData`: it now waits for the killed container
   (`killed.Wait()`, outside the state lock, only when one was found) before
   calling `forget`, rather than tracking forgotten ids. The exit hook runs
   before the container's exited channel closes, so this guarantees the final
   sample lands before the history is dropped and cannot resurrect a deleted
   grain. Trash now blocks until the container has exited; `purgeGrain`'s own
   `killed.Wait()` is a second, immediate return on the closed channel.
2. The initial sample is taken synchronously at the end of `newServer` before
   the loop goroutine starts (per Design and M9-04's assumption); containers
   start lazily, so in practice it samples nothing at construction time and
   the first meaningful sample for a grain is its next tick or exit.
3. No database schema change, so `import.go` and the `M7-05a` parity table are
   untouched; history is runtime state only and restarts empty.

Tests: `internal/server/main/grainresources_test.go`
(`TestResourceSamplerBoundedHistory`, `TestResourceSamplerSkipsUnavailable`,
`TestResourceSamplerFinalSample`, `TestResourceSamplerForget`,
`TestResourceSamplerConcurrentAccess`, `TestResourceSamplerCapsTrackedGrains`,
`TestServerSampleResourcesOnce` — which also asserts `newServer` wired
`ContainerSet.onCgroupExit` to `recordFinal` —
`TestDropGrainDataForgetsResourceHistory`) and
`internal/server/container/container_test.go`
(`TestReportCgroupExitRecordsFinalUsage`; the existing
`TestReportCgroupExitReadsOOMKillsAndRemovesDir` and `TestNoCgroupV2Degrades`
still pass). RED was proven by eight compiling mutations (history bound,
unavailable skip, `Final` flag, `forget`, `sampleResourcesOnce`, drop-path
forget, grain-cap eviction, and the exit-hook call). `make build`,
`./scripts/run-tests.sh -count=1` (the pre-existing `TestBackupDbIsConsistent`
"database is locked" failure appeared in the baseline run and passed
standalone; the final full run passed), `scripts/doc-check.sh`,
`scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass. The manual
dev-server/sandbox check was not run (no installed launcher); the fake-cgroup
tests cover the same code path. **`M9-04` has since been implemented (its
dependencies, M9-01 and M9-03, are merged); `M9-05` has also been implemented;
`M9-06` has since been implemented too, closing the plan.**
