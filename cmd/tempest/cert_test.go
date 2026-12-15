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
	assert.Contains(t, out, "browsers will not trust it")

	storeDir := filepath.Join(dir, "certs", "local.sandstorm.io")
	info, err := os.Stat(filepath.Join(storeDir, "key.pem"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	for _, name := range []string{"cert.pem", "meta.json"} {
		_, err := os.Stat(filepath.Join(storeDir, name))
		require.NoError(t, err, name)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"cert", "show", "--sandstorm-dir", dir},
		&stdout, &stderr, defaultDeps())
	require.Equal(t, 0, code, stderr.String())
	out = stdout.String()
	for _, want := range []string{"Subject:", "SANs:", "Expires:", "Issuer:", "local.sandstorm.io, *.local.sandstorm.io"} {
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
