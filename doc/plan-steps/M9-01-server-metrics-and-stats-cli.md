# M9-01 - Server self-metrics collector and `tempest stats`

Milestone: M9 - Resource monitoring
Plan item: M9.1 (option S2 from `doc/resource-monitoring-options.md`)
Depends on: M5-02 (service/CLI), M5-04 (local control socket)
Blocks: M9-03, M9-04, M9-06
Size: 2-3 days
Status: implemented

## Context

Tempest is one Go process (`tempest`, started by `tempest.service` in
`internal/make/service.go`). It serves the shell static assets, `/_capnp-api`,
and the `ui-*` app proxy in the same process image. Nothing today reports the
process's own memory, the Go runtime's heap, or Tempest's in-process state:
`/health` is the only operational endpoint, and `cgroup.ReadUsage`/
`UiView.Controller.getUsage` only cover a grain. The local control socket
exists (`startControlSocket` and `controlServer.dispatch` in
`internal/server/main/control.go`; one-line request, one-line reply, peer
credentials checked) and is used by `tempest backup` (`cmd/tempest/backup.go`,
`controlStopper`). The CLI dispatch and usage text are in `cmd/tempest/main.go`
(`cliDeps`, `usageText`, `runCLI`), with fake-CLI tests in
`cmd/tempest/main_test.go`.

The server's per-grain/per-client memory that can grow is explicit in
`serverState` (`internal/server/main/server.go`): `containersByGrainID`,
`grainSessions`, and `ContainerSet.rings` (each ring is bounded to 1000
lines / 256 KiB in `internal/server/logging/ring.go`, but the number of rings
grows with grains seen). `server` is built in `newServer` and released in
`Release`.

`doc/resource-monitoring-options.md` describes option S2: one in-process
collector exposed over the existing control socket as `tempest stats` (and
later reused by the admin resource page and the interface-cost step).

## Goal

`tempest stats` asks the running server over the local control socket for a
JSON snapshot containing process RSS/PSS/VmHWM, Go runtime heap/GC/goroutine
metrics, the service cgroup's memory when readable, and Tempest's own counters
(running containers, cached grain sessions, debug rings and ring bytes). The
CLI can print a human table, JSON, or Prometheus text. Missing `/proc` entries,
missing cgroup v2, or missing smaps fields degrade to zero/`available=false`
rather than failing the command.

## Requirements

R1. Add a host-buildable, unit-tested package `internal/server/resourcemon`
   (covered by `scripts/run-tests.sh` through `./internal/server/...`) with:
   - `ProcessStats` read from `/proc/self/status` (`VmRSS`, `VmHWM`, `VmSize`,
     `Threads`) and `/proc/self/smaps_rollup` (`Rss`, `Pss`, `Private_Clean`,
     `Private_Dirty` summed as `PrivateBytes`). Use an injectable package
     variable `ProcRoot` (default `"/proc"`) so tests can use a temp tree; a
     missing file is `Available=false` for the missing section, not an error.
   - `GoStats` from `runtime.ReadMemStats` (`HeapAlloc`, `HeapInuse`,
     `HeapIdle`, `HeapReleased`, `StackInuse`, `Sys`, `NextGC`, `NumGC`) and
     selected `runtime/metrics` values (`/memory/classes/heap/objects:bytes`,
     `/memory/classes/heap/unused:bytes`,
     `/memory/classes/heap/released:bytes`,
     `/memory/classes/heap/stacks:bytes`, `/memory/classes/total:bytes`,
     `/gc/heap/allocs:bytes`, `/gc/heap/goal:bytes`,
     `/sched/goroutines:goroutines`), plus `runtime.NumGoroutine()`.
   - `ServiceCgroupStats` for the server's own cgroup: read `/proc/self/cgroup`,
     take the unified-hierarchy line `0::<path>`, join under an injectable
     `CgroupRoot` (default `"/sys/fs/cgroup"`), and read `memory.current`,
     `memory.max` (`max` -> 0), optional `memory.stat` and `memory.events`.
     Missing/unreadable files are `Available=false` (or zero optional fields),
     not an error.
   - A `Snapshot` struct with stable JSON field names (`time`, `process`, `go`,
     `serviceCgroup`, `tempest`) and a `Prometheus(snapshot) string` formatter
     (see R5).
   - A pure `TempestStats` struct (counters supplied by `servermain` to avoid
     an import cycle): `ContainersRunning`, `GrainSessionsCached`,
     `DebugRings`, `DebugRingBytes`.

R2. Add `logging.Ring.Bytes() int` and `logging.Ring.LineCount() int` (both
   under the ring's mutex) so the server can account for retained debug-log
   memory without copying lines. Unit-test both, including after eviction.

R3. Add `server.Snapshot() resourcemon.Snapshot` in a new
   `internal/server/main/resources.go`:
   - collect `resourcemon.ProcessStats`, `resourcemon.GoStats`, and
     `resourcemon.ServiceCgroupStats` (the last one via a testable seam, e.g.
     `s.collectServiceCgroup` or call directly; production uses
     `resourcemon.ReadServiceCgroup`);
   - read Tempest counters under `s.state.With`: `len(containersByGrainID)`,
     `len(grainSessions)`, `len(rings)`, and summed `Ring.Bytes()` over rings;
   - never hold the state lock across `/proc`/cgroup file reads.

R4. Add a control-socket command `stats` in
   `internal/server/main/control.go`'s `dispatch`: no arguments, returns one
   line of compact JSON (`json.Marshal`, no embedded newlines) from
   `c.srv.Snapshot()`. On failure return `error: ...`. Update
   `control_test.go` with a test that the reply parses as JSON and contains
   the `tempest` counters; keep unknown-command/usage behaviour.

R5. Add `cmd/tempest/stats.go` implementing
   `tempest stats [--format table|json|prometheus] [--control-socket PATH]`
   (default format `table`, socket default `config.ControlSocket`):
   - connect to the unix socket, send `stats\n`, read one reply line with a
     generous cap (e.g. `io.LimitReader(conn, 4<<20)`), print
     `tempest: stats: <error>` to stderr and exit 1 on dial/read/JSON/`error:`
     failures; exit 2 on usage/unknown-format/unknown-flag errors;
   - `table`: compact human lines with bytes formatted as KiB/MiB/GiB and
     `available=false`/`unavailable` notes where appropriate;
   - `json`: one-line JSON of the snapshot;
   - `prometheus`: `resourcemon.Prometheus(snapshot)`.
   Add a `stats` field to `cliDeps`, wire `case "stats"` in `runCLI`, add a
   usage line (`stats [--format table|json|prometheus] [--control-socket PATH]`),
   and add `statsCommand` to `defaultDeps` (or nil-check fallback like other
   commands). Add tests `TestCLIStats...` in `cmd/tempest/stats_test.go` and
   update `cmd/tempest/main_test.go`'s fake CLI.

R6. Prometheus formatter output (stable order, HELP/TYPE lines are nice but
   values are mandatory):
   - `tempest_process_rss_bytes`, `tempest_process_hwm_bytes`,
     `tempest_process_pss_bytes`, `tempest_process_private_bytes`,
     `tempest_process_threads`;
   - `tempest_go_heap_alloc_bytes`, `tempest_go_heap_inuse_bytes`,
     `tempest_go_heap_idle_bytes`, `tempest_go_heap_released_bytes`,
     `tempest_go_sys_bytes`, `tempest_go_next_gc_bytes`,
     `tempest_go_goroutines`, `tempest_go_gc_cycles_total`;
   - `tempest_service_cgroup_memory_current_bytes`,
     `tempest_service_cgroup_memory_max_bytes` (0 means unlimited; include an
     availability/comment or omit when unavailable — pick and document one);
   - `tempest_containers_running`, `tempest_grain_sessions_cached`,
     `tempest_debug_rings`, `tempest_debug_ring_bytes`.
   No grain ids/titles in this output. Values are gauges/counters with plain
   decimal numbers.

R7. Document `tempest stats` and its formats in `doc/troubleshoot.md` (a short
   "Server resource snapshot" subsection under Logs/Resource sections) and
   note that the Prometheus output is scrape-friendly if converted by a
   textfile collector (do not add an HTTP `/metrics` listener in this step).
   `scripts/doc-check.sh` validates advertised subcommands, so the command must
   appear in `usageText`.

## Design

Keep `resourcemon` free of server imports so it can be unit-tested on the host
and reused by later steps. A snapshot looks like:

```go
type Snapshot struct {
    Time          time.Time          `json:"time"`
    Process       ProcessStats       `json:"process"`
    GoRuntime     GoStats            `json:"go"`
    ServiceCgroup ServiceCgroupStats `json:"serviceCgroup"`
    Tempest       TempestStats       `json:"tempest"`
}
```

`ProcessStats` and `ServiceCgroupStats` should each carry
`Available bool` (and optional sub-fields may stay zero when unavailable).
`/proc/self/smaps_rollup` fields are in kB on Linux (`Pss: 1234 kB`); multiply
by 1024. Status fields are also kB for `VmRSS`, `VmHWM`, `VmSize`; `Threads` is
a count. Parse tolerantly: skip lines you do not understand, ignore missing
optional files.

For the control socket, `dispatch` returns a `string` and `handle` prints it
with `fmt.Fprintf(conn, "%s\n", reply)`. `json.Marshal` produces no newlines,
so the one-line protocol is preserved. The CLI should not reuse the 4096-byte
limit from `controlStopper.request` (that limit is for `stop-grain` replies);
use a larger read cap for `stats`.

Tests must be deterministic: use temp dirs for `ProcRoot`/`CgroupRoot`; for
`GoStats` assert non-zero or sane values rather than exact heap numbers.

## Steps

1. `internal/server/logging/ring.go` + `ring_test.go`: add `Bytes`,
   `LineCount`; test bounds/eviction.
2. New `internal/server/resourcemon/` files (`proc.go`, `go.go`, `cgroup.go`,
   `snapshot.go`, `prometheus.go`) and `resourcemon_test.go`.
3. New `internal/server/main/resources.go`: `Snapshot()` and any small seam
   for service cgroup reading; add `resources_test.go` seeding a temp state
   (`containersByGrainID`, `grainSessions`, `rings`) and asserting counters.
4. `internal/server/main/control.go`: `case "stats"`; update
   `control_test.go`.
5. `cmd/tempest/stats.go`, `cmd/tempest/main.go`, `cmd/tempest/main_test.go`,
   `cmd/tempest/stats_test.go`; `doc/troubleshoot.md`.
6. Run the Definition of done checks.

## Tests

`internal/server/logging`: `TestRingBytesAndLineCount`.

`internal/server/resourcemon`:
- `TestProcessStatsParsesStatusAndSmaps` (temp `/proc` files; kB->bytes;
  PSS/Private; missing smaps -> partial/unavailable without error).
- `TestProcessStatsMissingProcIsUnavailable` (missing dir).
- `TestServiceCgroupParsesSelfPathAndMemory` (temp `/proc/self/cgroup` +
  `/sys/fs/cgroup` tree with `memory.current/max/stat/events`; unlimited
  `max` maps to 0; missing tree degrades).
- `TestGoStatsPopulatesFields`.
- `TestPrometheusFormatStable` (contains expected names/values and no grain
  ids; deterministic ordering).

`internal/server/main`:
- `TestSnapshotCountsTempestState` (running container via
  `container.NewTestContainer`, a cached `grainSession`, a ring with text;
  assert counts and ring bytes).
- `TestControlSocketStatsReturnsJSON` (starts test control socket; reply has
  `{"time":`/`tempest`/`process`; unserializes into `resourcemon.Snapshot`).
- `TestControlSocketStatsRejectsArguments` (`stats extra` -> `error: usage`).

`cmd/tempest`:
- `TestCLIStatsUsageAndUnknownFormat` (exit 2).
- `TestCLIStatsReadsControlSocketAndFormats` (fake unix listener replying
  JSON; table contains `RSS`/`Go heap`; `--format json` emits parseable JSON;
  `--format prometheus` contains `tempest_process_rss_bytes`).
- `TestCLIStatsControlErrors` (missing socket/`error:` reply -> exit 1,
  `tempest: stats:` on stderr).

## Legacy import parity

No database schema or column change. `internal/server/database/legacy/import.go`
and the `M7-05a` parity table are untouched.

## Definition of done

- `make build` passes (no wasm/capnp change is expected in this step).
- `./scripts/run-tests.sh -count=1` passes, including the new resourcemon,
  logging, control, and CLI tests.
- `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, and `scripts/ci-lint.sh`
  pass (gofmt/vet/intlgen unaffected).
- Manual smoke: with a dev server running, `./_build/tempest stats`,
  `stats --format json`, and `stats --format prometheus` print non-empty,
  parseable snapshots; with no server running, the command exits 1 with a
  clear `tempest: stats:` error.
- Commit on a `step/M9-01-...` branch as `M9-01: ...`, merge to `main`, and
  update this file's `Status:` and `00-index.md`'s progress row.

## Pitfalls

- The control protocol is one line: never return pretty-printed JSON or
  anything containing a newline from `dispatch`; `json.Marshal` is safe,
  `json.MarshalIndent` is not.
- Do not hold `s.state`'s mutex while reading `/proc` or cgroups; copy the
  counts first. Do not call `Ring.Bytes()` while holding the state mutex if
  that could deadlock with ring writers (the ring has its own mutex and does
  not take the state mutex, but keep the critical sections short).
- `/proc/self/cgroup` can be absent or name a path whose files are not
  readable in containers; degrade to `Available=false` rather than returning
  an error from `Snapshot()`. `memory.max` is the literal `max` when
  unlimited; map it to 0 and document that 0 means unlimited.
- Existing tests use `newServer` and rely on `Release()`; `Snapshot()` must be
  safe on a server with nil/uninitialized optional fields (e.g. a minimal
  `&server{}` in a unit test).
- `scripts/doc-check.sh` checks every `tempest <subcommand>` in docs against
  the binary's `--help`; add `stats` to `usageText` and rebuild before running
  doc-check. Keep `stats` out of the public HTTP router in this step.

## Implementation notes

Implemented on 2026-12-16 on branch `step/M9-01-server-metrics-and-stats-cli`
(commit `M9-01: server self-metrics collector and tempest stats`).

- New package `internal/server/resourcemon` (`proc.go`, `cgroup.go`, `go.go`,
  `snapshot.go`, `prometheus.go`) with exported `ProcRoot` and `CgroupRoot`
  package vars. `ProcessStats` carries `Available` (from
  `/proc/self/status`) and `SmapsAvailable` (from
  `/proc/self/smaps_rollup`); a missing smaps file keeps the status metrics
  and leaves PSS/private at zero. `SmapsRssBytes` stores the smaps `Rss` field
  in addition to the status `VmRSS`. `ServiceCgroupStats` carries
  `Available`, `Path`, `MemoryCurrentBytes`, `MemoryMaxBytes`,
  `MemoryUnlimited` and optional `MemoryStat`/`MemoryEvents` maps. `GoStats`
  has the `runtime.ReadMemStats` fields plus the eight selected
  `runtime/metrics` values. `TempestStats` is the pure counter struct.
- `Snapshot` JSON fields: `time`, `process`, `go` (the Go struct field is
  `GoRuntime` per the Design sketch), `serviceCgroup`, `tempest`; nested
  field names are listed in the struct tags. `resourcemon.Collect(tempest)`
  gathers all sections; `server.Snapshot` builds the snapshot directly so it
  can use its cgroup seam.
- `logging.Ring.Bytes()` and `LineCount()` take the ring mutex. `Bytes()`
  counts retained line text only (an incomplete partial line is not counted
  until its newline is filed).
- `internal/server/main/resources.go` adds `(*server).Snapshot()`. The
  testable seam is the package var `collectServiceCgroup` (default
  `resourcemon.ReadServiceCgroup`), not a server method. Counters and ring
  pointers are copied under `serverState`'s mutex, then ring bytes are summed
  and `/proc`/cgroup files are read outside it. Safe on a zero `&server{}`.
- `control.go` adds `stats` to `dispatch`: no arguments -> compact
  `json.Marshal` one-line reply; arguments -> `error: usage: stats takes no
  arguments`.
- `cmd/tempest/stats.go` implements `tempest stats`, rejects unknown formats
  and extra arguments with exit 2, reads the socket with a 4 MiB cap and
  10 s deadline, and maps dial/read/`error:`/JSON failures to
  `tempest: stats: <reason>` on stderr with exit 1. `main.go` adds the `stats`
  field, `case "stats"`, the `statsCommand` default and the usage line.
- Deviations (all recorded in the code comments as well):
  1. Prometheus output omissions (R6's choice): process metrics are emitted
     only when `Process.Available`, PSS/private only when `SmapsAvailable`,
     and the two service-cgroup metrics only when `ServiceCgroup.Available`,
     so an unavailable section is never reported as a false zero. Go and
     Tempest metrics are always emitted. `service_cgroup_memory_max_bytes` is
     0 for unlimited and its HELP line says so.
  2. The service-cgroup seam is the package variable `collectServiceCgroup`
     rather than a `server.collectServiceCgroup` method; `resourcemon.Collect`
     exists for later reuse but `server.Snapshot` composes the struct itself.
  3. The table renders PSS/Private as unavailable when smaps is missing and
     prints `Memory max: unlimited` when `MemoryUnlimited` is set.
- No database schema change, so `import.go` and the `M7-05a` parity table are
  unchanged.
- Tests added: `internal/server/logging` `TestRingBytesAndLineCount`;
  `internal/server/resourcemon` `TestProcessStatsParsesStatusAndSmaps`,
  `TestProcessStatsMissingProcIsUnavailable`,
  `TestServiceCgroupParsesSelfPathAndMemory`, `TestGoStatsPopulatesFields`,
  `TestPrometheusFormatStable`; `internal/server/main`
  `TestSnapshotCountsTempestState`, `TestSnapshotZeroServerSafe`,
  `TestControlSocketStatsReturnsJSON`,
  `TestControlSocketStatsRejectsArguments`; `cmd/tempest`
  `TestCLIStatsUsageAndUnknownFormat`,
  `TestCLIStatsReadsControlSocketAndFormats`, `TestCLIStatsControlErrors`,
  `TestCLIStatsDelegates`. RED was proven by compiling mutations: ring bytes
  returning 0, kB-to-bytes removal, cgroup `max` handling, ring-byte counter
  drop, `stats` dispatch returning empty, Prometheus metric rename, the
  `stats` argument guard, and the CLI `error:` reply handling.
- `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass (shellcheck not
  installed on this host). The built `_build/tempest stats` was smoke-tested
  against a fake unix socket for `table`, `json` and `prometheus` (all exit 0,
  non-empty and parseable) and against a missing socket (exit 1 with
  `tempest: stats: ...`). The manual dev-server check was not run (no installed
  launcher/sudo); the real server path is covered by the control-socket tests.
- Next step in plan order was `M9-02` (`Depends on: M6-05a, M7-03a`, both
  implemented; `M9-02` has since been implemented, then `M9-03`; `M9-04` has
  since been implemented too, and `M9-05` has also been implemented; `M9-06`
  has since been implemented, closing the plan).
