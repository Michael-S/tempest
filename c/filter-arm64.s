// arm64 (aarch64) seccomp allowlist entry point. The policy lives in
// filter-common.h. arm64 uses the asm-generic syscall table; the wrapper
// header sets the __ARCH_WANT_* options the arm64 kernel enables so the
// numbers match arch/arm64/include/uapi/asm/unistd.h on both native arm64
// builds and host-side cross-generation of the filter.
#include "arm64-syscalls.h"
#include "constants.h"
#include "filter-common.h"

// vim: set ts=4 sw=4 et :
