# M17-28 - ARM64 sandbox and architecture-neutral build

Milestone: M17 - Sandstorm parity completion
Plan item: M17.28
Depends on: M6-06
Blocks: nothing
Size: 3-4 days
Status: planned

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
