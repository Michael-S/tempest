package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestLdflagsForTempest: `tempest` always carries the build date and carries
// the pinned release key / manifest URL only when the build-time env vars are
// set; other executables get no ldflags (M5-05a R1, R3).
func TestLdflagsForTempest(t *testing.T) {
	now := time.Date(2026, 12, 14, 21, 30, 0, 0, time.UTC)
	t.Setenv("TEMPEST_BUILD_RELEASE_KEY", "")
	t.Setenv("TEMPEST_BUILD_MANIFEST_URL", "")

	got := ldflagsFor("tempest", now)
	want := []string{"-ldflags", "-X main.buildDate=2026-12-14T21:30:00Z"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ldflagsFor(tempest) = %q, want %q", got, want)
	}

	t.Setenv("TEMPEST_BUILD_RELEASE_KEY", "00112233")
	t.Setenv("TEMPEST_BUILD_MANIFEST_URL", "https://releases.example.test/{channel}.json")
	got = ldflagsFor("tempest", now)
	want = []string{"-ldflags", "-X main.buildDate=2026-12-14T21:30:00Z" +
		" -X zenhack.net/go/tempest/internal/server/update.pinnedReleaseKey=00112233" +
		" -X zenhack.net/go/tempest/internal/server/update.pinnedManifestURL=https://releases.example.test/{channel}.json"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ldflagsFor(tempest) with env = %q, want %q", got, want)
	}

	if got := ldflagsFor("test-app", now); got != nil {
		t.Errorf("ldflagsFor(test-app) = %q, want nil", got)
	}

	// The go command rejects build flags that appear after the package path,
	// so goBuildArgs must place -ldflags before ./cmd/tempest.
	got = goBuildArgs("tempest", now)
	want = []string{"build", "-v", "-o", "_build/tempest",
		"-ldflags", "-X main.buildDate=2026-12-14T21:30:00Z" +
			" -X zenhack.net/go/tempest/internal/server/update.pinnedReleaseKey=00112233" +
			" -X zenhack.net/go/tempest/internal/server/update.pinnedManifestURL=https://releases.example.test/{channel}.json",
		"./cmd/tempest"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("goBuildArgs(tempest) = %q, want %q", got, want)
	}
}

func TestSpkPackArgsWithoutInclude(t *testing.T) {
	got := spkPackArgs("", "./sandstorm-keyring", "../../_build/test-app.spk")
	want := []string{
		"pack",
		"--keyring", "./sandstorm-keyring",
		"../../_build/test-app.spk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spkPackArgs() = %q, want %q", got, want)
	}
}

func TestSpkPackArgsWithInclude(t *testing.T) {
	got := spkPackArgs("/opt/sandstorm/usr/include", "keyring", "out.spk")
	want := []string{
		"pack",
		"-I", "/opt/sandstorm/usr/include",
		"--keyring", "keyring",
		"out.spk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spkPackArgs() = %q, want %q", got, want)
	}
}

// TestTestAppSpkArgsReadsIncludeEnv proves the SANDSTORM_INCLUDE environment
// variable is wired through to the spk invocation, not just accepted by the
// helper.
func TestTestAppSpkArgsReadsIncludeEnv(t *testing.T) {
	t.Setenv("SANDSTORM_INCLUDE", "/sandstorm/src/bundle/usr/include")

	got := testAppSpkArgs()
	want := []string{
		"pack",
		"-I", "/sandstorm/src/bundle/usr/include",
		"--keyring", "./sandstorm-keyring",
		"../../_build/test-app.spk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("testAppSpkArgs() = %q, want %q", got, want)
	}
}

func TestTestAppV2SpkArgsReadsIncludeEnv(t *testing.T) {
	t.Setenv("SANDSTORM_INCLUDE", "/sandstorm/src/bundle/usr/include")

	got := testAppV2SpkArgs()
	want := []string{
		"pack",
		"-I", "/sandstorm/src/bundle/usr/include",
		"--keyring", "./sandstorm-keyring",
		"../../_build/test-app-v2.spk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("testAppV2SpkArgs() = %q, want %q", got, want)
	}
}

func TestRewritePkgDefAppVersion(t *testing.T) {
	in := []byte("manifest = (\n  appVersion = 0,  # Increment this for every release.\n)\n")
	got, err := rewritePkgDefAppVersion(in, 1)
	if err != nil {
		t.Fatalf("rewritePkgDefAppVersion: %v", err)
	}
	want := "manifest = (\n  appVersion = 1,  # Increment this for every release.\n)\n"
	if string(got) != want {
		t.Fatalf("rewritePkgDefAppVersion() = %q, want %q", got, want)
	}
	if _, err := rewritePkgDefAppVersion([]byte("no version here"), 1); err == nil {
		t.Fatal("rewritePkgDefAppVersion accepted a pkgdef with no appVersion field")
	}
	if _, err := rewritePkgDefAppVersion([]byte("appVersion = 0, appVersion = 0,"), 1); err == nil {
		t.Fatal("rewritePkgDefAppVersion accepted an ambiguous pkgdef")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// TestUnsupportedArchFailsBuild covers M6-06 R4 and M17-28 R1: the sandbox
// launcher supports x86_64 and arm64/aarch64, and c/Makefile must refuse any
// other architecture with a clear message instead of producing a sandbox
// whose filter does not match the kernel ABI.
func TestUnsupportedArchFailsBuild(t *testing.T) {
	cDir := filepath.Join(repoRoot(t), "c")

	// The native tree and the ARM64 target both configure (M17-28).
	for _, args := range [][]string{
		{"-C", cDir, "-n"},
		{"-C", cDir, "ARCH=aarch64-linux-gnu", "-n"},
	} {
		cmd := exec.Command("make", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("make %v failed: %v\n%s", args, err, out)
		}
	}

	// A target with no filter/syscall table fails at parse time.
	cmd := exec.Command("make", "-C", cDir, "ARCH=riscv64-linux-gnu", "-n")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("make with ARCH=riscv64-linux-gnu succeeded, want a build refusal:\n%s", out)
	}
	if !strings.Contains(string(out), "Unsupported architecture") ||
		!strings.Contains(string(out), "x86_64 and aarch64/arm64") {
		t.Fatalf("refusal does not explain the supported architectures:\n%s", out)
	}
}

// TestNoBareFixmes covers M6-06 R1's check: scripts/check-fixmes.sh accepts
// the real tree, rejects an unlisted marker in a temp tree, and accepts it
// once the path is allowlisted and documented in doc/hardening.md.
func TestNoBareFixmes(t *testing.T) {
	root := repoRoot(t)
	script := filepath.Join(root, "scripts", "check-fixmes.sh")

	cmd := exec.Command("bash", script, root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("check-fixmes.sh on the repo failed: %v\n%s", err, out)
	}

	dir := t.TempDir()
	for _, sub := range []string{"scripts", "doc", "pkg"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	allowlist := filepath.Join(dir, "scripts", "fixme-allowlist.txt")
	hardening := filepath.Join(dir, "doc", "hardening.md")
	if err := os.WriteFile(allowlist, []byte("# empty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hardening, []byte("# Hardening\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := "FIX" + "ME"
	if err := os.WriteFile(filepath.Join(dir, "pkg", "x.go"),
		[]byte("package pkg\n\n// "+marker+": injected for the check test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd = exec.Command("bash", script, dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("check-fixmes.sh accepted an unlisted marker:\n%s", out)
	}
	if !strings.Contains(string(out), "unlisted") {
		t.Fatalf("failure does not name the unlisted marker:\n%s", out)
	}

	// Allowlisting the path without documenting it still fails.
	if err := os.WriteFile(allowlist, []byte("pkg/x.go  # test reason\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("bash", script, dir)
	out, err = cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("check-fixmes.sh accepted an allowlist entry missing from doc/hardening.md:\n%s", out)
	}
	if !strings.Contains(string(out), "not documented") {
		t.Fatalf("failure does not mention the missing documentation:\n%s", out)
	}

	// Documented and allowlisted: accepted.
	if err := os.WriteFile(hardening,
		[]byte("# Hardening\n\nAccepted: pkg/x.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("bash", script, dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("check-fixmes.sh rejected a documented accepted risk: %v\n%s", err, out)
	}
}
