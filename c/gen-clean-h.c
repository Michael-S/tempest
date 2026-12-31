// This program prints out a "clean" header for use in bpf assembly, defining
// constants we need from various system headers. `bpf_asm` will choke on the
// originals, for two reasons:
//
// 1. They contain C code
// 2. The #defines use expressions, which `bpf_asm` doesn't understand.
//
// Luckily, we *don't* need to do this for <sys/syscall.h>, since it has
// neither of the above problems.

#define _GNU_SOURCE
// For various constants:
#include <string.h>
#include <linux/audit.h>
#include <linux/fiemap.h>
#include <linux/fs.h>
#include <linux/sched.h>
#include <linux/seccomp.h>
#include <sys/socket.h>
#include <sys/ioctl.h>
#include <netinet/in.h>
#include <netinet/tcp.h>

// The BPF offsets in the filter assume the little-endian layout of struct
// seccomp_data. That holds for x86_64 and standard (little-endian) aarch64;
// fail loudly on big-endian targets instead of silently reading the wrong
// fields (see doc/hardening.md).
#if defined(__BYTE_ORDER__) && defined(__ORDER_LITTLE_ENDIAN__) && \
    __BYTE_ORDER__ != __ORDER_LITTLE_ENDIAN__
#error "the seccomp filter assumes a little-endian architecture"
#endif

// gen-clean-h runs on the build host and may be asked to emit the constants
// for the other supported filter architecture (cross-builds: `--arch=arm64`
// on an x86_64 host). The host itself must still be one of the two supported
// sandbox architectures.
#if !defined(__x86_64__) && !defined(__aarch64__)
#error "unsupported build host architecture; supported: x86_64, aarch64"
#endif

// error code constants:
#include <errno.h>

// printf:
#include <stdio.h>
#include <stdlib.h>

// size_t:
#include <stddef.h>

// The kernel defines this constant, but it isn't exposed in
// the headers. It is needed to mask off things that can
// be OR'd in with socket()'s type argument.
#define SOCK_TYPE_MASK 0x0f

#define LO(x) ((unsigned int)(x))
#define HI(x) ((unsigned int)(((unsigned long long)(x)) >> 32))

// Print out a #define for a constant with the name `sym`, with
// the correct value but no operators.
#define DEF(sym) \
  do { \
    _Static_assert(HI(sym) == 0, #sym " is not 32 bits"); \
    printf("#define %s 0x%x\n", #sym, LO(sym)); \
  } while(0)

// to return specific errno values, we need to do
// ret (SECCOMP_RET_ERRNO | value), but we can't put expressions
// in macros to be used in bpf asm. Instead, we generate RET_value
// constants for each value we need.
#define DEF_ERET(sym) \
  printf("#define RET_%s 0x%x\n", #sym, SECCOMP_RET_ERRNO | sym)

// Permitted flags passed to clone(). This is most things that
// unprvileged processes can use, but with a few omissions, most
// notably CLONE_NEWUSER.
#define ALLOWED_CLONE_FLAGS \
  ( CSIGNAL \
  | CLONE_CHILD_CLEARTID \
  | CLONE_CHILD_SETTID \
  | CLONE_SIGHAND \
  | CLONE_FILES \
  | CLONE_FS \
  | CLONE_IO \
  | CLONE_PARENT \
  | CLONE_PARENT_SETTID \
  | CLONE_SETTLS \
  | CLONE_SYSVSEM \
  | CLONE_THREAD \
  | CLONE_VFORK \
  | CLONE_VM \
  )

// Select the architecture whose seccomp ABI the generated header describes.
// Normally it is the native host architecture; `--arch <name>` lets a host
// build generate constants for the other supported architecture (used by
// cross-builds and by the filter tests, which assemble both filters on one
// host). See c/filter-x86_64.s and c/filter-arm64.s.
enum filter_arch { FILTER_ARCH_X86_64, FILTER_ARCH_ARM64 };

static enum filter_arch parse_arch(const char *arg) {
  if (strcmp(arg, "x86_64") == 0 || strcmp(arg, "amd64") == 0)
    return FILTER_ARCH_X86_64;
  if (strcmp(arg, "arm64") == 0 || strcmp(arg, "aarch64") == 0)
    return FILTER_ARCH_ARM64;
  fprintf(stderr, "gen-clean-h: unsupported architecture \"%s\" "
                  "(supported: x86_64, arm64)\n", arg);
  exit(2);
}

int main(int argc, char **argv) {
  enum filter_arch arch;
#if defined(__aarch64__)
  arch = FILTER_ARCH_ARM64;
#else
  arch = FILTER_ARCH_X86_64;
#endif
  if (argc == 3 && strcmp(argv[1], "--arch") == 0) {
    arch = parse_arch(argv[2]);
  } else if (argc == 2 && strncmp(argv[1], "--arch=", 7) == 0) {
    arch = parse_arch(argv[1] + 7);
  } else if (argc != 1) {
    fprintf(stderr, "usage: gen-clean-h [--arch x86_64|arm64]\n");
    return 2;
  }

  // constants from linux/audit.h -- architecture constants
  DEF(AUDIT_ARCH_I386);
  DEF(AUDIT_ARCH_X86_64);
  DEF(AUDIT_ARCH_AARCH64);

  // The architecture token the filter checks against seccomp_data.arch.
  if (arch == FILTER_ARCH_ARM64) {
    printf("#define AUDIT_ARCH_NATIVE 0x%x\n", AUDIT_ARCH_AARCH64);
    printf("#define TEMPEST_FILTER_ARCH_ARM64 1\n");
  } else {
    printf("#define AUDIT_ARCH_NATIVE 0x%x\n", AUDIT_ARCH_X86_64);
    printf("#define TEMPEST_FILTER_ARCH_X86_64 1\n");
  }

  // constants from linux/seccomp.h -- seccomp return values
  DEF(SECCOMP_RET_ALLOW);
  DEF(SECCOMP_RET_ERRNO);
  DEF(SECCOMP_RET_KILL);
  DEF(SECCOMP_RET_TRACE);
  DEF(SECCOMP_RET_TRAP);

  // constants from sys/socket.h -- arguments to socket syscall
  DEF(AF_INET);
  DEF(AF_INET6);
  DEF(AF_UNIX);
  DEF(SOCK_DGRAM);
  DEF(SOCK_STREAM);
  DEF(IPPROTO_TCP);
  DEF(IPPROTO_UDP);

  DEF(SOCK_TYPE_MASK);

  // ioctls
  DEF(FICLONE);
  DEF(FICLONERANGE);
  DEF(FIDEDUPERANGE);
  DEF(FIFREEZE);
  DEF(FIOASYNC);
  DEF(FIOCLEX);
  DEF(FIONBIO);
  DEF(FIONCLEX);
  DEF(FIONREAD);
  DEF(FIOQSIZE);
  DEF(FITHAW);
  DEF(FS_IOC_FIEMAP);

  // getsockopt/setsockopt args
  DEF(SOL_SOCKET);
  DEF(SO_ACCEPTCONN);
  DEF(SO_DOMAIN);
  DEF(SO_ERROR);
  DEF(SO_PROTOCOL);
  DEF(SO_TYPE);
  DEF(SO_BROADCAST);
  DEF(SO_KEEPALIVE);
  DEF(SO_LINGER);
  DEF(SO_OOBINLINE);
  DEF(SO_REUSEADDR);
  DEF(SO_SNDBUF);
  DEF(SO_RCVBUF);
  DEF(SO_RCVTIMEO);
  DEF(SO_SNDTIMEO);
  DEF(SO_RCVLOWAT);
  DEF(IPPROTO_TCP);
  DEF(TCP_CORK);
  DEF(TCP_NODELAY);
  DEF(IPPROTO_IPV6);
  DEF(IPV6_V6ONLY);

  DEF(ALLOWED_CLONE_FLAGS);

  // errno return values; RET_value == (SECCOMP_RET_ERRNO | value).
  DEF_ERET(EACCES);
  DEF_ERET(EAFNOSUPPORT);
  DEF_ERET(EPROTONOSUPPORT);
  DEF_ERET(EINVAL);
  DEF_ERET(ENOPROTOOPT);
  DEF_ERET(ENOSYS);
  DEF_ERET(ENOTSUP);
  DEF_ERET(EOPNOTSUPP);
  DEF_ERET(ENOTTY);
  DEF_ERET(EPERM);

  return 0;
}

// vim: set ts=2 sw=2 et :
