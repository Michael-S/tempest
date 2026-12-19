package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCertSelfSignedAndShow covers R6 and R7 end to end: `tempest cert
// self-signed` writes the store for the BASE_URL root, prints a fingerprint
// and a trust warning, and `tempest cert show` describes it.
func TestCertSelfSignedAndShow(t *testing.T) {
	t.Setenv("BASE_URL", "")
	dir := t.TempDir()

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"cert", "self-signed", "--sandstorm-dir", dir},
		&stdout, &stderr, defaultDeps())
	require.Equal(t, 0, code, stderr.String())
	out := stdout.String()
	assert.Contains(t, out, "Wrote a self-signed certificate")
	assert.Contains(t, out, "local.sandstorm.io, *.local.sandstorm.io")
	assert.Contains(t, out, "SHA256 ")
	assert.Contains(t, out, "ca.pem is added to their trust store")
	assert.Contains(t, out, "CA:")

	storeDir := filepath.Join(dir, "certs", "local.sandstorm.io")
	for name, mode := range map[string]os.FileMode{
		"key.pem":    0600,
		"ca-key.pem": 0600,
		"cert.pem":   0644,
		"ca.pem":     0644,
		"meta.json":  0644,
	} {
		info, err := os.Stat(filepath.Join(storeDir, name))
		require.NoError(t, err, name)
		assert.Equal(t, mode, info.Mode().Perm(), name)
	}
	caBefore, err := os.ReadFile(filepath.Join(storeDir, "ca.pem"))
	require.NoError(t, err)

	// Re-running reuses the stored CA, so clients do not have to re-import.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"cert", "self-signed", "--sandstorm-dir", dir},
		&stdout, &stderr, defaultDeps())
	require.Equal(t, 0, code, stderr.String())
	assert.Contains(t, stdout.String(), "Reused the stored local CA")
	caAfter, err := os.ReadFile(filepath.Join(storeDir, "ca.pem"))
	require.NoError(t, err)
	assert.Equal(t, caBefore, caAfter)

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"cert", "show", "--sandstorm-dir", dir},
		&stdout, &stderr, defaultDeps())
	require.Equal(t, 0, code, stderr.String())
	out = stdout.String()
	for _, want := range []string{"Subject:", "SANs:", "Expires:", "Issuer:", "Tempest Local CA (local.sandstorm.io)", "local.sandstorm.io, *.local.sandstorm.io"} {
		assert.Contains(t, out, want)
	}
}

func TestCertSelfSignedHostsFlag(t *testing.T) {
	t.Setenv("BASE_URL", "")
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"cert", "self-signed", "--sandstorm-dir", dir,
		"--hosts", "example.test, *.example.test"},
		&stdout, &stderr, defaultDeps())
	require.Equal(t, 0, code, stderr.String())

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"cert", "show", "--sandstorm-dir", dir},
		&stdout, &stderr, defaultDeps())
	require.Equal(t, 0, code, stderr.String())
	assert.Contains(t, stdout.String(), "example.test, *.example.test")
	assert.True(t, strings.Contains(stdout.String(), "Subject:"))
	assert.Contains(t, stdout.String(), "Tempest Local CA (example.test)")
}

func TestCertShowMissingStore(t *testing.T) {
	t.Setenv("BASE_URL", "")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"cert", "show", "--sandstorm-dir", t.TempDir()},
		&stdout, &stderr, defaultDeps())
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "tempest: cert show:")
}

func TestCertUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"cert", "bogus"}, &stdout, &stderr, defaultDeps())
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr.String(), "unknown cert subcommand")
}
