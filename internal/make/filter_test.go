package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// The sandbox seccomp filter is an allowlist whose audit arch and syscall
// numbers depend on the target architecture. These tests assemble the filter
// for both supported architectures on the build host and execute the resulting
// BPF program with a small interpreter, so the allow/deny policy and the
// architecture guard are checked without privileges or a matching kernel.
const (
	filterArchX86_64 = "x86_64-linux-gnu"
	filterArchArm64  = "aarch64-linux-gnu"

	auditArchX86_64  = 0xc000003e
	auditArchAArch64 = 0xc00000b7

	seccompRetAllow   = 0x7fff0000
	seccompRetErrno   = 0x00050000
	errnoENOSYS       = 38
	errnoEPERM        = 1
	errnoEACCES       = 13
	errnoEINVAL       = 22
	errnoENOTTY       = 25
	errnoEOPNOTSUPP   = 95
	errnoEAFNOSUPPORT = 97
)

type bpfInsn struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

var bpfLineRE = regexp.MustCompile(`^\{\s*0x([0-9a-fA-F]+),\s*([0-9]+),\s*([0-9]+),\s*(0x[0-9a-fA-F]+|[0-9]+)\s*\},`)

func parseBPFHeader(t *testing.T, src string) []bpfInsn {
	t.Helper()
	var insns []bpfInsn
	for i, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m := bpfLineRE.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("bpf_filter.h line %d is not a sock_filter initializer: %q", i+1, line)
		}
		code, err := strconv.ParseUint(m[1], 16, 16)
		if err != nil {
			t.Fatalf("line %d code: %v", i+1, err)
		}
		jt, err := strconv.ParseUint(m[2], 10, 8)
		if err != nil {
			t.Fatalf("line %d jt: %v", i+1, err)
		}
		jf, err := strconv.ParseUint(m[3], 10, 8)
		if err != nil {
			t.Fatalf("line %d jf: %v", i+1, err)
		}
		var k uint64
		if strings.HasPrefix(m[4], "0x") {
			k, err = strconv.ParseUint(m[4][2:], 16, 32)
		} else {
			k, err = strconv.ParseUint(m[4], 10, 32)
		}
		if err != nil {
			t.Fatalf("line %d k: %v", i+1, err)
		}
		insns = append(insns, bpfInsn{code: uint16(code), jt: uint8(jt), jf: uint8(jf), k: uint32(k)})
	}
	if len(insns) == 0 {
		t.Fatal("generated filter is empty")
	}
	return insns
}

// generateSandboxFilter runs c/Makefile's filter target for one architecture
// in a throwaway build directory and returns the parsed instructions and the
// generated constants header.
func generateSandboxFilter(t *testing.T, arch string) ([]bpfInsn, string) {
	t.Helper()
	for _, tool := range []string{"make", "cpp", "bpf_asm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH; building the sandbox seccomp filter needs it (see doc/install.md)", tool)
		}
	}
	cDir := filepath.Join(repoRoot(t), "c")
	dir := t.TempDir()
	cmd := exec.Command("make", "-C", cDir, "BUILD_DIR="+dir, "ARCH="+arch, "filter")
	cmd.Env = append(os.Environ(), "HOSTCC=cc")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generating the %s filter failed: %v\n%s", arch, err, out)
	}
	filterSrc, err := os.ReadFile(filepath.Join(dir, "bpf_filter.h"))
	if err != nil {
		t.Fatal(err)
	}
	consts, err := os.ReadFile(filepath.Join(dir, "constants.h"))
	if err != nil {
		t.Fatal(err)
	}
	return parseBPFHeader(t, string(filterSrc)), string(consts)
}

// seccompData lays out struct seccomp_data (little-endian, as the filter
// assumes): nr, arch, instruction_pointer, args[6].
func seccompData(nr, arch uint32, args [6]uint64) []byte {
	buf := make([]byte, 64)
	binary.LittleEndian.PutUint32(buf[0:4], nr)
	binary.LittleEndian.PutUint32(buf[4:8], arch)
	for i, arg := range args {
		binary.LittleEndian.PutUint64(buf[16+i*8:24+i*8], arg)
	}
	return buf
}

// runBPF executes the subset of classic BPF that bpf_asm emits for c/filter:
// LD W ABS, JEQ K, JA, OR K, AND K and RET K.
func runBPF(t *testing.T, insns []bpfInsn, data []byte) uint32 {
	t.Helper()
	var a uint32
	for pc := 0; pc < len(insns); {
		in := insns[pc]
		switch in.code {
		case 0x20: // BPF_LD | BPF_W | BPF_ABS
			off := int(in.k)
			if off < 0 || off+4 > len(data) {
				t.Fatalf("filter loaded out-of-range seccomp_data offset %d", off)
			}
			a = binary.LittleEndian.Uint32(data[off : off+4])
			pc++
		case 0x15: // BPF_JMP | BPF_JEQ | BPF_K
			pc++
			if a == in.k {
				pc += int(in.jt)
			} else {
				pc += int(in.jf)
			}
		case 0x05: // BPF_JMP | BPF_JA
			pc += 1 + int(in.k)
		case 0x44: // BPF_ALU | BPF_OR | BPF_K
			a |= in.k
			pc++
		case 0x54: // BPF_ALU | BPF_AND | BPF_K
			a &= in.k
			pc++
		case 0x06: // BPF_RET | BPF_K
			return in.k
		default:
			t.Fatalf("unsupported BPF opcode 0x%x at instruction %d", in.code, pc)
		}
		if pc < 0 || pc > len(insns) {
			t.Fatalf("filter jumped outside its program (pc=%d, len=%d)", pc, len(insns))
		}
	}
	t.Fatal("filter ran off the end without returning a seccomp action")
	return 0
}

func retErrno(errno uint32) uint32 { return seccompRetErrno | errno }

// TestSandboxFilterArchGuard checks the AUDIT_ARCH_* check and that each
// generated filter only allows its own architecture's ABI.
func TestSandboxFilterArchGuard(t *testing.T) {
	cases := []struct {
		name       string
		arch       string
		auditArch  uint32
		otherArch  uint32
		syscallNum uint32
		archDefine string
	}{
		{"x86_64", filterArchX86_64, auditArchX86_64, auditArchAArch64, 1, "TEMPEST_FILTER_ARCH_X86_64"},
		{"arm64", filterArchArm64, auditArchAArch64, auditArchX86_64, 64, "TEMPEST_FILTER_ARCH_ARM64"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			insns, consts := generateSandboxFilter(t, tc.arch)
			wantConst := fmt.Sprintf("#define AUDIT_ARCH_NATIVE 0x%x", tc.auditArch)
			if !strings.Contains(consts, wantConst) {
				t.Errorf("constants.h does not contain %q:\n%s", wantConst, consts)
			}
			if !strings.Contains(consts, "#define "+tc.archDefine+" 1") {
				t.Errorf("constants.h does not define %s", tc.archDefine)
			}

			// The program starts by loading seccomp_data.arch (offset 4) and
			// branching to ENOSYS on a mismatch.
			if len(insns) < 2 || insns[0].code != 0x20 || insns[0].k != 4 {
				t.Fatalf("first instruction is not an arch load: %+v", insns[0])
			}
			if insns[1].code != 0x15 || insns[1].k != tc.auditArch {
				t.Fatalf("second instruction is not an AUDIT_ARCH check for 0x%x: %+v", tc.auditArch, insns[1])
			}

			var args [6]uint64
			if got := runBPF(t, insns, seccompData(tc.syscallNum, tc.auditArch, args)); got != seccompRetAllow {
				t.Errorf("native arch syscall %d returned 0x%x, want ALLOW", tc.syscallNum, got)
			}
			if got := runBPF(t, insns, seccompData(tc.syscallNum, tc.otherArch, args)); got != retErrno(errnoENOSYS) {
				t.Errorf("foreign arch syscall %d returned 0x%x, want ENOSYS", tc.syscallNum, got)
			}
		})
	}
}

// TestSandboxFilterAllowsExpectedBaselineSyscalls runs representative allowed
// syscalls (with the arguments the filter inspects) through both filters using
// literal, architecture-correct syscall numbers. The numbers are the arm64 and
// x86_64 values from their kernel UAPI tables, so a copied x86_64 table fails
// this test on arm64.
func TestSandboxFilterAllowsExpectedBaselineSyscalls(t *testing.T) {
	allowed := []struct {
		name     string
		x86, arm uint32
		args     [6]uint64
	}{
		{"read", 0, 63, [6]uint64{}},
		{"write", 1, 64, [6]uint64{}},
		{"openat", 257, 56, [6]uint64{}},
		{"newfstatat", 262, 79, [6]uint64{}},
		{"mmap", 9, 222, [6]uint64{}},
		{"exit_group", 231, 94, [6]uint64{}},
		{"getrandom", 318, 278, [6]uint64{}},
		{"futex", 202, 98, [6]uint64{}},
		{"clone", 56, 220, [6]uint64{}}, // no flags: subset of ALLOWED_CLONE_FLAGS
		{"ioctl_fionbio", 16, 29, [6]uint64{3, 0x5421, 0}},
		// AF_UNIX, SOCK_STREAM with SOCK_NONBLOCK|SOCK_CLOEXEC, protocol 0.
		{"socket_unix_stream", 41, 198, [6]uint64{1, 0x80801, 0}},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			for _, arch := range []string{filterArchX86_64, filterArchArm64} {
				insns, _ := generateSandboxFilter(t, arch)
				nr, audit := tc.x86, uint32(auditArchX86_64)
				if arch == filterArchArm64 {
					nr, audit = tc.arm, auditArchAArch64
				}
				if got := runBPF(t, insns, seccompData(nr, audit, tc.args)); got != seccompRetAllow {
					t.Errorf("%s: syscall %s (%d) returned 0x%x, want ALLOW", arch, tc.name, nr, got)
				}
			}
		})
	}

	// x86_64's legacy open() stays allowed there and is not invented on arm64
	// (nr 2 is io_setup there); arm64's write(64) is not allowed by x86_64
	// (nr 64 is semget there).
	x86, _ := generateSandboxFilter(t, filterArchX86_64)
	arm, _ := generateSandboxFilter(t, filterArchArm64)
	if got := runBPF(t, x86, seccompData(2, auditArchX86_64, [6]uint64{})); got != seccompRetAllow {
		t.Errorf("x86_64 open(2) returned 0x%x, want ALLOW", got)
	}
	if got := runBPF(t, arm, seccompData(2, auditArchAArch64, [6]uint64{})); got != retErrno(errnoENOSYS) {
		t.Errorf("arm64 nr 2 (io_setup, not allowed) returned 0x%x, want ENOSYS", got)
	}
	if got := runBPF(t, x86, seccompData(64, auditArchX86_64, [6]uint64{})); got != retErrno(errnoENOSYS) {
		t.Errorf("x86_64 nr 64 (semget, not allowed) returned 0x%x, want ENOSYS", got)
	}
}

// TestSandboxPolicyDeniesExpectedSyscalls checks the filter's deny branches
// and specific errno values for both architectures.
func TestSandboxPolicyDeniesExpectedSyscalls(t *testing.T) {
	denied := []struct {
		name     string
		x86, arm uint32
		args     [6]uint64
		want     uint32
	}{
		{"unknown_syscall", 9999, 9999, [6]uint64{}, retErrno(errnoENOSYS)},
		{"mount", 165, 40, [6]uint64{}, retErrno(errnoEPERM)},
		{"chroot", 161, 51, [6]uint64{}, retErrno(errnoEPERM)},
		{"ptrace", 101, 117, [6]uint64{}, retErrno(errnoEPERM)},
		{"getxattr", 191, 8, [6]uint64{}, retErrno(errnoEOPNOTSUPP)},
		{"setxattr", 188, 5, [6]uint64{}, retErrno(errnoEOPNOTSUPP)},
		// clone with CLONE_NEWUSER must stay refused.
		{"clone_newuser", 56, 220, [6]uint64{0x10000000}, retErrno(errnoEPERM)},
		// socket(AF_NETLINK, ...) is outside the allowed families.
		{"socket_netlink", 41, 198, [6]uint64{16, 1, 0}, retErrno(errnoEAFNOSUPPORT)},
		// socket(AF_INET, SOCK_RAW, 0) is outside the allowed types.
		{"socket_raw", 41, 198, [6]uint64{2, 3, 0}, retErrno(errnoEACCES)},
		// Unknown ioctl request falls back to ENOTTY; a non-zero high word
		// of the request argument is EINVAL.
		{"ioctl_unknown", 16, 29, [6]uint64{3, 0xdeadbeef, 0}, retErrno(errnoENOTTY)},
		{"ioctl_high_word", 16, 29, [6]uint64{3, 1<<32 | 0x5421, 0}, retErrno(errnoEINVAL)},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			for _, arch := range []string{filterArchX86_64, filterArchArm64} {
				insns, _ := generateSandboxFilter(t, arch)
				nr, audit := tc.x86, uint32(auditArchX86_64)
				if arch == filterArchArm64 {
					nr, audit = tc.arm, auditArchAArch64
				}
				if got := runBPF(t, insns, seccompData(nr, audit, tc.args)); got != tc.want {
					t.Errorf("%s: syscall %s (%d) returned 0x%x, want 0x%x", arch, tc.name, nr, got, tc.want)
				}
			}
		})
	}
}

// TestArm64SyscallNumbersMatchNativeHeader verifies on an arm64 host that the
// asm-generic table used to cross-generate filter-arm64.s agrees with the
// native <sys/syscall.h> for the syscalls the filter references.
func TestArm64SyscallNumbersMatchNativeHeader(t *testing.T) {
	if runtime.GOARCH != "arm64" {
		t.Skip("native arm64 host required to compare arm64-syscalls.h with <sys/syscall.h>")
	}
	names := []string{
		"read", "write", "openat", "newfstatat", "mmap", "socket", "clone",
		"ioctl", "exit_group", "getrandom", "futex", "mount", "chroot",
		"ptrace", "getxattr", "setxattr", "execveat", "seccomp",
	}
	if _, err := exec.LookPath("cpp"); err != nil {
		t.Skip("cpp is not on PATH")
	}
	cHeader := filepath.Join(repoRoot(t), "c", "arm64-syscalls.h")
	cpp := func(src string) string {
		cmd := exec.Command("cpp", "-P", "-I", filepath.Dir(cHeader), "-")
		cmd.Stdin = strings.NewReader(src)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cpp failed: %v\n%s", err, out)
		}
		return string(out)
	}
	native := cpp("#include <sys/syscall.h>\n" +
		strings.Join(prefixLines(names, "SYS_"), "\n") + "\n")
	generic := cpp(fmt.Sprintf("#include %q\n", cHeader) +
		strings.Join(prefixLines(names, "__NR_"), "\n") + "\n")
	if strings.Join(strings.Fields(native), " ") != strings.Join(strings.Fields(generic), " ") {
		t.Fatalf("arm64-syscalls.h disagrees with native <sys/syscall.h>\nnative:\n%s\ngeneric:\n%s", native, generic)
	}
}

func prefixLines(names []string, prefix string) []string {
	lines := make([]string, len(names))
	for i, name := range names {
		lines[i] = "TEMPEST_VALUE " + name + " " + prefix + name
	}
	return lines
}

// TestArm64LauncherCrossCompile is the cross-compile gate: on x86_64 it
// compiles the C launcher for arm64 with the cross toolchain (when installed)
// and checks the ELF machine; on an arm64 host it performs the native build.
func TestArm64LauncherCrossCompile(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not on PATH")
	}
	cDir := filepath.Join(repoRoot(t), "c")
	cc := "aarch64-linux-gnu-gcc"
	if runtime.GOARCH == "arm64" {
		cc = "cc"
	} else if _, err := exec.LookPath(cc); err != nil {
		t.Skip("aarch64-linux-gnu-gcc is not on PATH; install gcc-aarch64-linux-gnu to run the ARM64 cross-compile gate (see doc/develop/ci.md)")
	}
	dir := t.TempDir()
	cmd := exec.Command("make", "-C", cDir,
		"BUILD_DIR="+dir,
		"ARCH=aarch64-linux-gnu",
		"CC="+cc,
		"HOSTCC=cc",
		"all",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ARM64 launcher build failed: %v\n%s", err, out)
	}
	launcher, err := os.ReadFile(filepath.Join(dir, "tempest-sandbox-launcher"))
	if err != nil {
		t.Fatal(err)
	}
	if len(launcher) < 20 || string(launcher[:4]) != "\x7fELF" {
		t.Fatal("built launcher is not an ELF file")
	}
	if launcher[5] != 1 {
		t.Fatal("built launcher is not little-endian")
	}
	if machine := binary.LittleEndian.Uint16(launcher[18:20]); machine != 183 {
		t.Fatalf("built launcher ELF machine = %d, want 183 (EM_AARCH64)", machine)
	}
}
