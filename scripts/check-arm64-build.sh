#!/usr/bin/env bash
# Goal: verify both sandbox seccomp filter ABIs and the ARM64 launcher build.
#
# Tempest's sandbox launcher supports x86_64 and arm64/aarch64 Linux. This
# gate:
#   1. assembles the seccomp filter for both architectures and executes the
#      generated BPF program with an interpreter (the filter tests check the
#      AUDIT_ARCH guard and representative allowed/denied syscalls);
#   2. cross-compiles tempest-sandbox-launcher for arm64 on an x86_64 host
#      when aarch64-linux-gnu-gcc is installed (or builds natively on arm64)
#      and checks the resulting ELF machine.
#
# A cross-compile pass is not proof of kernel sandbox behavior: privileged
# sandbox tests still have to run on an ARM64 host (see doc/develop/ci.md).
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

go test ./internal/make -count=1 -v \
    -run 'Test(SandboxFilter|SandboxPolicy|Arm64)'

if [ "$(uname -m)" = "x86_64" ] && ! command -v aarch64-linux-gnu-gcc >/dev/null 2>&1; then
    echo "check-arm64-build: NOTE: aarch64-linux-gnu-gcc is not on PATH, so the ARM64 cross-compile step was skipped (filter generation for both architectures still passed). Install gcc-aarch64-linux-gnu or run on an ARM64 host; see doc/develop/ci.md." >&2
fi
