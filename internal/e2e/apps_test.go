package e2e

// Real-app smoke tests (M7-01b R2/R5). These install and run the actual
// EtherCalc, Davros, Wekan and ttrss packages in the real sandbox. They are
// skipped unless the .spk files are present in TEMPEST_APPS_DIR AND the host
// can run the sandbox (TEMPEST_PRIVILEGED_TESTS=1, `make install` put the
// launcher in place with its file capabilities, sandstorm/mnt exists).
//
// A clean-checkout harness cannot boot them through the in-process double:
// the double only imitates the app boundary. The C sandbox launcher also
// resolves packages and grains from its compile-time LOCALSTATEDIR, so these
// tests use the installed state directories (Options.RealSandbox) rather than
// a temp localstatedir. The temporary database and session key are still
// under the harness's temp dir. See doc/develop/testing.md for how to fetch
// the packages.

import (
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
)

// realAppSpec is one real app's smoke-level expectation: the package name
// (matched as <lowercase name>.spk in TEMPEST_APPS_DIR, case-insensitively)
// and a probe that must answer both before and after a restart.
type realAppSpec struct {
	name  string
	probe func(t *testing.T, h *Harness, client *http.Client, grainID types.GrainID)
}

var realAppSpecs = []realAppSpec{
	{name: "EtherCalc", probe: probeRealAppGET},
	{name: "Davros", probe: probeRealAppDavros},
	{name: "Wekan", probe: probeRealAppGET},
	{name: "ttrss", probe: probeRealAppGET},
}

// realAppSPKPath locates <name>.spk in TEMPEST_APPS_DIR (matched
// case-insensitively, since the market download keeps its own casing). The
// returned error is the skip reason the tests print: it always names the app
// and explains what is missing.
func realAppSPKPath(name string) (string, error) {
	dir := os.Getenv("TEMPEST_APPS_DIR")
	if dir == "" {
		return "", fmt.Errorf("%s: TEMPEST_APPS_DIR is not set; see doc/develop/testing.md for how to fetch the real-app .spk files",
			name)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("%s: reading TEMPEST_APPS_DIR=%q: %w; see doc/develop/testing.md",
			name, dir, err)
	}
	want := strings.ToLower(name) + ".spk"
	var matches []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(e.Name(), want) {
			matches = append(matches, filepath.Join(dir, e.Name()))
		}
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("%s: %s is missing from TEMPEST_APPS_DIR=%q (expected %q, matched case-insensitively); see doc/develop/testing.md for how to fetch it",
			name, want, dir, want)
	}
	sort.Strings(matches)
	return matches[0], nil
}

// requireRealApp returns the app's .spk, or skips with the reason
// realAppSPKPath gave. The skip is reported in `go test -v` output as
// `--- SKIP`, which is what TestRealAppsSkippedWithoutSpks checks.
func requireRealApp(t *testing.T, name string) string {
	t.Helper()
	path, err := realAppSPKPath(name)
	if err != nil {
		t.Skip(err.Error())
	}
	return path
}

// hasCapSysAdmin reports whether path carries CAP_SYS_ADMIN in its file
// permitted set (the same check the privileged sandbox suite uses).
func hasCapSysAdmin(path string) bool {
	buf := make([]byte, 24)
	n, err := unix.Getxattr(path, "security.capability", buf)
	if err != nil || n < 8 {
		return false
	}
	switch buf[3] {
	case 1, 2, 3:
	default:
		return false
	}
	const capSysAdmin = 21
	permitted := binary.LittleEndian.Uint32(buf[4:8])
	return permitted&(1<<capSysAdmin) != 0
}

// requireRealSandbox skips unless this host can start a real sandbox. Once
// the preconditions hold, failures in a real-app test are failures, not
// skips. When TEMPEST_APPS_REQUIRED=1 (set by `run-e2e.sh -apps`), a missing
// precondition is a failure instead: a requested real-app run must never
// turn into an all-skipped green.
func requireRealSandbox(t *testing.T) {
	t.Helper()
	unmet := func(format string, args ...any) {
		if os.Getenv("TEMPEST_APPS_REQUIRED") == "1" {
			t.Fatalf("real-app tests were requested (-apps) but the sandbox is unavailable: "+format, args...)
		}
		t.Skipf(format, args...)
	}
	if os.Getenv("TEMPEST_PRIVILEGED_TESTS") != "1" {
		unmet("real-app tests start the real sandbox: set TEMPEST_PRIVILEGED_TESTS=1 and run `make install` first")
	}
	launcher := filepath.Join(config.Libexecdir, "tempest", "tempest-sandbox-launcher")
	fi, err := os.Stat(launcher)
	if err != nil {
		unmet("sandbox launcher is not installed at %s (%v); run `make install`", launcher, err)
	}
	if fi.Mode()&0o111 == 0 {
		unmet("sandbox launcher at %s is not executable", launcher)
	}
	if os.Geteuid() != 0 && !hasCapSysAdmin(launcher) {
		unmet("%s has no cap_sys_admin file capability and this process is unprivileged (euid %d); run `make install` or the test as root",
			launcher, os.Geteuid())
	}
	for _, dir := range []string{config.TempDir, config.PackagesDir, config.GrainsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			unmet("cannot use state directory %s: %v", dir, err)
		}
	}
	if fi, err := os.Stat(config.ChrootMnt); err != nil || !fi.IsDir() {
		unmet("sandbox mount point %s is missing; run `make install`", config.ChrootMnt)
	}
}

// probeRealAppGET is the smoke probe for an ordinary web app: GET / answers
// 200 with a non-empty page (its UI).
func probeRealAppGET(t *testing.T, h *Harness, client *http.Client, grainID types.GrainID) {
	t.Helper()
	resp := h.GrainRequest(client, grainID, http.MethodGet, "/", nil)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "GET /: %.512s", body)
	assert.NotEmpty(t, body, "the app's UI page must not be empty")
}

// probeRealAppDavros is Davros's smoke probe: it is a WebDAV app, so a
// Depth: 1 PROPFIND on / must answer with a multistatus (207) or 200 listing.
func probeRealAppDavros(t *testing.T, h *Harness, client *http.Client, grainID types.GrainID) {
	t.Helper()
	req, err := http.NewRequest("PROPFIND", h.grainURL(grainID, "/"), nil)
	require.NoError(t, err)
	req.Header.Set("Depth", "1")
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, []int{http.StatusOK, http.StatusMultiStatus}, resp.StatusCode,
		"PROPFIND /: %.512s", body)
	assert.NotEmpty(t, body, "the WebDAV response must not be empty")
}

// runRealAppJourney is the shared real-app smoke test: install the package,
// create a grain, open it, probe the app, restart the grain, open it again
// and probe again. It then deletes the grain and uninstalls the package so
// the installed state directories are left tidy.
func runRealAppJourney(t *testing.T, spec realAppSpec) {
	t.Helper()
	spkPath := requireRealApp(t, spec.name)
	requireRealSandbox(t)

	h := New(t, Options{RealSandbox: true})
	alice := h.LoginDev("alice")
	pkgID := h.InstallSPK(spkPath)
	grainID := h.CreateGrain(pkgID, "smoke: "+spec.name)

	openGrainOK(t, h, alice, grainID)
	spec.probe(t, h, alice, grainID)

	h.RestartGrain(alice, grainID)
	openGrainOK(t, h, alice, grainID)
	spec.probe(t, h, alice, grainID)

	h.TrashGrain(alice, grainID)
	h.DeleteGrainPermanently(alice, grainID)
	ok, reason := h.UninstallPackage(alice, pkgID)
	require.True(t, ok, "uninstalling %s after deleting the grain failed: %s",
		spec.name, reason)
}

func TestRealAppEtherCalc(t *testing.T) {
	runRealAppJourney(t, realAppSpecs[0])
}

func TestRealAppDavros(t *testing.T) {
	runRealAppJourney(t, realAppSpecs[1])
}

func TestRealAppWekan(t *testing.T) {
	runRealAppJourney(t, realAppSpecs[2])
}

func TestRealAppTTRSS(t *testing.T) {
	runRealAppJourney(t, realAppSpecs[3])
}

// withoutEnv returns env with the named variables removed.
func withoutEnv(env []string, drop ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		skip := false
		for _, d := range drop {
			if name == d {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	return out
}

// TestRealAppsSkippedWithoutSpks proves the gate is honest: with no packages
// in TEMPEST_APPS_DIR every app lookup reports the missing file (naming the
// variable and the docs), and a real-app test run in a child process reports
// `--- SKIP`, never `--- PASS`.
func TestRealAppsSkippedWithoutSpks(t *testing.T) {
	emptyDir := t.TempDir()
	t.Setenv("TEMPEST_APPS_DIR", emptyDir)
	for _, spec := range realAppSpecs {
		_, err := realAppSPKPath(spec.name)
		require.Error(t, err, "%s must be reported missing in an empty TEMPEST_APPS_DIR", spec.name)
		assert.Contains(t, err.Error(), spec.name)
		assert.Contains(t, err.Error(), "TEMPEST_APPS_DIR")
		assert.Contains(t, err.Error(), "doc/develop/testing.md")
	}

	// Run one real-app test as a child process with TEMPEST_APPS_DIR
	// unset: it must skip visibly, not pass silently.
	cmd := exec.Command(os.Args[0], "-test.run=^TestRealAppEtherCalc$", "-test.v")
	cmd.Env = withoutEnv(os.Environ(), "TEMPEST_APPS_DIR", "TEMPEST_PRIVILEGED_TESTS")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "child real-app test run failed:\n%s", out)
	text := string(out)
	assert.Contains(t, text, "--- SKIP: TestRealAppEtherCalc",
		"a missing .spk must produce a visible SKIP:\n%s", text)
	assert.Contains(t, text, "TEMPEST_APPS_DIR",
		"the SKIP reason must name the environment variable:\n%s", text)
	assert.NotContains(t, text, "--- PASS: TestRealAppEtherCalc",
		"a missing .spk must not be reported as a pass:\n%s", text)
}
