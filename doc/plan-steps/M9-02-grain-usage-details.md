# M9-02 - Grain memory details in cgroup usage and the shell panel

Milestone: M9 - Resource monitoring
Plan item: M9.2 (option A1 from `doc/resource-monitoring-options.md`)
Depends on: M6-05a (cgroup limits and `getUsage`), M7-03a (i18n catalog)
Blocks: M9-03
Size: 1-2 days
Status: implemented

## Context

`internal/server/cgroup/cgroup.go` defines `Usage` and `ReadUsage(grainID)`.
Today `ReadUsage` reads only `memory.current`, `memory.max`, `pids.current`,
`pids.max`, `cpu.max`, and `cpu.stat` (`usage_usec`). `memory.peak`,
`memory.stat` and `memory.events` are not read while a grain is running;
`ReadOOMEvents` is only called on exit by `container.reportCgroupExit`.

`capnp/external.capnp` defines `struct GrainUsage` with fields `@0` through
`@11` (available, memoryCurrent/Max @1/@2, CPU @3-@5, pids @6/@7, disk @8-@11),
returned by `UiView.Controller.getUsage @13` in
`internal/server/main/viewcontroller.go` (`uiViewControllerImpl.GetUsage`).
The shell copies it into `internal/browser/main/model.go`'s `GrainUsage`,
fetches it in `internal/browser/main/message.go` (`fetchGrainUsage`), and
renders it in `internal/browser/main/view.go` (`viewGrainUsagePanel`). All
user-visible strings go through `internal/browser/intl/locales/en.json`
(M7-03a; `ci-lint` runs `intlgen -check`, and there is an AST gate against
hardcoded shell strings).

Existing tests: `internal/server/cgroup/cgroup_test.go`
(`TestReadUsageReadsCountersAndLimits`, `TestReadUsageUnlimitedMapsToZero`,
`TestReadUsageMissingCgroupIsUnavailable`), and
`internal/server/main/grain_limits_test.go` (`TestGetUsage`,
`TestNoCgroupV2Degrades`).

## Goal

The grain's memory panel and `getUsage` show more than `memory.current`:
high-water mark (`memory.peak` when the kernel exposes it), the `memory.stat`
breakdown (anon, file, kernel, slab, sock, shmem), running `memory.events`
counters (`high`, `max`, `oom`, `oom_kill`) so the user can see that a limit
was hit, and a sample timestamp. The additions are backward-compatible capnp
fields, optional kernel files degrade to zero, and existing behaviour when
cgroup v2 is unavailable is preserved.

## Requirements

R1. Extend `cgroup.Usage` (internal struct) with:
   - `MemoryPeak uint64` from `memory.peak` (optional: missing file -> 0);
   - `MemoryAnon`, `MemoryFile`, `MemoryKernel`, `MemorySlab`, `MemorySock`,
     `MemoryShmem` from `memory.stat` keys `anon`, `file`, `kernel`, `slab`,
     `sock`, `shmem` (optional: missing file -> all zero; unknown keys ignored;
     malformed non-numeric lines skipped rather than failing the snapshot);
   - `MemoryEventsHigh`, `MemoryEventsMax`, `MemoryEventsOOM`,
     `MemoryEventsOOMKill` from `memory.events` keys `high`, `max`, `oom`,
     `oom_kill` (optional: missing -> zero);
   - internal `MemoryEventsOOMGroupKill uint64` from `oom_group_kill` (used by
     M9-03's exit path; no capnp field required);
   - `SampledAt time.Time` set to `time.Now()` when `ReadUsage` returns
     `Available=true`.
   Keep existing required files (`memory.current`, `memory.max`,
   `pids.current`, `pids.max`, `cpu.max`, `cpu.stat`) and their error
   behaviour; only the new kernel files are optional. `ReadUsage` on a missing
   cgroup still returns `Usage{}` with `Available=false` and nil error.

R2. Append fields to `struct GrainUsage` in `capnp/external.capnp` with new
   ordinals (never renumber/reuse existing fields):
   ```
   memoryPeak @12 :UInt64;
   memoryAnon @13 :UInt64;
   memoryFile @14 :UInt64;
   memoryKernel @15 :UInt64;
   memorySlab @16 :UInt64;
   memorySock @17 :UInt64;
   memoryShmem @18 :UInt64;
   memoryEventsHigh @19 :UInt64;
   memoryEventsMax @20 :UInt64;
   memoryEventsOom @21 :UInt64;
   memoryEventsOomKill @22 :UInt64;
   sampledAtMillis @23 :UInt64;
   ```
   The struct's next free field is `@24`; `UiView.Controller` methods are
   unchanged (`@16` is still free for a future method). Update the field
   comments to name the kernel files and the optional/missing semantics, and
   mention `memory.peak` when the kernel exposes it.

R3. `uiViewControllerImpl.GetUsage` in
   `internal/server/main/viewcontroller.go` copies the new `Usage` fields to
   the capnp result (`SetMemoryPeak`, ..., `SetSampledAtMillis` using Unix
   milliseconds when `SampledAt` is non-zero). When `Available=false`, keep
   the current fallback behaviour (zero counters, effective configured limits)
   and leave the new fields zero.

R4. Shell (`internal/browser/main`):
   - add the same fields to `GrainUsage` in `model.go` and copy them in
     `fetchGrainUsage` in `message.go`;
   - in `viewGrainUsagePanel` (`view.go`), keep the existing Memory/CPU/PIDs/
     disk rows and additionally show:
     - peak memory (`grain.memory_peak`) when `MemoryPeak` is non-zero, or
       always with 0 formatted as `0 KiB` (pick one; tests/documentation should
       match);
     - a breakdown row (`grain.memory_breakdown` with anon, file, kernel,
       slab, sock, shmem) when any breakdown field is non-zero;
     - a limit-hit note (`grain.memory_limit_hit` with `memory.events max` and
       `oom_kill` counts) when `MemoryEventsMax > 0 || MemoryEventsOOMKill > 0`.
   All new strings must be catalog keys (no hardcoded UI text). Add the keys
   to `internal/browser/intl/locales/en.json` (e.g.
   `grain.memory_peak`, `grain.memory_breakdown`, `grain.memory_limit_hit`),
   then run `go generate ./internal/browser/intl/...` so the catalog is
   normalized. If any non-UI literal is added to the shell, add it to
   `internal/browser/intl/string-allowlist.txt`.

R5. Tests: extend `internal/server/cgroup/cgroup_test.go` with a fixture that
   writes `memory.peak`, a multi-key `memory.stat`, and a multi-key
   `memory.events` and asserts every field; add a test with only the required
   files asserting optional fields are zero and no error. Extend
   `internal/server/main/grain_limits_test.go`'s `TestGetUsage` to write the
   new files and assert the new capnp getters (including `SampledAtMillis >
   0`); keep/add `TestNoCgroupV2Degrades`. Shell changes are type-checked by
   `make build`, not by `scripts/run-tests.sh`.

R6. Documentation: update `doc/resource-monitoring-options.md` only if it
   states what exists today; do not change the option definitions. No schema
   change.

## Design

`memory.stat` and `memory.events` are newline-separated `key value` pairs
with integer values (sometimes zero). Write one small parser
`parseKeyedUint64(data []byte) map[string]uint64` in `cgroup` that splits on
whitespace, skips malformed/unknown lines, and returns the map; missing files
are handled by the caller (return zeros). Read optional files with a helper
like `readOptionalUint(path)` that returns `0, nil` on `os.IsNotExist` and
propagates other errors (or logs/ignores per file — pick consistent
behaviour; missing files must not make `Available` false).

Sample timestamp: setting `SampledAt = time.Now()` in `ReadUsage` keeps the
server responsible for time (the shell displays no clock requirement). If the
shell displays nothing time-based, the capnp field still records freshness for
admin/M9-03 use.

Formatting bytes in the shell already uses `formatBytes` inside
`viewGrainUsagePanel`; reuse it. Keep the panel compact: existing rows first,
then peak/breakdown/limit note. `l10n.T` positional placeholders `{0}`...`{5}`
work for strings.

## Steps

1. `internal/server/cgroup/cgroup.go` and tests: extend `Usage`, read optional
   files, parse `memory.stat`/`memory.events`, set `SampledAt`.
2. `capnp/external.capnp`: append the fields; run `make build` to regenerate
   `capnp/external/external.capnp.go` (gitignored; do not commit it).
3. `internal/server/main/viewcontroller.go`: set new result fields; update
   `grain_limits_test.go`.
4. `internal/browser/main/model.go`, `message.go`, `view.go`: copy fields,
   render rows; add catalog keys in `en.json` and run
   `go generate ./internal/browser/intl/...`.
5. `make build`; `./scripts/run-tests.sh -count=1`; `scripts/ci-lint.sh`;
   `scripts/doc-check.sh`. Commit/merge and update status in `00-index.md`.

## Tests

- `TestReadUsageMemoryDetails` (cgroup): `memory.peak` + all six
  `memory.stat` fields + `memory.events` fields + `SampledAt` non-zero.
- `TestReadUsageOptionalFilesMissing` (cgroup): required files only; optional
  fields zero; `Available=true`; no error.
- `TestReadUsageStatsParserSkipsMalformed` (cgroup): junk/unknown keys skipped.
- `TestGetUsage` (main): new capnp fields populated from a fake cgroup;
  unavailable path still returns zero counters and configured limits.
- `TestNoCgroupV2Degrades` (main): still passes with `Available=false`.
- Shell: `make build` (tinygo/wasm type check) and `scripts/ci-lint.sh`
  (`GOOS=js GOARCH=wasm go vet` plus intlgen/AST string gate).

## Legacy import parity

No database schema or column change. The importer and `M7-05a` parity table
are untouched.

## Definition of done

- `make build` passes and regenerates capnp Go bindings cleanly.
- `./scripts/run-tests.sh -count=1` passes.
- `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, and `scripts/ci-lint.sh`
  pass (including `intlgen -check`).
- Manual/smoke (if a browser is available): the focused grain's Resource
  usage panel shows peak and breakdown when cgroup v2 files exist, and still
  shows the unavailable note with configured limits when they do not.
- Commit/merge with message `M9-02: ...`, update `Status:` and
  `00-index.md`.

## Pitfalls

- `capnp/*.capnp.go` files are gitignored and generated by `make build`;
  never hand-edit or commit them. Only append fields with new ordinals to
  `GrainUsage`, never renumber existing ones.
- `scripts/run-tests.sh` does not build/test `internal/browser/...` because it
  is `GOOS=js` only; use `make build` and `scripts/ci-lint.sh` for the shell.
- `memory.peak` may not exist on older kernels, and a grain's cgroup may be
  removed between the stat and file reads; treat `ENOENT` on optional files as
  zero, and do not turn a missing optional file into `Available=false`.
- `memory.current` includes page cache; do not label the total as "app heap"
  in the UI. The breakdown row is what distinguishes anon/file/kernel/slab/etc.
  The unavailable note says cgroup v2 is unavailable; keep that truthful when
  the grain is stopped.
- `en.json` is normalized by `intlgen`; add keys with the exact names used by
  `l10n.T`/templates, then run `go generate` before `ci-lint`. The AST gate
  rejects hardcoded UI strings in the shell; non-UI literals need the
  allowlist.
- Keep `GrainUsage` JSON/host tests unaffected: any existing test constructing
  `GrainUsage` by field name keeps compiling if new fields are additive.

## Implementation notes

Implemented. `internal/server/cgroup/cgroup.go` (`ReadUsage` now at
lines 243-322) adds the R1 fields to `Usage`, reads `memory.peak`,
`memory.stat` and `memory.events` through `readOptionalFile`/
`readOptionalValue` (lines 323-355), parses keyed values with
`parseKeyedUint64` (lines 356-372), and sets `SampledAt` at the end of every
live snapshot. `ReadOOMEvents` (lines 401-431) is unchanged for the exit path.
`capnp/external.capnp` appends `memoryPeak @12` through
`sampledAtMillis @23` to `GrainUsage` (struct at line 754; next free field is
`@24`, `UiView.Controller` still free at `@16`) and updates the `getUsage`
comment. `uiViewControllerImpl.GetUsage` is now lines 335-393 and sets all
twelve new fields (`SampledAtMillis` only when `SampledAt` is non-zero, so the
unavailable fallback leaves them zero). Shell: `GrainUsage` (`model.go:462`)
gains the same fields plus `SampledAt time.Time`, `fetchGrainUsage`
(`message.go:2088`) copies them, `viewGrainUsagePanel` (`view.go:1466`) adds a
peak row only when `MemoryPeak != 0`, a breakdown row when any of the six
breakdown fields is non-zero, and a limit-hit note when
`MemoryEventsMax > 0 || MemoryEventsOOMKill > 0`. Catalog keys:
`grain.memory_peak`, `grain.memory_breakdown`, `grain.memory_limit_hit` in
`en.json`; the two combined CSS class literals
(`grain-usage__row grain-usage__breakdown` /
`grain-usage__row grain-usage__limit-hit`) were added to
`string-allowlist.txt` after the AST gate flagged them. `doc/resource-monitoring-options.md`
"What the shell reads today" bullet was updated (R6); option definitions were
left unchanged.

Deviations/choices: (1) a missing (`ENOENT`) optional file maps to zero as
required, while a non-ENOENT read error on an optional file is propagated like
the required-file errors, and malformed `memory.peak` is an error; malformed
or unknown lines inside `memory.stat`/`memory.events` are skipped by the
shared parser as R1 requires. (2) the peak row is only rendered when
`MemoryPeak` is non-zero (the step allowed either choice). (3) `memory.stat`
counters are read from the same cgroup read as `memory.current`; no pressure
fields were added (not in R1). No schema change, so the importer and the
`M7-05a` parity table are untouched.

Tests: `TestReadUsageMemoryDetails`, `TestReadUsageOptionalFilesMissing`,
`TestReadUsageStatsParserSkipsMalformed` in `cgroup_test.go`; `TestGetUsage`
extended with the new files/getters and a zero-assertion for the unavailable
path (`TestNoCgroupV2Degrades` still passes). RED proven by six compiling
mutations (drop `MemoryAnon` assignment, ignore `memory.peak`, make missing
optional files an error, fail the parser on a non-numeric line, drop
`SetMemoryPeak`, disable `SetSampledAtMillis`). `make build`,
`./scripts/run-tests.sh -count=1` (after the pre-existing
`TestConnectProxiesBytes` TempDir flake, which passed standalone and on the
rerun), `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and
`scripts/ci-lint.sh` pass. The manual browser check was not run (no browser);
the panel wiring was verified by reading and type-checked by `make build`.
Next step in plan order was `M9-03`; it has since been implemented.
