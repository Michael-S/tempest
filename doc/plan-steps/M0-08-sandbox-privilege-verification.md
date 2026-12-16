# M0-08 - Verify the sandbox actually drops privilege

Milestone: M0 - Correctness and security foundation
Plan item: M0.8
Depends on: nothing (test-only; M0-05's container factory helps)
Blocks: M6-06
Size: 2 days
Status: implemented

## Context

`BLOCKERS` says:

```
- [ ] Do some verification that sandbox-launcher actually
      properly drops privileges; right now this isn't well tested.
```

What `c/sandbox-launcher.c` actually does (read it before writing the test):

- It does **not** call `setuid`/`setgid`. It assumes Tempest itself runs as the
  unprivileged `sandstorm` user (`README.md`, "Running"), and the sandbox
  inherits that uid/gid.
- `unshare(CLONE_NEWNS|CLONE_FILES|CLONE_FS|CLONE_NEWCGROUP|CLONE_NEWIPC|CLONE_NEWNET|CLONE_NEWPID|CLONE_NEWUTS|CLONE_SYSVSEM)`
  (lines 180-189). User namespaces are deliberately omitted.
- `mount("", "/", "", MS_REC|MS_PRIVATE, "")` (line 193).
- Assigns `127.0.0.1` and `::1` to `lo` in the new netns (lines 195-238).
- Bind-mounts the package image read-only at `CHROOT_MNT`, the grain's
  `sandbox` dir at `CHROOT_MNT/var`, host `/proc/cpuinfo`, a 16 MiB tmpfs at
  `/tmp`, a tmpfs `/dev` with null/zero/random/urandom, remounted read-only
  (lines 240-260).
- Closes all fds except 1, 2, 3 (RPC), 4 (pid pipe), agent fd (lines 262-278).
- `prctl(PR_CAP_AMBIENT, PR_CAP_AMBIENT_CLEAR_ALL)` and
  `prctl(PR_SET_NO_NEW_PRIVS, 1)` (lines 280-284).
- `pivot_root(CHROOT_MNT, CHROOT_MNT)`, umount old root (lines 309-317).
- `seccomp(SECCOMP_SET_MODE_FILTER, 0, &seccomp_fprog)` (line 320).
- Forks: pid 1 reaps; child `execveat`s `tempest-grain-agent` with an **empty
  environment** (`char *const agent_envp[] = {NULL}`, line 412).

So "privilege drop" here means: same uid as the server, no ambient caps,
`NoNewPrivs: 1`, `Seccomp: 2`, empty env, and a read-only root. There is no
setuid transition to verify. The test must assert *that*, and must fail if any
of it regresses.

## Goal

An automated, root-gated test that starts a real grain and asserts, from inside
the sandbox, that the process has the expected uid/gid, zero capabilities,
`NoNewPrivs`, seccomp mode 2, an empty environment, and a read-only `/` with a
writable `/var`.

## Requirements

R1. Extend `cmd/test-app` (the compatibility fixture, built by `make test-app`)
   with `GET /sandbox-probe` returning JSON:
   `{"uid":..,"gid":..,"capEff":"..","capPrm":"..","noNewPrivs":..,"seccomp":..,"env":[...],"cwd":".."}`
   parsed from `/proc/self/status` and `os.Environ()`. Keep `/` unchanged.
R2. New test `internal/server/main/sandbox_privileged_test.go` with
   `//go:build linux` and a top-of-test guard:

   ```go
   if os.Getenv("TEMPEST_PRIVILEGED_TESTS") != "1" { t.Skip("set TEMPEST_PRIVILEGED_TESTS=1") }
   if os.Geteuid() == 0 { /* allowed, but the uid assertion changes; see R4 */ }
   ```

R3. The test installs `_build/test-app.spk`, creates a grain, starts the real
   container (no factory stub), and issues an HTTP request to
   `/sandbox-probe` through `ServeApp`.
R4. Assertions:
   - `uid`/`gid` equal the server process's `os.Geteuid()`/`os.Getegid()`
     when the test is not run as root; when run as root, assert they are the
     configured `--user`/`--group` (skip if unknown, and say so in the failure
     message).
   - `capEff` and `capPrm` parse to zero (`0000000000000000`).
   - `noNewPrivs == 1`.
   - `seccomp == 2`.
   - `env` is empty.
   - `cwd == "/"`.
R5. A second test asserts filesystem isolation by adding `GET /sandbox-fs` to
   the test app returning whether it can write to `/`, `/tmp`, `/var`, and
   whether `/proc/cpuinfo` is readable. Expect: `/` read-only (write fails),
   `/tmp` writable, `/var` writable, `/proc/cpuinfo` readable.
R6. A third test asserts the grain cannot see host processes: `/sandbox-fs`
   also returns `len(readdir("/proc"))`-ish evidence, or simpler, asserts
   `os.Getpid() == 1`'s namespace by reading `/proc/self/status` `NSpid`.
   Expect the last `NSpid` entry to be small (pid namespace). Keep it robust:
   assert `NSpid` has more than one component.
R7. The test must clean up: kill the container, wait, and remove the grain
   directory. Use `t.Cleanup`.

## Design

The probe endpoint in `cmd/test-app/main.go`:

```go
http.HandleFunc("/sandbox-probe", func(w http.ResponseWriter, r *http.Request) {
    st, _ := os.ReadFile("/proc/self/status")
    // parse CapEff, CapPrm, NoNewPrivs, Seccomp, NSpid
    json.NewEncoder(w).Encode(probe{...})
})
```

Getting a request into the sandbox: `ServeApp(webSession, w, req, root)` with
`httptest.NewRecorder()` and a synthetic `*http.Request` whose URL path is
`/sandbox-probe`. `pkg/exp/websession/handler_test.go` does exactly this
against a fake session; here the session is real.

Note the app is started by `container.Command{...}.Start(ctx)`; the grain agent
runs `sandstorm-http-bridge` or the app directly depending on the manifest. For
`cmd/test-app` the manifest runs the binary and expects HTTP on `:8000`
(`cmd/test-app/main.go` listens on `:8000`).

## Steps

1. `cmd/test-app/main.go`: add `/sandbox-probe` and `/sandbox-fs`.
2. `internal/server/main/sandbox_privileged_test.go`: the three tests.
3. `Makefile`: nothing (test-app target already exists); document the env var
   in `README.md` under a new "Testing" heading (two lines).
4. `BLOCKERS`: tick the privilege-drop item once the test passes in CI.

## Tests

- `TestSandboxDropsPrivileges` (R4)
- `TestSandboxFilesystemLayout` (R5)
- `TestSandboxPidNamespace` (R6)

All three skip without `TEMPEST_PRIVILEGED_TESTS=1`.

## Definition of done

- `TEMPEST_PRIVILEGED_TESTS=1 make test-app && TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run Sandbox` passes as root on a machine with
  namespaces enabled.
- `./scripts/run-tests.sh` still passes unprivileged (tests skip).
- The failure mode is informative: if `NoNewPrivs` is 0, the message must say
  which assertion failed and print the raw status excerpt.

## Pitfalls

- The grain agent is exec'd with an empty environment, so the app cannot rely
  on `PATH`; `cmd/test-app` is a static Go binary, which is fine.
- `os.Environ()` inside the sandbox should be empty, but Go may inject
  `GODEBUG`-like values only if set - assert empty, and if it is not, print the
  slice rather than guessing.
- Running as root makes `uid` assertions meaningless because the launcher does
  not setuid. Either run the suite as the `sandstorm` user, or have the test
  read the configured user from `internal/make`'s config (`config.json`) and
  compare to that. Do not silently pass when the assertion cannot be evaluated.
- `CLONE_NEWCGROUP` requires cgroup v2 or a kernel that permits it; on some
  distros the unshare fails and the launcher panics. If the environment cannot
  run the sandbox at all, skip with the kernel error rather than failing - but
  only for `ENOSYS`/`EPERM`, never silently.
- Do not assert `uid != 0` unconditionally: on a dev box the server may be run
  as root (the README's `sudo` examples do exactly that). The meaningful
  assertions are capabilities, `NoNewPrivs`, seccomp, env, and mount layout.

## Implementation notes

As implemented (commit `M0-08`), post-step line numbers.

What exists now:

- `cmd/test-app/main.go`: `/sandbox-probe` returns
  `{uid,gid,pid,cwd,env,procSelfStatus}`; `/sandbox-fs` returns
  `{rootWritable,rootError,tmpWritable,tmpError,varWritable,varError,
  cpuinfoReadable,cpuinfoError,procEntries}`. `/` is unchanged.
- `internal/server/main/sandbox_privileged_test.go` (`//go:build linux`):
  `requireSandboxEnvironment` (env var + installed launcher + file capability +
  state dirs + `config.ChrootMnt`), `hasCapSysAdmin` (parses the
  `security.capability` xattr), `agentPidOf` (the launcher's reaper has exactly
  one child, the agent), `startSandbox` (real install into `config.PackagesDir`,
  real grain, real container, real `WebSession`), and the three tests
  `TestSandboxDropsPrivileges` (:343), `TestSandboxFilesystemLayout` (:415),
  `TestSandboxPidNamespace` (:436). Each test starts its own sandbox (the
  launcher's `CHROOT_MNT` is global) and cleans up package, grain, container and
  session.
- `internal/server/container/container.go:37`: `Container.Pid()` returns the
  host-visible pid the launcher printed (set at :223).
- `internal/config/derived.go:13`: `config.ChrootMnt`.
- `README.md`: new "Testing" section.

Deviations from the step text, and why:

1. **Kernel facts are read from the host, not from inside the app.** The
   sandbox mounts no procfs (the launcher only bind-mounts the host's
   `/proc/cpuinfo`, `c/sandbox-launcher.c:249`), so `/proc/self/status` does not
   exist inside; the probe reports `procSelfStatus: false`. The test reads
   `CapEff`/`CapPrm`/`CapAmb`/`NoNewPrivs`/`Seccomp`/`NSpid` from
   `/proc/<grain-pid>/status` (the reaper) and `/proc/<agent-pid>/status` (the
   reaper's only child, i.e. the process the launcher execs into).
2. **`env` is not empty.** The grain agent execs the manifest command with
   exactly the manifest's `environ` (`PATH`, `SANDSTORM=1`), and
   `sandstorm-http-bridge` adds `http_proxy`, `HTTP_PROXY`, `no_proxy` for the
   app. The test asserts the manifest entries are present and that **no**
   variable from the server's own environment is inherited, instead of asserting
   an empty list.
3. **The test cannot redirect data directories.** The launcher's paths are
   compiled in, so it installs into the real `config.PackagesDir`/`GrainsDir` and
   needs `config.ChrootMnt`. Environments without them skip with the exact
   reason (missing launcher, no `cap_sys_admin` and not root, missing dirs).
4. **Running as root is supported.** With the launcher fix below, grains no
   longer inherit root's capability sets, so `CapEff`/`CapPrm` == 0 is asserted
   in both cases; `uid`/`gid` are asserted against `os.Geteuid()`/`os.Getegid()`
   (the launcher does not setuid).

Real bugs this step found and fixed (called out because they are not test-only):

- `c/sandbox-launcher.c:229`: the IPv6 loopback socket used
  `socket(AF_INET6, SOCK_DGRAM, IPPROTO_IPV6)`, which always fails with
  `EPROTONOSUPPORT` (41 is not a socket protocol), so **no grain could start**
  on any kernel. Now `0`.
- `c/sandbox-launcher.c:241`: the `::1/128` ioctl failed with `EEXIST` because a
  fresh netns already has `::1` on `lo`; `EEXIST` is now accepted.
- `c/sandbox-launcher.c:328-341`: the reaper (the sandbox's pid 1) never execs,
  so it kept the launcher's `CAP_SYS_ADMIN`/`CAP_NET_ADMIN`/`CAP_MKNOD` for the
  sandbox's lifetime. It now drops its capability sets with `capset()` before
  the seccomp filter goes in (the filter answers `capset` with `ENOSYS`).

Verification performed: `TEMPEST_PRIVILEGED_TESTS=1` runs were executed in a
privileged `ubuntu:24.04` container with `make install`'s layout reproduced
(launcher copied to `Libexecdir`, `cap_sys_admin,cap_net_admin,cap_mknod+ep` set
with `setcap`), both as `uid 1000` (file capabilities) and as root; all three
tests pass in both modes. Unprivileged `./scripts/run-tests.sh` passes with the
three tests skipped. CI now runs this suite as the `sandstorm` user in the
privileged job added by `M7-02` (with a skip gate that turns a skipped
`TestSandbox*` into a failure); that job had not been run on a VM when this
note was written - see `M7-02`'s Implementation notes.
