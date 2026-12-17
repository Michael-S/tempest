// Package tls manages the server's TLS certificates: the on-disk certificate
// store, ACME issuance/renewal via an atomic pointer, and self-signed
// certificate generation for testing (M5-06).
package tls

import (
	"crypto/sha256"
	stdtls "crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// File names inside a certificate store directory (R1).
const (
	CertFileName = "cert.pem"
	KeyFileName  = "key.pem"
	MetaFileName = "meta.json"
)

// Meta is the non-secret description of a stored certificate written to
// meta.json (R1). It never contains the private key.
type Meta struct {
	Domains  []string  `json:"domains"`
	NotAfter time.Time `json:"notAfter"`
	Issuer   string    `json:"issuer"`
}

// StoreDir returns the certificate store directory for a root domain:
// <certsDir>/<root>/ (R1).
func StoreDir(certsDir, root string) string {
	return filepath.Join(certsDir, root)
}

// MetaFromCert derives the stored metadata from a parsed certificate.
func MetaFromCert(cert *x509.Certificate) Meta {
	domains := append([]string(nil), cert.DNSNames...)
	for _, ip := range cert.IPAddresses {
		domains = append(domains, ip.String())
	}
	issuer := cert.Issuer.CommonName
	if issuer == "" {
		issuer = cert.Issuer.String()
	}
	return Meta{
		Domains:  domains,
		NotAfter: cert.NotAfter.UTC(),
		Issuer:   issuer,
	}
}

// WriteCert validates the certificate/key pair, derives its metadata, and
// writes cert.pem, key.pem (mode 0600) and meta.json into dir. Every file is
// written to a temporary name in the same directory and renamed into place
// (R2), so a crash never leaves a half-written certificate in the store.
func WriteCert(dir string, certPEM, keyPEM []byte) (Meta, error) {
	pair, err := stdtls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return Meta{}, fmt.Errorf("tls: invalid certificate/key pair: %w", err)
	}
	leaf, err := parseLeaf(&pair)
	if err != nil {
		return Meta{}, err
	}
	meta := MetaFromCert(leaf)
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return Meta{}, err
	}
	metaBytes = append(metaBytes, '\n')

	if err := os.MkdirAll(dir, 0700); err != nil {
		return Meta{}, fmt.Errorf("tls: creating the certificate store: %w", err)
	}
	// Write the key first, then the certificate, then the metadata. If a
	// crash lands between renames Load rejects the mismatched pair and the
	// manager requests a fresh one (see certmanager.go).
	files := []struct {
		name string
		data []byte
		mode fs.FileMode
	}{
		{KeyFileName, keyPEM, 0600},
		{CertFileName, certPEM, 0644},
		{MetaFileName, metaBytes, 0644},
	}
	for _, f := range files {
		if err := writeFileAtomic(filepath.Join(dir, f.name), f.data, f.mode); err != nil {
			return Meta{}, fmt.Errorf("tls: writing %s: %w", f.name, err)
		}
	}
	return meta, nil
}

// Load reads and validates the certificate/key pair in dir and returns it
// with its metadata. The returned certificate has Leaf populated.
func Load(dir string) (*stdtls.Certificate, Meta, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, CertFileName))
	if err != nil {
		return nil, Meta{}, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, KeyFileName))
	if err != nil {
		return nil, Meta{}, err
	}
	pair, err := stdtls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, Meta{}, fmt.Errorf("tls: invalid certificate/key pair in %s: %w", dir, err)
	}
	leaf, err := parseLeaf(&pair)
	if err != nil {
		return nil, Meta{}, err
	}
	return &pair, MetaFromCert(leaf), nil
}

// LoadCertificate reads cert.pem from dir without touching the private key.
// `tempest cert show` uses it to describe what is stored.
func LoadCertificate(dir string) (*x509.Certificate, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, CertFileName))
	if err != nil {
		return nil, err
	}
	cert, err := ParsePEMCertificate(certPEM)
	if err != nil {
		return nil, err
	}
	return cert, nil
}

// ParsePEMCertificate parses the first certificate in a PEM bundle.
func ParsePEMCertificate(certPEM []byte) (*x509.Certificate, error) {
	for len(certPEM) > 0 {
		var block *pem.Block
		block, certPEM = pem.Decode(certPEM)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err == nil {
			return cert, nil
		}
	}
	return nil, fmt.Errorf("tls: no PEM certificate found")
}

func parseLeaf(pair *stdtls.Certificate) (*x509.Certificate, error) {
	if len(pair.Certificate) == 0 {
		return nil, fmt.Errorf("tls: certificate chain is empty")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("tls: parsing the leaf certificate: %w", err)
	}
	pair.Leaf = leaf
	return leaf, nil
}

// Fingerprint returns the SHA-256 fingerprint of cert, as colon-separated
// uppercase hex bytes.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	hexBytes := strings.ToUpper(hex.EncodeToString(sum[:]))
	var b strings.Builder
	for i := 0; i < len(hexBytes); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(hexBytes[i : i+2])
	}
	return b.String()
}

// writeFileAtomic writes data to path via a temporary file in the same
// directory and a rename, creating the parent directory with mode 0700.
func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
