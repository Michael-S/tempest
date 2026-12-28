package e2e

// The packaging documentation test (M7-04). doc/develop/packaging.md carries a
// from-scratch walkthrough; this test extracts its Go program and shell block
// and executes them literally, so a documented command that stops working
// breaks the suite. It then installs the resulting .spk through the shell's
// installPackage API and opens a grain, like a new developer following the
// page would.
//
// The sandboxed app itself is the in-process double shared by the core
// journeys; the packaging commands, signature verification, install and HTTP
// routing are real. The test needs spk on PATH (the Sandstorm packaging tool;
// `make test-app` needs it too) and skips with remediation when it is absent.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// fencedBlocks returns the contents of the first ```lang block after the
// heading in markdown, without the fence lines. It fails the test if the
// heading or block is missing, so a doc reorganization cannot silently turn
// this test into a no-op.
func fencedBlocks(t *testing.T, markdown, heading, lang string) string {
	t.Helper()
	lines := strings.Split(markdown, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, heading) {
			start = i
			break
		}
	}
	require.GreaterOrEqual(t, start, 0, "packaging.md is missing the %q section", heading)

	open := "```" + lang
	inBlock := false
	var out []string
	for _, line := range lines[start+1:] {
		trimmed := strings.TrimSpace(line)
		if !inBlock {
			if trimmed == open || strings.HasPrefix(trimmed, open+" ") {
				inBlock = true
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			require.NotEmpty(t, out, "packaging.md has an empty ```%s block under %q", lang, heading)
			return strings.Join(out, "\n")
		}
		out = append(out, line)
	}
	t.Fatalf("packaging.md has no closed ```%s block under %q", lang, heading)
	return ""
}

// goEnv returns the value of `go env NAME`, or "" on error.
func goEnv(name string) string {
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// TestDocsPackagingWalkthrough executes doc/develop/packaging.md's
// from-scratch walkthrough (the doc test required by M7-04's Definition of
// done): it builds and packs the documented hello app with the real spk tool,
// verifies the signed package, installs it through the shell API, creates a
// grain and opens it.
func TestDocsPackagingWalkthrough(t *testing.T) {
	// Prefer the Tempest spk CLI built by `make build` (`_build/spk`); fall
	// back to a Sandstorm spk on PATH for older checkouts.
	spkDir := ""
	if abs, err := filepath.Abs("../../_build/spk"); err == nil {
		if _, err := os.Stat(abs); err == nil {
			spkDir = filepath.Dir(abs)
		}
	}
	if spkDir == "" {
		if _, err := exec.LookPath("spk"); err != nil {
			t.Skipf("neither _build/spk nor a spk on PATH is available: run `make build` (or install the Sandstorm spk tool) to run the packaging doc test; see doc/develop/testing.md")
		}
	} else {
		for _, tool := range []string{"capnp", "go"} {
			if _, err := exec.LookPath(tool); err != nil {
				t.Skipf("%s is not on PATH: Tempest's spk needs capnp and go for the packaging doc test; see doc/develop/testing.md", tool)
			}
		}
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("go is not on PATH: the packaging doc test builds the documented hello app")
	}
	sandstormInclude := os.Getenv("SANDSTORM_INCLUDE")
	if sandstormInclude == "" && spkDir != "" {
		for _, candidate := range []string{"/opt/sandstorm/latest/usr/include"} {
			if _, err := os.Stat(filepath.Join(candidate, "sandstorm", "package.capnp")); err == nil {
				sandstormInclude = candidate
				break
			}
		}
		if sandstormInclude == "" {
			t.Skipf("no Sandstorm schema include directory found for Tempest's spk; set SANDSTORM_INCLUDE to a directory containing sandstorm/package.capnp")
		}
	}

	docPath, err := filepath.Abs("../../doc/develop/packaging.md")
	require.NoError(t, err)
	markdown, err := os.ReadFile(docPath)
	require.NoError(t, err, "reading %s", docPath)

	goSrc := fencedBlocks(t, string(markdown), "## From-scratch walkthrough", "go")
	script := fencedBlocks(t, string(markdown), "## From-scratch walkthrough", "sh")

	root := t.TempDir()
	appDir := filepath.Join(root, "hello")
	require.NoError(t, os.MkdirAll(appDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(appDir, "main.go"), []byte(goSrc+"\n"), 0o644))

	// Isolate the keyring: spk reads $HOME/.sandstorm-keyring, so HOME points
	// at a scratch directory and the developer's real keyring is untouched.
	// Keep the Go build cache so the walkthrough's `go build` is fast.
	home := filepath.Join(root, "home")
	require.NoError(t, os.MkdirAll(home, 0o700))
	env := make([]string, 0, len(os.Environ())+3)
	pathValue := os.Getenv("PATH")
	setInclude := sandstormInclude != "" && os.Getenv("SANDSTORM_INCLUDE") == ""
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == "HOME" || name == "GOCACHE" {
			continue
		}
		if name == "PATH" && spkDir != "" {
			continue
		}
		if name == "SANDSTORM_INCLUDE" && setInclude {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+home)
	if cache := goEnv("GOCACHE"); cache != "" {
		env = append(env, "GOCACHE="+cache)
	}
	if spkDir != "" {
		// Put Tempest's built spk first on PATH so the script's literal
		// `spk` commands exercise it rather than a Sandstorm install.
		env = append(env, "PATH="+spkDir+":"+pathValue)
	}
	if setInclude {
		env = append(env, "SANDSTORM_INCLUDE="+sandstormInclude)
	}

	cmd := exec.Command("bash", "-euo", "pipefail", "-c", script)
	cmd.Dir = root
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "running the packaging.md walkthrough commands failed:\n%s", out)

	spkPath := filepath.Join(appDir, "hello.spk")
	info, err := os.Stat(spkPath)
	require.NoError(t, err, "the walkthrough did not produce hello/hello.spk")
	assert.Greater(t, info.Size(), int64(0))

	// The app id printed by spk is the signing key; the generated pkgdef's
	// `id` is that same public key. Install the package and read back what
	// the server recorded from the manifest.
	pkgDef, err := os.ReadFile(filepath.Join(appDir, "sandstorm-pkgdef.capnp"))
	require.NoError(t, err)
	m := regexp.MustCompile(`(?m)^\s*id = "([0-9a-z]+)",`).FindSubmatch(pkgDef)
	require.Len(t, m, 2, "generated sandstorm-pkgdef.capnp has no app id")
	appID := string(m[1])
	assert.Len(t, appID, 52, "an app id is the 52-character base32 signing public key")
	assert.Contains(t, string(out), appID, "the walkthrough's spk output should print the app id")

	h := New(t, Options{})
	alice := h.LoginDev("alice")
	pkgID := h.InstallSPK(spkPath)

	tx, err := h.DB.Begin()
	require.NoError(t, err)
	pkg, _, err := tx.PackageByID(types.ID[database.Package](pkgID))
	require.NoError(t, err, "reading the installed package row")
	require.NoError(t, tx.Rollback())
	assert.Equal(t, appID, pkg.AppID, "the installed package's appId is the signing key")
	assert.Equal(t, uint32(0), pkg.AppVersion)

	grainID := h.CreateGrain(pkgID, "Hello grain")
	openGrainOK(t, h, alice, grainID)
}
