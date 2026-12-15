
# The seccomp filter in filter.s is an x86_64 syscall allowlist (see
# tempest_arm64_support.md). Fail the build with a clear message on other
# architectures rather than building an unfiltered sandbox or a filter whose
# audit arch and syscall numbers do not match. Override ARCH for tests or
# cross-builds (e.g. make -C c ARCH=aarch64-linux-gnu).
ARCH ?= $(shell $(CC) -dumpmachine 2>/dev/null || echo unknown)
arch := $(firstword $(subst -, ,$(ARCH)))
ifneq ($(arch),x86_64)
ifneq ($(arch),amd64)
$(error Unsupported architecture "$(ARCH)": tempest's sandbox seccomp filter is x86_64 only; port c/filter.s and c/gen-clean-h.c (see tempest_arm64_support.md) before building for another architecture)
endif
endif

build_dir := ../_build
exe := $(build_dir)/tempest-sandbox-launcher
objects := sandbox-launcher.o

all: $(exe)
clean:
	rm -f $(exe) *.o *.d

%.o: %.c
	$(CC) $(CFLAGS) -I $(build_dir) -std=c11 -Wall -Wextra -MMD -c -o $@ $<
$(exe): $(objects)
	$(CC) $(LDFLAGS) -o $@ $(objects)

sandbox-launcher.o: $(build_dir)/bpf_filter.h

$(build_dir)/gen-clean-h: gen-clean-h.o
	$(CC) $(LDFLAGS) -o $@ $<
$(build_dir)/constants.h: $(build_dir)/gen-clean-h
	$(build_dir)/gen-clean-h > $@
$(build_dir)/filter_preproc.s: $(build_dir)/constants.h filter.s
	cpp -I $(build_dir) filter.s -o $@
$(build_dir)/bpf_filter.h: $(build_dir)/filter_preproc.s
	bpf_asm -c < $< > $@

-include *.d

.SUFFIXES:
.PHONY: all clean
