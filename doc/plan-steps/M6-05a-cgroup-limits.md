# M6-05a - cgroup memory, CPU, and PID limits

Milestone: M6 - Advanced/optional platform
Plan item: M6.5 (part a of two; part b is `M6-05b`)
Depends on: M0-08 (privileged test harness), M5-01
Blocks: M6-05b, M6-06
Size: 2 weeks
Status: implemented

## Context

`c/sandbox-launcher.c:183-192` unshares `CLONE_NEWCGROUP`, so the grain sees a
private cgroup namespace, but **no limits are set anywhere**. `BLOCKERS` lists
"Performance isolation with cgroups" as an open item. A single grain can consume
all memory, CPU, and PIDs and take down the server.

Disk quotas are `M6-05b`.

## Goal

Every grain runs in a cgroup v2 subtree with memory, CPU, and PID limits and an
OOM policy that kills the grain, not the server. Limits are configurable per
grain with server-wide defaults, and the shell shows current usage.

## Requirements

R1. cgroup v2 setup, done by the **launcher** (single-threaded C, runs before
   the app): after `unshare(CLONE_NEWCGROUP)`, create
   `/sys/fs/cgroup/tempest/<grainID>/`, write `memory.max`, `cpu.max`,
   `pids.max`, and move itself into it (`cgroup.procs`). The launcher receives
   the limits as argv (not env; the agent is exec'd with an empty env).
   - `MEMORY_MAX` default 2 GiB, `CPU_MAX` default `50000 100000` (50%),
     `PIDS_MAX` default 512
R2. On container exit, remove the cgroup directory (the launcher's parent
   already reaps; add cleanup in the Go supervisor after `Wait`).
R3. OOM: `memory.oom.group=1` so the whole grain dies, and read
   `memory.events` on exit to log `oom_kill` counts.
R4. Admin overrides per grain (`grains.memoryMax`, `grains.cpuMax`, nullable)
   and server defaults in settings.
R5. Shell: show the grain's current usage (read `memory.current`, `cpu.stat`)
   and its limits on the grain page.
R6. Degrade gracefully: if cgroup v2 is unavailable (v1-only host), log one
   warning and run without limits rather than refusing to start.
R7. Tests are privileged (`TEMPEST_PRIVILEGED_TESTS=1`).

## Design

```c
/* in sandbox-launcher.c, after unshare(CLONE_NEWCGROUP) */
mkdir("/sys/fs/cgroup/tempest", 0755);           /* EEXIST ok */
mkdir(cgpath, 0755);
write_file(cgpath "/memory.max", mem_max);
write_file(cgpath "/cpu.max", cpu_max);
write_file(cgpath "/pids.max", pids_max);
write_file(cgpath "/memory.oom.group", "1");
write_file(cgpath "/cgroup.procs", "0");
```

After `unshare(CLONE_NEWCGROUP)` the process is in the new namespace but the
cgroup filesystem path is the host's; verify on the target kernel before
relying on it.

## Steps

1. `c/sandbox-launcher.c`: cgroup setup + argv parsing.
2. `internal/server/container`: pass limits; cleanup after `Wait`; read
   `memory.events`.
3. `schema.go`: memory/cpu override columns.
4. Settings: defaults.
5. Shell: usage display.
6. `make build`.

## Tests

- `TestCgroupCreatedWithLimits` (privileged): start a grain, read
  `/sys/fs/cgroup/tempest/<id>/memory.max`.
- `TestMemoryLimitKillsGrain`: app allocates 4 GiB with a 1 GiB limit -> the
  container exits, the server survives, `memory.events` shows `oom_kill`.
- `TestPidLimit`.
- `TestCgroupCleanedUpOnExit`.
- `TestNoCgroupV2Degrades`: fake a v1 host -> warning, no failure.

## Definition of done

- Privileged suite passes on a cgroup v2 host.
- Manual: run a memory hog app; only that grain dies.

## Pitfalls

- `unshare(CLONE_NEWCGROUP)` + writing to `/sys/fs/cgroup` requires the cgroup
  filesystem to be mounted rw in the namespace; some distros mount it ro for
  services. Test on the target distro and document the mount requirement.
- Do the cgroup setup **before** the `capset()` that `M0-08` added near the end
  of `main()`: after it the launcher has no capabilities left, so it can no
  longer create or populate the cgroup.
- `memory.max` must be set before the process allocates, i.e. before `exec`.
- Killing on OOM is not enough: the app's supervisor (the launcher) must exit
  too, or you leak a pid 1. `memory.oom.group=1` handles it.
- Do not set `cpu.max` too low for startup; many apps take 10-20s to boot and
  will appear hung at 10% CPU.

## Implementation notes

Implemented after a `clarify` call about the conditional `M6-04` timed out:
`M6-04` (inbound email) is still gated by its "only if required / not
approved" Definition of done and was **not** started; `M6-05a` (the lowest
unimplemented step whose dependencies were all merged) was implemented instead.

Design questions put to the user in one `clarify` call timed out, so the
recommended options were taken (all are deviations because R4/R5 did not name a
transport):

1. **Shell usage transport is a new capnp method.** `external.UiView.Controller`
   already went up to `removeGrant @12` (M2-04 did not leave @10 free), so
   `getUsage @13 () -> (usage :GrainUsage)` and a top-level `GrainUsage`
   struct (`external.capnp`) were appended. @0-@13 are now taken; the next free
   Controller method is @14. The shell polls it every 5 s while a grain is
   focused and renders memory/CPU/PIDs usage and limits; when `available` is
   false it shows the effective configured limits and a "cgroup v2 is
   unavailable" note.
2. **Per-grain overrides have a server-rendered admin page, `/admin/grains`**
   (CSRF, admin-only, audited as `grain.limits`), like `/admin/apps`. The
   columns are `grains.memoryMax` and `grains.cpuMax` (migration **18**, TEXT
   nullable; NULL = use the server default). R4 named only memory/CPU
   overrides, so `pids.max` has no per-grain column.
3. **Settings are text with defaults:** `MEMORY_MAX = "2147483648"`,
   `CPU_MAX = "50000 100000"`, `PIDS_MAX = "512"` in `capnp/settings.capnp`;
   `"max"` means unlimited. They are live-editable settings (read when a
   container starts, so a change applies to grains started afterwards), and
   `settings.Validate` rejects malformed values (`cgroup.Validate*`). The
   resolver falls back per field to the schema default if a stored/env value is
   invalid rather than refusing to start the grain (R6).
4. **R1's ordering is corrected: cgroup setup runs *before*
   `unshare(CLONE_NEWCGROUP)`.** A cgroup namespace roots `/sys/fs/cgroup` at
   the caller's current cgroup; doing the setup after the unshare would place
   `tempest/<id>` inside the server's systemd/session slice, so the host-side
   supervisor could not find it at `/sys/fs/cgroup/tempest/<id>`. The launcher
   now removes `CLONE_NEWCGROUP` from the bulk `unshare`, runs
   `setup_cgroups`, then unshares `CLONE_NEWCGROUP` so the grain still sees its
   own cgroup as `/sys/fs/cgroup`. Setup stays before `capset()` as the
   Pitfalls require.
5. **The launcher takes limits as `argv[3..5]`** (memory-max, cpu-max, pids-max)
   after the package and grain ids, and shifts cmd.Args down before exec'ing
   the agent, so the agent's own arguments are unchanged. `container.Command`
   defaults empty fields to the schema defaults and passes them in.
6. **`TestPidLimit` asserts the limit is in force rather than exhausting it.**
   The sandboxed test app cannot fork real processes; the test sets
   `PIDS_MAX=100`, reads `pids.max` and asserts `pids.current > 0`.
7. **`TestNoCgroupV2Degrades` is a Go-seam test, not a v1-host test.** There is
   no cgroup v1-only host here to exercise the launcher's warning branch, so
   the named test (in `container` and `main`) points `cgroup.BasePath` at a
   directory with no grain cgroup and asserts usage/cleanup/supervisor exit
   succeed with `available=false`; the C warning path was verified by reading.
8. **Privileged tests were added but not run.** `TestCgroupCreatedWithLimits`,
   `TestMemoryLimitKillsGrain`, `TestPidLimit` and `TestCgroupCleanedUpOnExit`
   live in `internal/server/main/sandbox_privileged_test.go`, gated by
   `requireSandboxEnvironment` plus a precise `requireCgroupV2` preflight
   (`/sys/fs/cgroup/cgroup.controllers`). This host has no sudo and the
   installed state directories are root-owned, so the privileged DoD/manual
   memory-hog check was not executed; the supervisor's `memory.events`
   reporting and cleanup are covered by `TestReportCgroupExitReadsOOMKillsAndRemovesDir`.
   `cmd/test-app` gained `/allocate?bytes=N` (touches every page) for
   `TestMemoryLimitKillsGrain`; `./_build/test-app.spk` was rebuilt.
9. **`Container.CgroupOOMKills()`** exposes the `oom_kill` count read from
   `memory.events` on exit so `TestMemoryLimitKillsGrain` can assert R3 without
   racing environment cleanup.
10. **`cgroup.Remove` uses `rmdir` on the production path** (cgroupfs allows it
    once processes exit even though control files are listed); only a test
    `BasePath` substitution falls back to `os.RemoveAll` for fake directories.
    The supervisor logs a warning if cleanup fails.
11. **Legacy import parity:** Sandstorm has no per-grain cgroup limits, so
    `grains.memoryMax`/`grains.cpuMax` are left NULL on import (server defaults
    apply). `import.go` documents this, `TestImportGrainLimitsDefault` covers
    it, and the `M7-05a` parity table has the new row.
12. **Operational requirement documented:** `/sys/fs/cgroup` must be mounted
    cgroup v2 and writable by the launcher's capabilities; otherwise the
    launcher logs one warning and runs the grain without limits (R6). See
    `doc/hardening.md` and `doc/configure.md`.

### Tests

`internal/server/cgroup/cgroup_test.go`:
`TestValidateLimits`, `TestReadUsageMissingCgroupIsUnavailable`,
`TestReadUsageReadsCountersAndLimits`, `TestReadUsageUnlimitedMapsToZero`,
`TestReadOOMEvents`, `TestLimitNumbers`, `TestRemoveDeletesCgroup`,
`TestRejectsInvalidGrainID`. `internal/server/container/container_test.go`:
`TestReportCgroupExitReadsOOMKillsAndRemovesDir`, `TestNoCgroupV2Degrades`.
`internal/server/database/grain_limits_test.go`: `TestGrainLimitsCRUD`.
`internal/server/database/legacy/import_test.go`:
`TestImportGrainLimitsDefault`. `internal/server/settings/cgroup_settings_test.go`:
`TestCgroupLimitSettings`. `internal/server/main/grain_limits_test.go`:
`TestResolveGrainLimits`, `TestGetUsage`, `TestAdminGrainLimitsPageAndSave`,
`TestNoCgroupV2Degrades`. Privileged (not run here):
`TestCgroupCreatedWithLimits`, `TestMemoryLimitKillsGrain`, `TestPidLimit`,
`TestCgroupCleanedUpOnExit` in `sandbox_privileged_test.go`.
RED was proven by six compiling mutations (settings validation dispatch,
cgroup dir removal, `oom_kill` reporting, per-grain override application,
GetUsage fallback limits, admin limit validation).

`make build`, `make test-app` and `./scripts/run-tests.sh -count=1` pass. Next
free migration version is **19**. The shell usage panel was type-checked with
`GOOS=js GOARCH=wasm go build ./internal/browser/... ./cmd/webui/` and verified
by reading, not by a browser.
