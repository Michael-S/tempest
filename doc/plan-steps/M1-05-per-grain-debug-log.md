# M1-05 - Per-grain debug log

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
