# M1-05 - Per-grain debug log

Status: implemented (2026-12-12); see Implementation notes.

Milestone: M1 - Grain and app lifecycle
Plan item: M1.5
Depends on: M1-01, M1-04 (Controller holds `*server`)
Blocks: M7-01a
Size: 2 days

## Context

`internal/server/container/container.go:125-127`:

```go
// TODO(soon) capture/log stdout/stderr
osCmd.Stdout = os.Stdout
osCmd.Stderr = os.Stderr
```

So app output goes to the server's stdout, mixed with everything else, and is
unavailable per grain. Sandstorm shows a "Debug log" panel per grain.

The sandbox launcher also writes to stdout/stderr (its `panic()` goes to
stderr), so the same stream carries sandbox startup failures - which is exactly
what a user needs to see when an app will not start.

## Goal

Each grain has a bounded in-memory log of its stdout/stderr; the owner can read
the tail from the shell, and a restart or crash is diagnosable without shell
access to the server.

## Requirements

R1. New `internal/server/logging/ring.go`:
   `type Ring struct` with `NewRing(maxLines int) *Ring`,
   `Write(p []byte) (int, error)`, `Lines(since uint64) ([]Line, uint64)`,
   where `Line{Seq uint64, Stream string, Text string, Time time.Time}`.
   Concurrency-safe (`sync.Mutex`). `maxLines` default 1000. Truncate individual
   lines at 8 KiB. Splitting on `\n` with a partial-line buffer per stream.
R2. `container.Command` gains `LogSink *logging.Ring` (nil = current behaviour).
   `pkgCommand.Start` wires two `io.Writer`s that tag the stream:
   `ring.WriterFor("stdout")`, `ring.WriterFor("stderr")` - or one writer with a
   stream tag parameter. Keep `os.Stdout`/`os.Stderr` as a tee when
   `TEMPEST_LOG_STDIO=1` (default off to avoid double logging).
R3. `ContainerSet` owns the rings: `map[types.GrainID]*logging.Ring`, created on
   first `Get`. Rings survive a restart (the user wants to see the crash that
   preceded it); they are dropped on trash/permanent delete. Note that
   `dropGrainRuntime` is called by trash, purge **and `M1-04`'s Restart**: do not
   delete the ring unconditionally in it. Delete it only on the trash/purge
   paths (a flag or a separate helper), or `TestDebugLogSurvivesRestart` below
   cannot pass. Add `Ring(grainID)` accessor.
R4. `uiViewControllerImpl` gains
   `getDebugLog @8 (sinceSeq :UInt64) -> (lines :List(LogLine), nextSeq :UInt64)`
   with
   `struct LogLine { seq @0 :UInt64; stream @1 :Text; time @2 :UInt64; text @3 :Text; }`.
   Authorised owner-or-admin. Reads do not mutate the ring.
R5. Shell: a collapsible log panel on the grain page, polling every 2s while
   open with `sinceSeq`, appending lines, auto-scroll to bottom, a "copy" button.
   Cap the DOM at 2000 lines.
R6. The log must never contain secrets the server controls; app output is the
   app's business. Do not filter.
R7. Memory bound: 1000 lines * 8 KiB * 2 streams worst case is 16 MiB per grain.
   That is too much. Cap at 256 KiB per ring total (evict oldest lines), keep
   `maxLines` as a secondary bound. Document the choice.

## Design

```go
type Ring struct {
    mu    sync.Mutex
    lines []Line
    seq   uint64
    bytes int
    maxBytes, maxLines int
}
func (r *Ring) WriteStream(stream string, p []byte) (int, error)
```

`io.Writer` adapter:

```go
type streamWriter struct{ r *Ring; stream string }
func (w streamWriter) Write(p []byte) (int, error) { return w.r.WriteStream(w.stream, p) }
```

ContainerSet integration: `Get` looks up or creates the ring, passes it in
`container.Command{LogSink: ring}`. `pkgCommand.Start` sets:

```go
if cmd.LogSink != nil {
    osCmd.Stdout = cmd.LogSink.Writer("stdout")
    osCmd.Stderr = cmd.LogSink.Writer("stderr")
} else { osCmd.Stdout = os.Stdout; osCmd.Stderr = os.Stderr }
```

## Steps

1. `internal/server/logging/ring.go` + `ring_test.go`.
2. `container.go`: `LogSink` field and wiring.
3. `containerset.go`: rings map, accessor, creation on `Get`.
4. `server.go`/`M1-02`'s `dropGrainRuntime`: delete the ring only on the
   trash/purge paths, not on `M1-04`'s restart (see R3).
5. `capnp/external.capnp`: `getDebugLog` + `LogLine`.
6. `viewcontroller.go`: implementation.
7. `internal/browser/main/{model,message,view}.go`: panel + polling.
8. `make build`.

## Tests

`logging/ring_test.go`:

- `TestRingSplitsLines`: writes `"a\nb"` then `"c\n"` -> lines `a`, `bc`.
- `TestRingEvictsByBytes` and `TestRingEvictsByLines`.
- `TestRingSinceSeq`: `Lines(0)` returns all, `Lines(last)` returns only new.
- `TestRingConcurrentWriters` (`-race`).

`internal/server/main`:

- `TestDebugLogCapturesAppOutput`: fake container writing to the sink; call
  `getDebugLog`; assert content and `nextSeq`.
- `TestDebugLogRequiresOwner`.
- `TestDebugLogSurvivesRestart`: write, restart, read again.

## Definition of done

- `./scripts/run-tests.sh -race ./internal/server/logging/ ./internal/server/main/` passes.
- `make build` passes.
- Manual: make the test app print something, open the log panel, see it within
  2s; restart and see the pre-restart lines still there.

## Pitfalls

- `os/exec` writes stdout and stderr from two goroutines; the ring must be
  mutex-protected, and line assembly must be per stream or interleaved partial
  lines will corrupt each other.
- Do not hold the ring lock while formatting timestamps in a hot loop; copy
  under the lock, format outside.
- `Container.Wait` returns when the *launcher* exits; the app may have exited
  earlier. The log is the only record, which is why rings survive restart.
- If you tee to `os.Stdout` by default, every line is logged twice in `make dev`
  (once by the server's structured logger, once by the tee). Default the tee
  off.

## Implementation notes

R1-R7 are implemented as written, with these clarifications:

1. **Ring API.** `internal/server/logging/ring.go` has `NewRing(maxLines)`,
   `WriteStream(stream, p)`, `WriterFor(stream)`, `Write` (defaults to
   `"stdout"`) and `Lines(since) ([]Line, uint64)`. `Line` is
   `{Seq, Stream, Text, Time}`, sequence numbers start at 1, and `nextSeq` is
   the number the next line will get. Line splitting is per stream, so
   interleaved partial lines cannot corrupt each other; `\r\n` is normalised
   to `\n`. A line longer than 8 KiB is truncated, and an *unterminated* line
   that grows past 8 KiB is filed in 8 KiB chunks (the tail stays buffered),
   so a binary blob with no newlines cannot grow the buffer without bound.
2. **Memory bound (R7).** `DefaultMaxBytes = 256 KiB` per ring, with
   `maxLines` (default 1000) as a secondary bound; evicted prefixes are
   compacted when they reach half the slice, so eviction is amortised O(1).
   Worst case is therefore 256 KiB per grain for text, not 16 MiB.
3. **Rings are created lazily by access, not strictly by `Get`.**
   `ContainerSet.Ring(grainID)` creates an empty ring on demand, and
   `ContainerSet.Start` asks for it before the process starts, so the
   launcher's first output is kept. `server.logRing` (the accessor used by
   `getDebugLog`) also creates on demand, so reading the log of a grain that
   has never run returns an empty list rather than an error. Rings are
   in-memory only: a server restart loses them (the step's R3 only asks them
   to survive a *grain* restart).
4. **Ring lifetime vs. container lifetime.** `dropGrainRuntime` deliberately
   keeps the ring: `Restart` and the backup download stop the container
   through it, and the user wants the crash that preceded a restart. New
   `dropGrainData` is `dropGrainRuntime` plus `ContainerSet.deleteRing`, and
   is used by `Trash` and `purgeGrain`. `TestDebugLogSurvivesRestart` and
   `TestTrashDropsDebugLog` pin both sides.
5. **`getDebugLog @8` and `struct LogLine` are top-level** in
   `capnp/external.capnp` (`getDebugLog` at 212, `LogLine` at 236), so the
   generated Go type is `external.LogLine`. `time` is Unix milliseconds, not
   seconds (documented in the schema), so ordering within a second is visible;
   0 means "not recorded" and the shell omits the timestamp then. Authorisation
   is `authorizeGrainWrite`, i.e. owner or admin, and reading is side-effect
   free.
6. **The launcher's output is captured too.** `container.Command.LogSink` is
   wired in `pkgCommand.Start` (170-185); with a sink, `osCmd.Stdout/Stderr`
   are the ring's stream writers, otherwise they remain `os.Stdout/Stderr`.
   `TEMPEST_LOG_STDIO=1` wraps them in `io.MultiWriter` with the server's
   stdout/stderr; the default is off so `make dev` does not log every line
   twice.
7. **`osCmd.Wait` replaces `osCmd.Process.Wait`** in the launcher-exit
   goroutine (`container.go:266`). Before, stdout/stderr were `*os.File`, so
   there were no copier goroutines; now that they are writers, exec copies
   output through pipes and only `Cmd.Wait` drains them and closes the parent
   ends. It also guarantees every line is in the ring before `Wait` returns,
   which `Restart` and the backup path rely on. A non-zero launcher exit still
   panics, exactly as before this step.
8. **Shell.** A `Debug log` button in the grain menu
   (`OpenGrain.DebugLogOpen`) renders `viewDebugLogPanel`: a scrollable box,
   newest at the bottom. Messages `ToggleDebugLog` / `PollDebugLog` /
   `DebugLogLines` chain a fetch every 2 s (2 s timer command -> fetch ->
   `DebugLogLines`, which schedules the next), so polling needs no new
   subscription machinery in go-tea. A per-opening `DebugLogEpoch` makes
   in-flight results from a closed panel stale. The model keeps at most 2000
   lines; "Copy" formats the model (not the DOM) and calls
   `navigator.clipboard.writeText`, and the panel scrolls to the bottom after
   each render via a released `js.Func` timeout. CSS lives in
   `internal/server/embed/style.css` (`debug-log-*`).

Tests added:

- `internal/server/logging/ring_test.go`: `TestRingSplitsLines`,
  `TestRingSeparatesStreamsMidLine`, `TestRingStripsCarriageReturn`,
  `TestRingEvictsByLines`, `TestRingEvictsByBytes`, `TestRingSinceSeq`,
  `TestRingTruncatesLongLines`, `TestRingSplitsUnterminatedLongLine`,
  `TestRingConcurrentWriters` (run under `-race`).
- `internal/server/main/debug_log_test.go`:
  `TestDebugLogCapturesAppOutput` (content, streams, seq, nextSeq, poll with
  sinceSeq returns only new lines), `TestDebugLogRequiresOwner` (a shared
  viewer gets `ErrNoAccess`), `TestDebugLogSurvivesRestart`,
  `TestTrashDropsDebugLog`.

DoD status: `./scripts/run-tests.sh -race ./internal/server/logging/
./internal/server/main/` and `make build` pass. The manual browser check was
not run (no display and no installed, privileged dev server here);
`internal/browser` is `GOOS=js` only and outside `scripts/run-tests.sh`, so
`make build` (tinygo/wasm) is what type-checks the shell side.

Legacy import parity: no database schema change, so no `import.go` mapping or
parity-table row is required. The capnp addition is an API surface, not
persisted data.

Post-step line-number map: `logging/ring.go` `NewRing` 71, `WriterFor` 84,
`WriteStream` 98, `addLocked` 134, `Lines` 167; `container.go` `LogSink` 95,
wiring 170-185, `osCmd.Wait` 266; `containerset.go` `Ring` 51,
`deleteRing` 66, `LogSink` wiring 87; `server.go` `rings` init 118,
`dropGrainData` 666, `logRing` 676; `viewcontroller.go` `GetDebugLog` 277
(`Trash` now calls `dropGrainData`); `capnp/external.capnp` `getDebugLog`
212, `LogLine` 236; `model.go` `DebugLog*` fields 135-147 and
`DebugLogLine` 151; `message.go` message types 165-188, `ToggleDebugLog`
935, `fetchDebugLog` 957, `DebugLogLines` 1011, `PollDebugLog` 1035;
`view.go` `viewOpenGrain` 382, `viewDebugLogPanel` 421,
`scrollDebugLogToBottom` 473, `viewDebugLogMenuItem` 563; `style.css`
`debug-log-panel` 257.
