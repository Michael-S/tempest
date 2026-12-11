# M6-05 - Resource limits: cgroups v2, disk quotas, OOM handling

Milestone: M6 - Advanced/optional platform
Plan item: M6.5
Depends on: M0-08 (privileged test harness), M5-01
Blocks: M6-06
Size: 3-4 weeks

## Context

`c/sandbox-launcher.c:180-189` unshares `CLONE_NEWCGROUP`, so the grain sees a
private cgroup namespace, but **no limits are set anywhere**. `BLOCKERS` lists
"Performance isolation with cgroups" as an open item. A single grain can consume
all memory, CPU, and PIDs and take down the server.

Disk: grain data is a plain directory under
`<localstatedir>/sandstorm/grains/<id>/sandbox` with no quota.

## Goal

Every grain runs in a cgroup v2 subtree with memory, CPU, and PID limits, a
disk quota (or a hard size check), and an OOM policy that kills the grain, not
the server. Limits are configurable per grain with server-wide defaults.

## Requirements

R1. cgroup v2 setup, done by the **launcher** (it is single-threaded C and runs
   before the app): after `unshare(CLONE_NEWCGROUP)`, create
   `/sys/fs/cgroup/tempest/<grainID>/`, write `memory.max`, `cpu.max`,
   `pids.max`, and move itself into it (`cgroup.procs`). The launcher receives
   the limits as environment variables or argv (argv is simpler; do not rely on
   env, the agent is exec'd with an empty env).
   - `MEMORY_MAX` default 2 GiB, `CPU_MAX` default `50000 100000` (50%),
     `PIDS_MAX` default 512
R2. On container exit, remove the cgroup directory (the launcher's parent
   already reaps; add cleanup in the Go supervisor after `Wait`).
R3. OOM: `memory.oom.group=1` so the whole grain dies, and read
   `memory.events` on exit to log `oom_kill` counts.
R4. Disk: prefer filesystem quotas (project quotas on XFS/ext4) with a per-grain
   project id; if unavailable, enforce with a periodic size check
   (every 5 min) that marks the grain over-quota and refuses new sessions with
   a clear error. Document that a hard quota needs a filesystem that supports
   it. `DISK_QUOTA_BYTES` default 1 GiB.
R5. Admin overrides per grain (`grains.memoryMax`, `cpuMax`, `diskQuota` columns,
   nullable) and server defaults in settings.
R6. Shell: show the grain's current usage (read `memory.current`,
   `cpu.stat`) and its limits on the grain page.
R7. All of this must degrade gracefully: if cgroup v2 is unavailable (v1-only
   host), log one warning and run without limits rather than refusing to start.
R8. Tests are privileged (`TEMPEST_PRIVILEGED_TESTS=1`).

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

Note: after `unshare(CLONE_NEWCGROUP)` the process is in the new namespace but
the cgroup filesystem path is the host's; verify on the target kernel before
relying on it.

## Steps

1. `c/sandbox-launcher.c`: cgroup setup + argv parsing.
2. `internal/server/container`: pass limits; cleanup after `Wait`; read
   `memory.events`.
3. `schema.go`: per-grain override columns.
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
- `TestDiskQuotaRefusesSessionWhenOver`: fill a grain past the limit, open a
  session -> clear error.

## Definition of done

- Privileged suite passes on a cgroup v2 host.
- Manual: run a memory hog app; only that grain dies.

## Pitfalls

- `unshare(CLONE_NEWCGROUP)` + writing to `/sys/fs/cgroup` requires the cgroup
  filesystem to be mounted rw in the namespace; some distros mount it ro for
  services. Test on the target distro, and document the mount requirement.
- `memory.max` must be set before the process allocates, i.e. before `exec`.
- Killing on OOM is not enough: the app's supervisor (the launcher) must exit
  too, or you leak a pid 1. `memory.oom.group=1` handles it.
- Disk quota via project quotas requires the grains directory to be on a
  filesystem mounted with `prjquota`; document the `mkfs`/`mount` options.
- Do not set `cpu.max` too low for startup; many apps take 10-20s to boot and
  will appear hung at 10% CPU.
