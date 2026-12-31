# No move to WASM server runtimes planned

Tempest is incompatible with WASM server runtimes such as Wasmer/WASIX and
Wasmtime/WASI in its current form.

Short answer: yes for the hosted apps in principle, no for Tempest itself as it
exists today, and yes, moving the apps onto Wasmer/Wasmtime would trade away or
weaken several of the current safety properties (while gaining others). Details
below.

Two different things can be meant by "convert the project to run on the
runtimes":

1. Run each grain (hosted app) as a WASM module in an embedded
   Wasmtime/Wasmer runtime instead of the Linux sandbox.
2. Run the Tempest server itself as a WASM module on Wasmer/Wasmtime or a
   wasmer.io-hosted environment.

The repository supports reading 1 as the plausible path; 2 is not realistic
without redesign.

## What Tempest actually is today

- Hosted apps are arbitrary Linux executables packaged in `.spk` files. The
  server starts each grain through `c/sandbox-launcher.c`, a small C helper
  with file capabilities that creates mount/PID/net/IPC/UTS/cgroup namespaces,
  `pivot_root`s into a read-only package image, mounts a writable `/var`, a
  16 MiB `/tmp`, a minimal `/dev`, installs a seccomp-BPF allowlist, clears
  capabilities/ambient caps, sets `NoNewPrivs`, applies cgroup v2 memory/CPU/PID
  limits and disk project quotas, then execs `tempest-grain-agent`. The agent
  reads `/sandstorm-manifest` and execs the app command (normally
  `sandstorm-http-bridge`, which listens on `127.0.0.1` and talks Cap'n Proto
  to the server over a socketpair passed as fd 3).
- The server itself is Linux-specific Go (`go 1.27.5`): cgo via
  `github.com/mattn/go-sqlite3`, `unix.Socketpair`,
  `unix.GetsockoptUcred`/`SO_PEERCRED`, `IPV6_V6ONLY`, signal handling,
  `os/exec` to run the launcher and `systemctl`/`setcap`, and on-disk state
  (SQLite, certs, backups, pid/log files). Its browser UI is already a
  `GOOS=js GOARCH=wasm` module, but that is browser JS-hosted wasm, not WASI.
- The README previously listed a "WASM build that might be able to run on
  WASIX/wasmer.io or WASI/wasmtime hosting" future goal; that goal has been
  dropped, and this is not something implemented.

## Would Go apps run on Wasmer/Wasmtime?

In principle yes: Go 1.21+ has a native `GOOS=wasip1 GOARCH=wasm` port,
producing WASI preview-1 command modules that Wasmtime and Wasmer run. No
cgo, so apps (and any libraries) would need to be pure Go. Constraints that
matter:

- Go's wasip1 runtime is single-threaded (no OS threads), so goroutines work
  but parallel CPU use does not.
- The standard library is partial. In the Go tree installed here, syscall
  `Socket`/`Bind`/`Listen`/`Connect` and `StartProcess` (`os/exec`) all return
  `ENOSYS` on wasip1. There is no fork/exec, no unix sockets, no signals, no
  subprocesses. OS access is via preopened directories and inherited
  stdio/argv/env.
- That breaks the current bridge architecture: the app and
  `sandstorm-http-bridge` expect loopback TCP plus a socketpair fd. A WASM
  conversion would need the bridge/platform boundary redesigned (in-process
  handler call, Wasmtime's WASI preview-2 sockets/components, or Wasmer's
  WASIX, which adds sockets/threads/fork, but then standard Go's wasip1
  toolchain is not the target -- you would need Wasmer's WASIX Go support or a
  Rust/C bridge). The bridge binary itself is shipped inside `.spk` files by
  Sandstorm's packer; it would also have to become WASM.
- Wasmer and Wasmtime are different: Wasmtime is a WASI runtime (preview 1/2)
  with fuel/epoch CPU interruption and memory limits; Wasmer is a runtime plus
  registry/edge platform, with WASIX extensions. Hosting on wasmer.io Edge is
  a serverless-ish platform, not a drop-in Linux server with persistent
  disks/daemons/TLS/ACME/systemd, so the "wasmer.io" part fits poorly with a
  self-hosted platform like Tempest.

## Could Tempest itself be compiled to WASM?

Not as-is. Beyond cgo/SQLite and the Unix-specific syscalls, WASI has no
capabilities, namespaces, mount, cgroups, seccomp, `/proc`, fork/exec, or Unix
domain sockets. The sandbox launcher and all the OS-level control it performs
cannot run under WASI. Porting the server would mean rewriting the storage
layer (host-provided SQLite or embedded pure-Go DB), moving the control
channel off Unix sockets, dropping systemd/setcap/update/backup process calls,
and getting sockets/TLS/background scheduling from the host runtime (WASI p2
HTTP, etc.). That is a different architecture, not a conversion.

## Safety: what would be lost, weakened, gained

Gained:

- Memory-safety and fault isolation by construction: a WASM module cannot
  touch host memory or make raw syscalls; all filesystem/network/clock/random
  access goes through host imports. This removes the app's kernel syscall
  attack surface (the current seccomp filter is a coarse x86_64/arm64
  allowlist that even admits `mmap`/`mprotect` with any flags -- a documented
  accepted risk).
- Much finer capability control: preopen only the read-only package image and
  the grain's `/var`; export no network imports; no `/proc` or devices to
  expose. No privileged C launcher, no `setcap`, no namespaces needed.
- Portability: the same module runs on Linux/Windows/macOS/ARM64, which
  addresses the repo's ARM64 and non-Linux goals.
- Runtime enforcement of memory caps and CPU interruption (Wasmtime
  fuel/epoch; Wasmer has its own limiters) can replace some of the cgroup role
  for a single module.

Lost or weakened:

- The Linux kernel boundary is replaced by the WASM runtime as the TCB.
  Wasmtime/Wasmer are large JIT engines with a history of sandbox-escape CVEs;
  a bug in the compiler/runtime or in the host's WASI implementation is an
  escape. Today the trusted sandbox code is a small C launcher plus the kernel
  (which the docs already admit is shared, without a VM boundary). If you
  embed the runtime inside the server process, a runtime memory-safety bug
  reaches the server directly; running each grain in a separate wasmtime
  process inside the existing namespaces/cgroups is the way to keep defense in
  depth.
- Resource isolation is no longer kernel-enforced. There is no cgroup v2,
  OOM-kill-the-group, PID limit, or disk project quota in WASI. You must
  explicitly configure module memory limits (default linear-memory ceiling is
  up to 4 GiB), CPU metering/epoch timeouts, and keep disk quotas on the host
  filesystem. Instruction metering is not the same as wall-clock CPU; a
  blocking host call can hold up a thread/instance. Wasmer's
  metering/limits are less battle-tested than cgroups.
- Network isolation becomes host configuration. The current net namespace
  guarantees loopback-only and outbound via the server-side capability dialer.
  With WASIX or WASI sockets, a module can be handed a general socket API; if
  the runtime passes sockets through, only the host platform can enforce the
  approved-host policy -- the sandbox no longer structurally guarantees it.
- Filesystem confinement depends on runtime preopen path checks (and their
  historical symlink/traversal bugs) rather than mount
  namespaces/pivot_root. There is no tmpfs size limit for `/tmp` unless you
  emulate it; no `/proc/cpuinfo` unless supplied; no device nodes.
- Process-model losses (even for all-Go apps): no fork/exec, no subprocesses,
  no shelling out to helper binaries, no multi-process daemons, single-threaded
  Go runtime under wasip1 (no true CPU parallelism), no cgo/native libraries.
  Apps that need those would have to be redesigned or run under WASIX, which
  itself has incomplete/maturing implementations.
- Nothing about application-level security changes: authentication, sessions,
  permissions, `X-Sandstorm` header whitelisting, Cap'n Proto 16 MiB message
  limits, TLS, signed `.spk` verification, backups all remain server code and
  are unaffected. The boundaries that move are the app/platform isolation
  layers.

## Bottom line

With all apps rewritten as pure-Go single-process apps and a redesigned
bridge/IPC boundary, grains could run as WASI modules under Wasmtime (or
Wasmer/WASIX), and you would gain stronger memory safety, a much smaller
syscall surface, and portability. You would lose kernel-enforced resource
limits, the mount/net namespace guarantees, and the current process model, and
you would promote the WASM runtime to the trust boundary -- so a pure swap
would sacrifice safety; keeping the wasm runtime inside per-grain processes
with the existing uid/cgroup/namespace/seccomp layers around it would preserve
most of it. Converting the Tempest server itself to run on those runtimes is
not feasible without a substantial rewrite.
