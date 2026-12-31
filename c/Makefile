# The seccomp filter is a per-architecture syscall allowlist: the policy lives
# in filter-common.h, assembled once for x86_64 (filter-x86_64.s, numbers from
# <sys/syscall.h>) and once for arm64/aarch64 (filter-arm64.s, numbers from
# the asm-generic syscall table arm64 uses). Fail the build with a clear
# message on any other architecture rather than building an unfiltered sandbox
# or a filter whose audit arch and syscall numbers do not match.
#
# ARCH defaults to the compiler's target triple. For a cross-build pass
# e.g. `make -C c ARCH=aarch64-linux-gnu` (uses aarch64-linux-gnu-gcc when CC
# is not overridden) or set CC explicitly. gen-clean-h always runs on the
# build host; gen-clean-h.o is compiled with HOSTCC.
HOSTCC ?= cc
ARCH ?= $(shell $(HOSTCC) -dumpmachine 2>/dev/null || echo unknown)
arch := $(firstword $(subst -, ,$(ARCH)))
ifeq ($(arch),amd64)
arch := x86_64
endif
ifeq ($(arch),arm64)
arch := aarch64
endif

supported := x86_64 aarch64
ifeq ($(filter $(arch),$(supported)),)
$(error Unsupported architecture "$(ARCH)": tempest's sandbox supports x86_64 and aarch64/arm64; add a filter and syscall table for other architectures before building for them)
endif

ifeq ($(arch),aarch64)
filter_arch := arm64
else
filter_arch := x86_64
endif

host_machine := $(shell $(HOSTCC) -dumpmachine 2>/dev/null || echo unknown)
ifeq ($(origin CC),default)
ifneq ($(ARCH),$(host_machine))
CC := $(ARCH)-gcc
endif
endif

BUILD_DIR ?= ../_build
build_dir := $(BUILD_DIR)
exe := $(build_dir)/tempest-sandbox-launcher
objects := sandbox-launcher.o
filter_src := filter-$(filter_arch).s
arch_stamp := $(build_dir)/filter_arch.stamp

all: $(exe)
filter: $(build_dir)/bpf_filter.h

clean:
	rm -f $(exe) *.o *.d
	rm -f $(build_dir)/bpf_filter*.h $(build_dir)/filter_preproc.s \
		$(build_dir)/constants*.h $(build_dir)/filter_arch.stamp \
		$(build_dir)/gen-clean-h

$(build_dir):
	mkdir -p $(build_dir)

# Track the selected architecture so switching ARCH with the same build_dir
# regenerates constants.h and the filter instead of reusing the other ABI.
.PHONY: FORCE
$(arch_stamp): FORCE | $(build_dir)
	@printf '%s\n' "$(filter_arch)" | cmp -s - $@ || printf '%s\n' "$(filter_arch)" > $@

%.o: %.c | $(build_dir)
	$(CC) $(CFLAGS) -I $(build_dir) -std=c11 -Wall -Wextra -MMD -c -o $@ $<

# gen-clean-h is a build-time helper executed on the host, even cross-builds.
gen-clean-h.o: gen-clean-h.c | $(build_dir)
	$(HOSTCC) $(CFLAGS) -std=c11 -Wall -Wextra -MMD -c -o $@ $<

$(exe): $(objects)
	$(CC) $(LDFLAGS) -o $@ $(objects)

sandbox-launcher.o: $(build_dir)/bpf_filter.h

$(build_dir)/gen-clean-h: gen-clean-h.o | $(build_dir)
	$(HOSTCC) $(LDFLAGS) -o $@ $<

$(build_dir)/constants.h: $(build_dir)/gen-clean-h $(arch_stamp)
	$(build_dir)/gen-clean-h --arch $(filter_arch) > $@

$(build_dir)/filter_preproc.s: $(build_dir)/constants.h $(filter_src) \
		filter-common.h arm64-syscalls.h $(arch_stamp)
	cpp -I $(build_dir) $(filter_src) -o $@

$(build_dir)/bpf_filter.h: $(build_dir)/filter_preproc.s
	bpf_asm -c < $< > $@

-include *.d

.SUFFIXES:
.PHONY: all clean filter
