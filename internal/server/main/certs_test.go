package servermain

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	certtls "zenhack.net/go/tempest/internal/server/tls"
)

// TestConfigureTLSStoredSelfSignedCert is the automated form of M5-06's
// manual check: with HTTPS_CERT_FILE unset and ACME disabled, a self-signed
// certificate in the store makes configureTLS serve HTTPS through
// GetCertificate and enables the TLS listener.
func TestConfigureTLSStoredSelfSignedCert(t *testing.T) {
	tmp := t.TempDir()
	oldCerts, oldAcme := certsDir, acmeDir
	certsDir = filepath.Join(tmp, "certs")
	acmeDir = filepath.Join(tmp, "acme")
	t.Cleanup(func() { certsDir, acmeDir = oldCerts, oldAcme })

	certPEM, keyPEM, err := certtls.GenerateSelfSigned(
		[]string{"example.com", "*.example.com"}, time.Now())
	require.NoError(t, err)
	_, err = certtls.WriteCert(certtls.StoreDir(certsDir, "example.com"), certPEM, keyPEM)
	require.NoError(t, err)

	src := fakeSource{
		"BASE_URL":          "http://example.com",
		"ACME_DNS_PROVIDER": "",
	}
	mgr, conf, acmeEnabled, err := configureTLS(testLogger(), src, HTTPConfig{RootDomain: "example.com"})
	require.NoError(t, err)
	require.NotNil(t, mgr, "a stored certificate must create a manager")
	require.NotNil(t, conf)
	assert.False(t, acmeEnabled, "ACME is disabled")

	cert, err := conf.GetCertificate(nil)
	require.NoError(t, err)
	assert.Contains(t, cert.Leaf.DNSNames, "*.example.com")
	assert.Empty(t, conf.Certificates, "the certificate is served through GetCertificate")

	// cfg.HTTP.TLS = conf != nil makes listenerSpecs bind HTTPS_PORT.
	specs, err := listenerSpecs(HTTPConfig{
		BindAddress: "127.0.0.1",
		Port:        "6080",
		TLSPort:     "6443",
		TLS:         conf != nil,
	})
	require.NoError(t, err)
	require.Len(t, specs, 2)
	assert.False(t, specs[0].TLS)
	assert.True(t, specs[1].TLS)
	assert.Equal(t, "127.0.0.1:6443", specs[1].Addr)
}

func TestConfigureTLSNoCertificateOrACME(t *testing.T) {
	tmp := t.TempDir()
	oldCerts, oldAcme := certsDir, acmeDir
	certsDir = filepath.Join(tmp, "certs")
	acmeDir = filepath.Join(tmp, "acme")
	t.Cleanup(func() { certsDir, acmeDir = oldCerts, oldAcme })

	src := fakeSource{"BASE_URL": "http://example.com"}
	mgr, conf, acmeEnabled, err := configureTLS(testLogger(), src, HTTPConfig{RootDomain: "example.com"})
	require.NoError(t, err)
	assert.Nil(t, mgr)
	assert.Nil(t, conf, "no certificate source means no HTTPS listener")
	assert.False(t, acmeEnabled)
}

func TestConfigureTLSExplicitCertFilesWin(t *testing.T) {
	certFile, keyFile := writeTestCert(t, t.TempDir())
	tmp := t.TempDir()
	oldCerts, oldAcme := certsDir, acmeDir
	certsDir = filepath.Join(tmp, "certs")
	acmeDir = filepath.Join(tmp, "acme")
	t.Cleanup(func() { certsDir, acmeDir = oldCerts, oldAcme })

	src := fakeSource{"BASE_URL": "https://example.com", "ACME_DNS_PROVIDER": "nope"}
	mgr, conf, acmeEnabled, err := configureTLS(testLogger(), src, HTTPConfig{
		RootDomain: "example.com",
		CertFile:   certFile,
		KeyFile:    keyFile,
	})
	require.NoError(t, err)
	assert.Nil(t, mgr, "an explicit certificate pair does not use the manager")
	require.NotNil(t, conf)
	assert.False(t, acmeEnabled)
}

func TestConfigureTLSInvalidACMEProviderIsNotFatal(t *testing.T) {
	tmp := t.TempDir()
	oldCerts, oldAcme := certsDir, acmeDir
	certsDir = filepath.Join(tmp, "certs")
	acmeDir = filepath.Join(tmp, "acme")
	t.Cleanup(func() { certsDir, acmeDir = oldCerts, oldAcme })

	src := fakeSource{
		"BASE_URL":          "https://example.com",
		"ACME_DNS_PROVIDER": "no-such-provider",
		"ACME_EMAIL":        "admin@example.com",
	}
	mgr, conf, acmeEnabled, err := configureTLS(testLogger(), src, HTTPConfig{RootDomain: "example.com"})
	require.NoError(t, err, "a bad ACME provider must not crash startup (R5)")
	assert.Nil(t, mgr)
	assert.Nil(t, conf)
	assert.False(t, acmeEnabled)
}

func TestRootHostnameStripsPort(t *testing.T) {
	assert.Equal(t, "example.com", rootHostname("example.com"))
	assert.Equal(t, "example.com", rootHostname("example.com:8443"))
	assert.Equal(t, "::1", rootHostname("[::1]:8443"))
	assert.Equal(t, []string{"example.com", "*.example.com"}, certDomains("example.com"))
}

// TestOfflineModeDisablesACME covers M5-07 R6: with OFFLINE_MODE on, ACME is
// disabled unless ACME_DIRECTORY_URL points at a local directory.
func TestOfflineModeDisablesACME(t *testing.T) {
	tmp := t.TempDir()
	oldCerts, oldAcme := certsDir, acmeDir
	certsDir = filepath.Join(tmp, "certs")
	acmeDir = filepath.Join(tmp, "acme")
	t.Cleanup(func() { certsDir, acmeDir = oldCerts, oldAcme })

	// ACME_DNS_PROVIDER is invalid, but offline mode refuses ACME before the
	// provider is constructed, so this is a plain disabled outcome.
	src := fakeSource{
		"BASE_URL":           "https://example.com",
		"OFFLINE_MODE":       "true",
		"ACME_DNS_PROVIDER":  "no-such-provider",
		"ACME_DIRECTORY_URL": "https://acme-v02.api.letsencrypt.org/directory",
	}
	_, conf, acmeEnabled, err := configureTLS(testLogger(), src, HTTPConfig{RootDomain: "example.com"})
	require.NoError(t, err)
	assert.Nil(t, conf)
	assert.False(t, acmeEnabled, "offline mode must disable ACME for a public directory")
}

func TestIsLocalACMEDirectory(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://acme-v02.api.letsencrypt.org/directory", false},
		{"https://localhost:14000/dir", true},
		{"http://127.0.0.1:14000/dir", true},
		{"http://192.168.1.10:14000/dir", true},
		{"https://acme.internal.local/dir", true},
		{"", false},
	} {
		assert.Equal(t, tc.want, isLocalACMEDirectory(tc.url), tc.url)
	}
}
