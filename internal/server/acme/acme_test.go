package acme

import (
	"crypto/ecdsa"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-acme/lego/v4/registration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAccountKeyPersisted covers R2's account-key persistence: the first run
// generates and writes acme/account.key (mode 0600); a later Config pointing
// at the same path reuses the exact same key.
func TestAccountKeyPersisted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acme", "account.key")

	first := &Config{AccountKeyPath: path}
	require.NoError(t, first.ensureAccountKey())
	key1, ok := first.GetPrivateKey().(*ecdsa.PrivateKey)
	require.True(t, ok, "the account key is an ECDSA private key")

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())

	second := &Config{AccountKeyPath: path}
	require.NoError(t, second.ensureAccountKey())
	key2, ok := second.GetPrivateKey().(*ecdsa.PrivateKey)
	require.True(t, ok)

	pub1, err := x509.MarshalPKIXPublicKey(&key1.PublicKey)
	require.NoError(t, err)
	pub2, err := x509.MarshalPKIXPublicKey(&key2.PublicKey)
	require.NoError(t, err)
	assert.Equal(t, pub1, pub2, "the persisted account key is reused, not regenerated")
}

func TestRegistrationRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acme", "account.json")
	first := &Config{
		RegistrationPath: path,
		Registration: &registration.Resource{
			URI: "https://acme.test/acct/42",
		},
	}
	require.NoError(t, first.saveRegistration())

	second := &Config{RegistrationPath: path}
	require.NoError(t, second.loadRegistration())
	require.NotNil(t, second.Registration)
	assert.Equal(t, "https://acme.test/acct/42", second.Registration.URI)
}

func TestLoadRegistrationMissingFile(t *testing.T) {
	cfg := &Config{RegistrationPath: filepath.Join(t.TempDir(), "absent.json")}
	require.NoError(t, cfg.loadRegistration())
	assert.Nil(t, cfg.Registration)
}
