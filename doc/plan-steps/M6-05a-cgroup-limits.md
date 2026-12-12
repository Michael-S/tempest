# M6-05a - cgroup memory, CPU, and PID limits

Milestone: M6 - Advanced/optional platform
Plan item: M6.5 (part a of two; part b is `M6-05b`)
Depends on: M0-08 (privileged test harness), M5-01
Blocks: M6-05b, M6-06
Size: 2 weeks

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
