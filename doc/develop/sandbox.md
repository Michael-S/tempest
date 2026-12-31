# Sandbox model

Each grain's app process runs in a Linux sandbox built by
`tempest-sandbox-launcher` (`c/sandbox-launcher.c`), a small C program invoked
by the server's container supervisor. This page describes what the sandbox
provides, what it does not, which authority is dropped on the way in, and how
to reproduce a sandbox failure locally. For the threat model and honest
limitations see [Hardening](../hardening.md); for debugging an app's output see
[Debugging grains](debugging.md).

## Invocation and data layout

The server starts the launcher once per grain with:

```text
tempest-sandbox-launcher <package-id> <grain-id> <memory-max> <cpu-max> <pids-max> [args...]
```

`<package-id>` is a 32-character hex package id and `<grain-id>` a 22-character
base64url grain id (both validated by the launcher). The three limit arguments
are the effective cgroup v2 limits: `memory.max` (bytes or `max`), `cpu.max`
(`<quota> <period>` or `max`), and `pids.max` (count or `max`). They arrive as
argv, not environment, because the grain agent is exec'd with an empty
environment. The launcher also has a one-shot helper mode used by the server
for disk quotas:

```text
tempest-sandbox-launcher --assign-project <dir> <project-id> <quota-bytes|max> [--recursive]
```

The launcher's paths are compile-time constants from the installed layout
(`config.h`): package images under `<localstatedir>/sandstorm/apps/<pkg-id>/`,
grain storage under `<localstatedir>/sandstorm/grains/<grain-id>/sandbox/`, the
new root's mount point at `<localstatedir>/sandstorm/mnt`, and the grain agent
beside the launcher in the release directory (falling back to
`<prefix>/latest/tempest-grain-agent`).

Exit statuses are part of its contract:

- `0` — the sandbox's init was terminated by a signal (the supervisor's normal
  `Kill` path, which sends `SIGKILL` to the reported pid);
- `1` — the launcher failed to set up the sandbox or to wait for its child;
  the reason is printed to stderr (`FATAL: ...` with `REQUIRE(...)` or an
  `ERRNO:` line);
- `2` — the grain agent exited on its own (normal exit or crash); the sandbox's
  init reaps the agent and always exits 2, which the launcher propagates and
  Tempest treats as a grain exit, not a launcher failure;
- in `--assign-project` mode, `0` success, `1` syscall failure, `2` usage error.

The launcher reports the grain's host-visible pid on file descriptor 4, which
it closes on every path, and prints the app's stdout/stderr to file descriptors
1 and 2 (captured into the per-grain debug log by the supervisor).

## What the sandbox provides

The launcher is started by the unprivileged server (`sandstorm` user). Its
file capabilities `cap_sys_admin,cap_net_admin,cap_mknod+ep` are only for
sandbox setup; it drops them before exec'ing the agent and deliberately never
calls `setuid()`/`setgid()`, so a grain runs with the **same uid/gid as the
server**. Running the server as root would make every grain root inside its
namespace; see [Hardening](../hardening.md).

### Namespaces

For each grain the launcher unshares:

- mount (`CLONE_NEWNS`), PID (`CLONE_NEWPID`), network (`CLONE_NEWNET`), IPC
  (`CLONE_NEWIPC`), UTS (`CLONE_NEWUTS`), and cgroup (`CLONE_NEWCGROUP`), plus
  `CLONE_FILES`, `CLONE_FS` and `CLONE_SYSVSEM`.

The cgroup subtree is created and populated **before** `CLONE_NEWCGROUP` is
unshared, so the grain's cgroup namespace is rooted at `<base>/<grain-id>`
(normally `/sys/fs/cgroup/system.slice/tempest.service/<grain-id>` under the
systemd unit, or `/sys/fs/cgroup/tempest/<grain-id>` outside it) and the Go
supervisor can find it at the host path. User namespaces (`CLONE_NEWUSER`) are
deliberately **not** used (they are not universally available on supported
hosts).

### Filesystem

- mounts are made private (`MS_REC|MS_PRIVATE`);
- the package image is bind-mounted **read-only** as the new root;
- the grain's own sandbox directory is bind-mounted writable at `/var` (the
  persistent data directory; it survives restarts and is what grain backup and
  update preserve);
- `/tmp` is a fresh 16 MiB tmpfs (`MS_NODEV|MS_NOSUID`);
- `/dev` is a tmpfs with only `null`, `zero`, `random` and `urandom`, remounted
  read-only (`MS_NOSUID`);
- only the host's `/proc/cpuinfo` is bind-mounted into `/proc` — there is no
  procfs;
- `/` is swapped in with `pivot_root` and the old root is unmounted
  (`MNT_DETACH`);
- the working directory is `/`.

### Network

The new network namespace has only loopback, with both addresses assigned:
`127.0.0.1` (IPv4, for apps and `sandstorm-http-bridge` that hardcode it) and
`::1` (IPv6, for runtimes that expect it). There is no default route and no DNS;
outbound connections are only possible through the platform's IP network
capability (`M4-09b`), which relays approved destinations on the server side
(TCP byte streams and UDP datagrams, `M17-20`) and enforces the policy from
`M4-09a`.

### Process and authority state

- file descriptor limit `RLIMIT_NOFILE`: 1024 soft, 4096 hard;
- all file descriptors are closed before exec except stdout, stderr, fd 3 (the
  capnp RPC socket to the supervisor) and fd 4 (the pid report); the agent
  executable's fd is close-on-exec;
- `PR_CAP_AMBIENT_CLEAR_ALL` clears the ambient capability set;
- `PR_SET_NO_NEW_PRIVS` is set;
- all capability sets are zeroed with the raw `capset` syscall before the
  seccomp filter is installed (the filter answers `capset` with `ENOSYS`, so
  the ordering matters);
- a seccomp-BPF filter (`c/filter-x86_64.s` or `c/filter-arm64.s` over the
  shared `c/filter-common.h`, preprocessed and assembled at build time into the
  generated `_build/bpf_filter.h` that the launcher includes) is installed with
  `SECCOMP_SET_MODE_FILTER`;
- the sandbox's init (pid 1 in the new PID namespace) forks the grain agent,
  then blocks all signals and reaps descendants; the agent is put in its own
  session with `setsid()`;
- the grain agent starts the manifest's action/continue command with the
  manifest's `environ` and nothing else (no environment is inherited from the
  launcher, the server or the host; `sandstorm-http-bridge` adds its own proxy
  variables when it launches the app).

### Resource limits

- **cgroup v2** (`M6-05a`): under the systemd unit, `Delegate=yes` and
  `DelegateSubgroup=supervisor` place the server in
  `/sys/fs/cgroup/system.slice/tempest.service/supervisor` and hand the parent
  unit cgroup to the service user. At startup the server discovers that base
  from `/proc/self/cgroup` (`cgroup.InitDelegated`), enables `cpu`, `memory`,
  and `pids` in its `cgroup.subtree_control`, and passes the base to the
  launcher in `TEMPEST_CGROUP_BASE`; per-grain directories are siblings of the
  `supervisor` subgroup. Outside the unit (sysvinit, direct test invocations)
  the launcher uses the legacy `/sys/fs/cgroup/tempest` base (the server
  defaults to that if delegation is not available, and the launcher also
  derives the parent of a `/supervisor` cgroup when the variable is unset).
  The launcher creates `<base>/<grain-id>`, writes `memory.max`, `cpu.max`,
  `pids.max`, `memory.oom.group=1` and moves itself into `cgroup.procs`. Values
  come from the `MEMORY_MAX`/`CPU_MAX`/`PIDS_MAX` settings (defaults in
  `capnp/settings.capnp`) with optional per-grain overrides on `/admin/grains`.
  The Go supervisor (`internal/server/container/container.go` and
  `internal/server/cgroup/cgroup.go`) removes the cgroup after the container
  exits and reports `memory.events` `oom_kill` counts. If cgroup v2 is
  unavailable or setup fails for any reason (not writable, a missing controller,
  ...), the launcher logs one warning and starts the grain without limits rather
  than refusing to start it.
- **disk quotas** (`M6-05b`): the server runs unprivileged, so the launcher's
  `--assign-project` helper carries `CAP_SYS_ADMIN` and does
  `FS_IOC_FSSETXATTR` (project id plus `FS_XFLAG_PROJINHERIT` for directories)
  and `quotactl_fd(Q_SETQUOTA, PRJQUOTA)`. It is called when a grain directory is
  created, on the 5-minute size-check pass, and after an admin changes a limit.
  A hard quota needs the grains filesystem mounted with project quota support
  (`prjquota` on ext4, `pquota` on XFS); otherwise the platform falls back to a
  size check that refuses new sessions and non-read app requests once usage
  reaches the limit (so a running app can overshoot by up to one tick). See
  [Configure](../configure.md#disk-quotas-and-the-filesystem).
- **Cap'n Proto message limits** (`M6-06`) apply at the platform boundary: the
  grain's RPC connection and the browser websocket each cap messages at 16 MiB
  with a 64 MiB traversal limit and depth limit 64, and reject an oversized
  websocket frame before allocating its buffer. Streaming (`Util.ByteStream`,
  grain backup download, `spk` installs) is unaffected.

## What the sandbox does not provide

- **No user namespace.** Isolation relies on the server running as an
  unprivileged uid and on the launcher's file capabilities. Do not run the
  server as root; a grain gets the server's uid/gid. See
  [Hardening](../hardening.md#operational-hardening-checklist) for why the
  systemd unit does not set `NoNewPrivileges` (it would disable the launcher's
  file capabilities).
- **No procfs.** Only the host's `/proc/cpuinfo` is bind-mounted: the app
  cannot see host processes and cannot read `/proc/self/status` (so it cannot
  inspect its own capabilities, seccomp mode or namespace ids). The privileged
  tests read those facts from `/proc/<host-pid>/status` on the host side.
- **No general network access.** Loopback only; no DNS, no default route, no
  host services. Apps needing outbound TCP or UDP must use the network
  capability and the user's approved host list (TCP streams and UDP datagram
  relay with reply delivery to the app's `returnPort` callback). Loopback,
  link-local, multicast, unspecified, broadcast and the server's own addresses
  are always refused; RFC 1918 and IPv6 unique-local targets only with
  `ALLOW_PRIVATE_NETWORK`.
- **No host binaries or libraries.** Everything the app runs and links against
  must be in the `.spk`; the package image has no `/usr` or `/bin` from the
  host. The manifest's `PATH` is not inherited from the server.
- **No persistence outside `/var`.** `/` is read-only and `/tmp` is a small
  per-start tmpfs (16 MiB).
- **No write/IO or network bandwidth limits.** There is an IO cost on cgroup v2
  hosts from `memory.max`/`cpu.max`/`pids.max` only; there is no `io.max` or
  network shaping.
- **No fallback mode.** A kernel or container runtime that blocks `unshare`,
  `mount`, `pivot_root` or cgroup access cannot run grains. The seccomp filter
  has an equivalent allowlist for x86_64 and arm64/aarch64
  (`c/filter-x86_64.s`, `c/filter-arm64.s`, shared `c/filter-common.h`);
  `c/Makefile` refuses other architectures rather than shipping a
  non-matching filter, and the little-endian layout assumption is a
  compile-time error on big-endian targets.
- **No syscall argument filtering.** The seccomp filter matches mostly by
  syscall number (`madvise`, `mmap`, `mprotect`, `recvfrom`/`recvmsg`/`sendmsg`/
  `sendto`, `setsockopt` are allowed with any flags/options); this is a
  documented accepted risk.
- **No VM boundary.** The host kernel and CPU are shared; kernel
  vulnerabilities and side channels are not defended against.

## Reproducing a sandbox failure locally

The sandbox tests are the privileged suite from `M0-08`
(`internal/server/main/sandbox_privileged_test.go`). They skip unless
`TEMPEST_PRIVILEGED_TESTS=1` and the installed layout is present. Preflight,
in order:

1. `make build` and `sudo env PATH="$PATH" HOME="$HOME" make install` (see
   [Install](../install.md#build-and-install)). Installation puts
   `tempest-sandbox-launcher` in the active release directory with its file
   capabilities
   (`getcap /opt/tempest/latest/tempest-sandbox-launcher` should show
   the three `cap_sys_admin,cap_net_admin,cap_mknod` file capabilities with
   `+ep`), creates the `sandstorm/mnt`
   mount point, and installs `tempest-grain-agent` in the same directory.
2. Make the state directories writable by the server user
   (`<localstatedir>/sandstorm`, `<tempdir>`). `make install` also prepares the
   legacy `/sys/fs/cgroup/tempest` subtree owned by the server user with
   `+cpu +memory +pids` in `cgroup.subtree_control`; the privileged tests
   invoke the launcher directly outside systemd, so they use that base. Under
   the systemd service the launcher uses the delegated unit cgroup
   `/sys/fs/cgroup/system.slice/tempest.service` instead (`Delegate=yes`,
   `DelegateSubgroup=supervisor`, controllers enabled by the server at
   startup); verify the legacy directory exists and is writable by the server
   user (see `doc/develop/ci.md` for the runner requirements).
3. Run the tests as the server user from the checkout with the env var set:

```sh
TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run 'TestSandbox|TestCgroup|TestMemoryLimit|TestPidLimit' -v
```

(`scripts/run-privileged-tests.sh` runs the same suite and fails on sandbox
skips.)

The tests start a real test-app grain and assert the properties above from
both sides: the app's `/sandbox-probe` and `/sandbox-fs` report its uid/gid,
environment, cwd, writability and `/proc` contents, while the test reads
`CapEff`/`CapPrm`/`CapAmb`, `NoNewPrivs`, `Seccomp`, `NSpid` from the host's
`/proc/<pid>/status`. `TestSandboxDropsPrivileges` checks the uid matches the
server's, no capabilities survive in the agent or the reaping init,
`NoNewPrivs=1`, `Seccomp=2`, the environment is exactly the manifest's plus the
bridge's proxy variables, and the cwd is `/`. `TestSandboxFilesystemLayout`
checks read-only `/`, writable `/tmp` and `/var`, and readable
`/proc/cpuinfo`; `TestSandboxPidNamespace` checks the private PID namespace;
the cgroup tests check the limits, the OOM kill, the pid limit and cleanup.

To diagnose a failing grain rather than a test:

- read the grain's debug log in the shell (or `getDebugLog`); the launcher's
  `FATAL`/`ERRNO` lines and the app's own output are there;
- check the launcher exit status: `1` is setup failure, `2` is the app exiting
  (see [Invocation and data layout](#invocation-and-data-layout));
- check `getcap` on the launcher and that the service unit does **not** set
  `NoNewPrivileges`: the kernel ignores file capabilities on exec when
  `NoNewPrivileges=yes` is set, so an installed service with that setting
  cannot use the launcher's `cap_sys_admin` for namespace/mount/cgroup setup or
  project quotas. The generated unit omits it; an old unit preserved across an
  upgrade or a local edit may still carry it (reinstall with
  `sudo env PATH="$PATH" HOME="$HOME" make install ARGS=--force`). The
  privileged tests invoke the launcher
  directly, outside systemd, so they exercise the file-capability path;
- check for the cgroup warning
  `tempest-sandbox-launcher: cgroup v2 ... starting grain without resource
  limits` in the log: the grain still runs, but without limits;
- check the sandbox mount point exists (`<localstatedir>/sandstorm/mnt`) and
  the package image and grain directories are readable/writable by the server
  user;
- for anything the app can observe itself, open `cmd/test-app` and read
  `/sandbox-probe` and `/sandbox-fs`; for the host-side facts, inspect
  `/proc/<grain-pid>/status` while the grain is running (the supervisor logs
  `grain-pid` at debug level).