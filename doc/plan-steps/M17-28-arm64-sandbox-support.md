# M17-28 - ARM64 sandbox and architecture-neutral build

Milestone: M17 - Sandstorm parity completion
Plan item: M17.28
Depends on: M6-06
Blocks: nothing
Size: 3-4 days
Status: implemented

## Context

The sandbox seccomp filter is an x86_64 syscall allowlist (`c/filter.s`,
`c/Makefile` refuses non-x86_64 builds; the README lists ARM64 as a goal).
`c/sandbox-launcher.c` and `c/gen-clean-h.c` are architecture-sensitive.
Tempest targets x86_64 only today. Line numbers are as of commit `9e1fb85`.

## Goal

Tempest builds and enforces the sandbox on aarch64/ARM64 Linux hosts without
silently weakening the seccomp allowlist, with an architecture-specific filter
and build/test evidence for both architectures.

## Requirements

R1. Split the seccomp filter generation by architecture (x86_64 and arm64),
   maintaining equivalent syscall allow/deny behavior and the `AUDIT_ARCH_*`
   check. Remove the "refuse non-x86_64" build error only after both arch
   filters are generated and tested. Keep the little-endian compile-time check.
R2. Audit launcher code for x86_64-specific register/asm assumptions, syscall
   argument handling, and `gen-clean-h` output; add compile-time assertions or
   architecture headers. Ensure BPF assembler (`bpf_asm`) works for the selected
   arch or use a generated filter that is tested on both.
R3. Add build targets/CI check that compile the launcher for arm64 (cross-
   compile if host is x86_64) and run the sandbox unit/privileged tests when an
   ARM64 host is available; otherwise a cross-compile gate and documented
   privileged run. Do not silently skip sandbox enforcement on ARM64.
R4. Update `doc/install.md`, `doc/hardening.md`, `README.md` and package/build
   scripts with supported architectures and prerequisites. Verify cgroup v2,
   disk quota, and TinyGo/Go build paths on ARM64.
R5. Keep existing x86_64 behavior unchanged; add tests/fixtures that assert
   the filter arch check and a representative allowed/denied syscall.

## Design

Use a shared `c/filter-common.h` plus `c/filter-x86_64.s` and
`c/filter-arm64.s` generated/selected by `c/Makefile` from `ARCH`; the
launcher includes the generated BPF header. Add a small Go/C test that builds
the filter for both targets and checks the expected arch token/numbers without
executing a kernel sandbox on the wrong arch. Keep the runtime path identical.

## Steps

1. Extract common filter definitions and add arm64 filter.
2. Fix arch-dependent launcher code and Makefile/build integration.
3. Add cross-compile/privileged test gates and docs.
4. Verify full build/test on host architecture and cross-compile target.

## Tests

- `TestSandboxFilterArchGuard` for both generated targets.
- `TestSandboxFilterAllowsExpectedBaselineSyscalls` (unit/emu fixture).
- `TestSandboxPolicyDeniesExpectedSyscalls` (unit/emu fixture).
- Cross-build target `make ARCH=aarch64-linux-gnu` (documented gate).
- Privileged sandbox tests env-gated and run on ARM64 when available.

## Legacy import parity

No database schema change; no import mapping. Documentation only.

## Definition of done

`make build`; `./scripts/run-tests.sh`; cross-build check; `./scripts/doc-check.sh`.
Do not claim privileged ARM64 execution unless it was actually run on an ARM64
host; a cross-compile pass alone is not proof of kernel sandbox behavior.

## Pitfalls

- A syscall number table copied from x86_64 is a security vulnerability on
  ARM64; generate/verify from architecture headers.
- `AUDIT_ARCH` and syscall arg register conventions differ; test the filter
  itself, not just compilation.
- TinyGo/wasm unrelated paths must remain unaffected.

## Implementation notes

Implemented the ARM64/aarch64 sandbox support without widening the syscall
allowlist. The C build now produces an architecture-matched filter and launcher
for `x86_64` and `aarch64`/`arm64`, and rejects other architectures at parse
time.

- `c/filter-common.h` carries the shared allow/deny policy and offsets; it uses
  `__NR_*` names and guards every legacy syscall that arm64's table lacks with
  `#ifdef __NR_*` (the 33 names listed in `tempest_arm64_support.md` plus
  `renameat`, which arm64 also omits; an unguarded missing name fails
  preprocessing/bpf_asm loudly). `c/filter-x86_64.s` includes `<sys/syscall.h>`;
  `c/filter-arm64.s` includes `c/arm64-syscalls.h`, which sets arm64's
  `__ARCH_WANT_NEW_STAT`/`SET_GET_RLIMIT`/`TIME32_SYSCALLS`/`SYS_CLONE3`
  options and includes the kernel's `asm-generic/unistd.h` (arm64's syscall
  table). The generated x86_64 filter is byte-identical to the pre-step
  `_build/bpf_filter.h`.
- `c/gen-clean-h.c` emits `AUDIT_ARCH_X86_64`, `AUDIT_ARCH_AARCH64`,
  `AUDIT_ARCH_NATIVE` selected by `--arch x86_64|arm64` (default native) and a
  `TEMPEST_FILTER_ARCH_*` token; it rejects unsupported hosts and big-endian
  targets at compile time. `c/Makefile` maps `ARCH` (from `cc -dumpmachine` or
  the `ARCH=`/`CC=` recipe), supports `BUILD_DIR`, compiles the host-run
  `gen-clean-h` with `HOSTCC` even for cross-builds, tracks the selected
  architecture in a stamp so switching `ARCH` regenerates constants/filter, and
  keeps `ARCH=aarch64-linux-gnu` selecting `aarch64-linux-gnu-gcc` when `CC`
  is not overridden. Unsupported architectures still fail with a clear error.
- `c/sandbox-launcher.c` has no assembly or register assumptions; it now has
  compile-time `#error` guards for architecture (x86_64/aarch64 only) and
  byte order, matching gen-clean-h. All directly used syscalls (`pivot_root`,
  `seccomp`, `capset`, `execveat`; `quotactl_fd` already guarded) exist on
  arm64.
- `internal/make/filter_test.go` adds a small classic-BPF interpreter and the
  named tests `TestSandboxFilterArchGuard`,
  `TestSandboxFilterAllowsExpectedBaselineSyscalls` and
  `TestSandboxPolicyDeniesExpectedSyscalls`, which assemble both filters in a
  temp build dir and execute them with literal x86_64/arm64 syscall numbers and
  seccomp_data layouts (no privileges or matching kernel needed). RED was
  proven by mutating `AUDIT_ARCH_NATIVE` to x86_64 in the shared filter and by
  copying x86_64's `write` number into the arm64 table; both failed the named
  tests and were restored byte-for-byte. `TestUnsupportedArchFailsBuild` now
  expects `ARCH=aarch64-linux-gnu` to configure and rejects `riscv64-linux-gnu`.
  `TestArm64SyscallNumbersMatchNativeHeader` compares the arm64 table with
  native `<sys/syscall.h>` when run on arm64.
- `scripts/check-arm64-build.sh` and the root `make cross-check` target are the
  cross-build gate: they run the filter tests for both architectures and
  `TestArm64LauncherCrossCompile` (cross-compiles the launcher when
  `aarch64-linux-gnu-gcc` is on PATH, or builds natively on arm64, and checks
  the ELF machine is `EM_AARCH64`). `make check` includes `cross-check`.
  `scripts/ci-install-tools.sh` now picks amd64/arm64 archives for Go,
  golangci-lint and actionlint and skips the x86_64-only Sandstorm bundle on
  arm64 with an explicit note.

Deviations (numbered):

1. The step's Design named `filter-common.h` plus per-arch `.s` files; the
   shared policy lives in `filter-common.h` and the `.s` files only supply the
   architecture's syscall-number include/definition. `arm64-syscalls.h` is an
   extra wrapper around the kernel UAPI `asm-generic/unistd.h` so an x86_64
   host can generate and test the arm64 filter without a cross libc; the
   native-header comparison test covers real-arm64 agreement.
2. The step named a "unit/emu fixture" for the allow/deny tests; they are
   implemented with a Go BPF interpreter over the assembled instruction array
   instead of a privileged kernel load, so they run in `./scripts/run-tests.sh`
   on any host.
3. No new modern syscalls (`clone3`, `rseq`, `openat2`, etc.) were added:
   R1/R5 require equivalent behavior and unchanged x86_64 semantics; auditing
   and adding them remains a separate security decision.
4. No ARM64 host or `aarch64-linux-gnu-gcc` toolchain is present on this
   development host, so privileged ARM64 sandbox execution was **not** run and
   the launcher cross-compile step was skipped by the gate with an explicit
   note. Filter generation/assembly and policy tests ran for both
   architectures; the cross-compile and privileged runs are documented as
   required on an ARM64 or cross-toolchain host (`doc/develop/ci.md`).
5. Documentation is operator-facing in the code commit (`doc/install.md`,
   `doc/hardening.md`, `doc/develop/ci.md`, `doc/develop/sandbox.md`,
   `README.md`, `doc/roadmap.md`); plan-status updates are in the separate docs
   commit.

No database schema change, so `import.go` and the `M7-05a` parity table are
unchanged.

Verified: `make build`, `go test ./internal/make -count=1`,
`./scripts/check-arm64-build.sh`, `./scripts/doc-check.sh` and
`./scripts/run-tests.sh -count=1` pass. `make cross-check` reports the ARM64
cross-compile skip because `aarch64-linux-gnu-gcc` is absent; both filter ABIs
were assembled and tested. Privileged ARM64 kernel behavior remains unverified
on this host.
