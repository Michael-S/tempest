package tls

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// writeStoredCert generates a certificate valid for lifetime from now and
// writes it into dir. It returns the parsed leaf.
func writeStoredCert(t *testing.T, dir string, now time.Time, lifetime time.Duration, hosts ...string) *x509.Certificate {
	t.Helper()
	certPEM, keyPEM, err := generateSelfSigned(hosts, now, lifetime)
	require.NoError(t, err)
	_, err = WriteCert(dir, certPEM, keyPEM)
	require.NoError(t, err)
	cert, err := LoadCertificate(dir)
	require.NoError(t, err)
	return cert
}

func TestCertStoreRoundTrip(t *testing.T) {
	t.Parallel()

	certsDir := t.TempDir()
	dir := StoreDir(certsDir, "example.com")
	require.Equal(t, filepath.Join(certsDir, "example.com"), dir)

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	certPEM, keyPEM, err := GenerateSelfSigned([]string{"example.com", "*.example.com"}, now)
	require.NoError(t, err)

	meta, err := WriteCert(dir, certPEM, keyPEM)
	require.NoError(t, err)
	assert.Equal(t, []string{"example.com", "*.example.com"}, meta.Domains)
	assert.Equal(t, now.Add(SelfSignedLifetime), meta.NotAfter)
	assert.NotEmpty(t, meta.Issuer)

	// R1: key.pem is mode 0600; cert.pem and meta.json are present.
	info, err := os.Stat(filepath.Join(dir, KeyFileName))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	for _, name := range []string{CertFileName, MetaFileName} {
		_, err := os.Stat(filepath.Join(dir, name))
		require.NoError(t, err, name)
	}

	// meta.json carries the domains, expiry and issuer and no secrets.
	metaBytes, err := os.ReadFile(filepath.Join(dir, MetaFileName))
	require.NoError(t, err)
	var onDisk Meta
	require.NoError(t, json.Unmarshal(metaBytes, &onDisk))
	assert.Equal(t, meta.Domains, onDisk.Domains)
	assert.True(t, meta.NotAfter.Equal(onDisk.NotAfter))
	assert.Equal(t, meta.Issuer, onDisk.Issuer)
	assert.Equal(t, false, strings.Contains(string(metaBytes), "PRIVATE KEY"),
		"meta.json must not contain the private key")

	loaded, loadedMeta, err := Load(dir)
	require.NoError(t, err)
	require.NotNil(t, loaded.Leaf)
	assert.Equal(t, meta.Domains, loadedMeta.Domains)
	assert.True(t, meta.NotAfter.Equal(loadedMeta.NotAfter))
	assert.True(t, loaded.Leaf.NotAfter.Equal(meta.NotAfter))
}

func TestSelfSignedGenerated(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	certPEM, keyPEM, err := GenerateSelfSigned(
		[]string{"example.com", "*.example.com", "127.0.0.1"}, now)
	require.NoError(t, err)

	cert, err := ParsePEMCertificate(certPEM)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"example.com", "*.example.com"}, cert.DNSNames)
	require.Len(t, cert.IPAddresses, 1)
	assert.Equal(t, "127.0.0.1", cert.IPAddresses[0].String())
	assert.Equal(t, "example.com", cert.Subject.CommonName)

	// R6: a 90-day certificate.
	remaining := cert.NotAfter.Sub(now)
	assert.Equal(t, SelfSignedLifetime, remaining)

	// R6: ECDSA P-256 key, stored with mode 0600.
	block, _ := pem.Decode(keyPEM)
	require.NotNil(t, block)
	key, err := x509.ParseECPrivateKey(block.Bytes)
	require.NoError(t, err)
	assert.Equal(t, elliptic.P256(), key.Curve)

	dir := filepath.Join(t.TempDir(), "certs", "example.com")
	_, err = WriteCert(dir, certPEM, keyPEM)
	require.NoError(t, err)
	info, err := os.Stat(filepath.Join(dir, KeyFileName))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())

	var _ *ecdsa.PrivateKey = key
}

func TestRenewalSkippedWhenValid(t *testing.T) {
	t.Parallel()

	now := time.Now()
	dir := filepath.Join(t.TempDir(), "certs", "example.com")
	old := writeStoredCert(t, dir, now, 60*24*time.Hour, "example.com", "*.example.com")

	var calls atomic.Int32
	mgr := NewManager(Options{
		StoreDir:     dir,
		Domains:      []string{"example.com", "*.example.com"},
		AttemptsPath: filepath.Join(t.TempDir(), "attempts.json"),
		Logger:       testLogger(),
		Now:          func() time.Time { return now },
		Obtain: func(context.Context, []string) ([]byte, []byte, error) {
			calls.Add(1)
			return nil, nil, errors.New("must not be called")
		},
	})
	require.NoError(t, mgr.Ensure(context.Background()))
	assert.Zero(t, calls.Load(), "a 60-day certificate must not be renewed")

	// The manager loaded the stored certificate without contacting ACME.
	cur, err := mgr.GetCertificate(nil)
	require.NoError(t, err)
	assert.True(t, cur.Leaf.NotAfter.Equal(old.NotAfter))
}

func TestRenewalTriggeredWhenExpiring(t *testing.T) {
	t.Parallel()

	now := time.Now()
	tmps := t.TempDir()
	dir := filepath.Join(tmps, "certs", "example.com")
	old := writeStoredCert(t, dir, now, 10*24*time.Hour, "example.com", "*.example.com")

	var gotDomains []string
	newCertPEM, newKeyPEM, err := GenerateSelfSigned(
		[]string{"example.com", "*.example.com"}, now)
	require.NoError(t, err)
	newCert, err := ParsePEMCertificate(newCertPEM)
	require.NoError(t, err)

	mgr := NewManager(Options{
		StoreDir:     dir,
		Domains:      []string{"example.com", "*.example.com"},
		AttemptsPath: filepath.Join(tmps, "acme", "attempts.json"),
		Logger:       testLogger(),
		Now:          func() time.Time { return now },
		Obtain: func(_ context.Context, domains []string) ([]byte, []byte, error) {
			gotDomains = append([]string(nil), domains...)
			return newCertPEM, newKeyPEM, nil
		},
	})
	require.NoError(t, mgr.Ensure(context.Background()))
	assert.Equal(t, []string{"example.com", "*.example.com"}, gotDomains)

	cur, err := mgr.GetCertificate(nil)
	require.NoError(t, err)
	assert.False(t, cur.Leaf.NotAfter.Equal(old.NotAfter), "the renewed certificate replaced the old one")
	assert.True(t, cur.Leaf.NotAfter.Equal(newCert.NotAfter))

	// The new certificate was written to the store (survives restart).
	onDisk, err := LoadCertificate(dir)
	require.NoError(t, err)
	assert.True(t, onDisk.NotAfter.Equal(newCert.NotAfter))
}

func TestACMEFailureKeepsOldCert(t *testing.T) {
	t.Parallel()

	now := time.Now()
	tmps := t.TempDir()
	dir := filepath.Join(tmps, "certs", "example.com")
	old := writeStoredCert(t, dir, now, 10*24*time.Hour, "example.com", "*.example.com")

	obtainErr := errors.New("directory is down")
	mgr := NewManager(Options{
		StoreDir:     dir,
		Domains:      []string{"example.com", "*.example.com"},
		AttemptsPath: filepath.Join(tmps, "acme", "attempts.json"),
		Logger:       testLogger(),
		Now:          func() time.Time { return now },
		Obtain: func(context.Context, []string) ([]byte, []byte, error) {
			return nil, nil, obtainErr
		},
	})
	err := mgr.Ensure(context.Background())
	require.ErrorIs(t, err, obtainErr)

	cur, err := mgr.GetCertificate(nil)
	require.NoError(t, err, "the existing certificate must stay available after a failed renewal")
	assert.True(t, cur.Leaf.NotAfter.Equal(old.NotAfter))
	// The store still holds the old certificate too.
	onDisk, err := LoadCertificate(dir)
	require.NoError(t, err)
	assert.True(t, onDisk.NotAfter.Equal(old.NotAfter))

	// With no certificate at all, a failed obtain leaves GetCertificate
	// returning ErrNoCertificate rather than crashing.
	emptyDir := filepath.Join(tmps, "certs", "empty.example.com")
	empty := NewManager(Options{
		StoreDir:     emptyDir,
		Domains:      []string{"empty.example.com"},
		AttemptsPath: filepath.Join(tmps, "acme", "attempts-empty.json"),
		Logger:       testLogger(),
		Now:          func() time.Time { return now },
		Obtain: func(context.Context, []string) ([]byte, []byte, error) {
			return nil, nil, obtainErr
		},
	})
	require.ErrorIs(t, empty.Ensure(context.Background()), obtainErr)
	_, err = empty.GetCertificate(nil)
	require.ErrorIs(t, err, ErrNoCertificate)
}

func TestGetCertificateReturnsCurrent(t *testing.T) {
	t.Parallel()

	base := time.Now()
	tmps := t.TempDir()
	dir := filepath.Join(tmps, "certs", "example.com")
	writeStoredCert(t, dir, base, 60*24*time.Hour, "example.com", "*.example.com")

	var currentNow atomic.Value
	currentNow.Store(base)
	newCertPEM, newKeyPEM, err := GenerateSelfSigned(
		[]string{"example.com", "*.example.com"}, base.Add(40*24*time.Hour))
	require.NoError(t, err)
	newCert, err := ParsePEMCertificate(newCertPEM)
	require.NoError(t, err)

	mgr := NewManager(Options{
		StoreDir:     dir,
		Domains:      []string{"example.com", "*.example.com"},
		AttemptsPath: filepath.Join(tmps, "acme", "attempts.json"),
		Logger:       testLogger(),
		Now:          func() time.Time { return currentNow.Load().(time.Time) },
		Obtain: func(context.Context, []string) ([]byte, []byte, error) {
			return newCertPEM, newKeyPEM, nil
		},
	})

	conf := mgr.TLSConfig()
	assert.Empty(t, conf.Certificates, "the certificate must be served via GetCertificate (R3)")
	before, err := conf.GetCertificate(nil)
	require.NoError(t, err)
	oldNotAfter := before.Leaf.NotAfter

	// 40 days later the stored 60-day certificate has 20 days left, below
	// the 30-day renewal threshold; Ensure renews in place.
	currentNow.Store(base.Add(40 * 24 * time.Hour))
	require.NoError(t, mgr.Ensure(context.Background()))

	after, err := conf.GetCertificate(nil)
	require.NoError(t, err)
	assert.False(t, after.Leaf.NotAfter.Equal(oldNotAfter))
	assert.True(t, after.Leaf.NotAfter.Equal(newCert.NotAfter),
		"GetCertificate must return the newly obtained certificate without rebuilding the config")
}

func TestRateLimitPersisted(t *testing.T) {
	t.Parallel()

	tmps := t.TempDir()
	attemptsPath := filepath.Join(tmps, "acme", "attempts.json")
	now := time.Now()
	var currentNow atomic.Value
	currentNow.Store(now)

	var calls atomic.Int32
	opts := Options{
		StoreDir:     filepath.Join(tmps, "certs", "example.com"),
		Domains:      []string{"example.com", "*.example.com"},
		AttemptsPath: attemptsPath,
		Logger:       testLogger(),
		Now:          func() time.Time { return currentNow.Load().(time.Time) },
		Obtain: func(context.Context, []string) ([]byte, []byte, error) {
			calls.Add(1)
			return nil, nil, errors.New("acme down")
		},
	}
	mgr := NewManager(opts)
	for i := 0; i < DefaultMaxOrdersPerDay; i++ {
		err := mgr.Ensure(context.Background())
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrRateLimited, "attempt %d is within the daily limit", i+1)
	}
	assert.Equal(t, int32(DefaultMaxOrdersPerDay), calls.Load())

	// The sixth attempt is refused before contacting ACME.
	err := mgr.Ensure(context.Background())
	require.ErrorIs(t, err, ErrRateLimited)
	assert.Equal(t, int32(DefaultMaxOrdersPerDay), calls.Load())

	// A fresh manager (server restart) reads the persisted count and still
	// refuses.
	restarted := NewManager(opts)
	err = restarted.Ensure(context.Background())
	require.ErrorIs(t, err, ErrRateLimited)
	assert.Equal(t, int32(DefaultMaxOrdersPerDay), calls.Load())

	// 25 hours later the window has passed and one attempt is allowed again.
	currentNow.Store(now.Add(25 * time.Hour))
	err = restarted.Ensure(context.Background())
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrRateLimited)
	assert.Equal(t, int32(DefaultMaxOrdersPerDay+1), calls.Load())
}
