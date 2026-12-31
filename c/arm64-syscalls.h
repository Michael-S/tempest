// arm64 syscall numbers from the kernel's asm-generic table.
//
// arm64's arch/arm64/include/uapi/asm/unistd.h selects the same options
// before including <asm-generic/unistd.h>; defining them here keeps the
// numbers identical when an x86_64 build host preprocesses filter-arm64.s
// (for cross-builds and the filter tests). <asm-generic/unistd.h> is part of
// the kernel UAPI headers on every Linux architecture, so this header has no
// dependency on a cross libc.
#ifndef TEMPEST_ARM64_SYSCALLS_H
#define TEMPEST_ARM64_SYSCALLS_H

#define __ARCH_WANT_NEW_STAT
#define __ARCH_WANT_SET_GET_RLIMIT
#define __ARCH_WANT_TIME32_SYSCALLS
#define __ARCH_WANT_SYS_CLONE3

#include <asm-generic/unistd.h>

#endif
