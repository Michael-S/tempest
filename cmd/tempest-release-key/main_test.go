package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKeygenAndSignRoundTrip: the helper prints a key pair and a signature over
// a manifest's exact bytes that verifies under the printed public key, which is
// what the release-signing workflow needs for local testing (M5-05a R1).
func TestKeygenAndSignRoundTrip(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"keygen"}, &stdout, &stderr); code != 0 {
		t.Fatalf("keygen exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	var pubHex, privHex string
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		switch {
		case strings.HasPrefix(line, "public: "):
			pubHex = strings.TrimPrefix(line, "public: ")
		case strings.HasPrefix(line, "private: "):
			privHex = strings.TrimPrefix(line, "private: ")
		}
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("keygen public key %q is not a hex Ed25519 public key: %v", pubHex, err)
	}
	if priv, err := hex.DecodeString(privHex); err != nil || len(priv) != ed25519.PrivateKeySize {
		t.Fatalf("keygen private key is not a hex Ed25519 private key: %v", err)
	}

	body := []byte(`{"version":"1.2.4","channel":"stable","minFromVersion":"1.0.0",` +
		`"url":"https://releases.example.test/tempest-1.2.4.tar.zst","sha256":"` +
		strings.Repeat("a", 64) + `","notesUrl":"https://releases.example.test/notes","publishedAt":"2026-12-14T00:00:00Z"}`)
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"sign", "--key", privHex, path}, &stdout, &stderr); code != 0 {
		t.Fatalf("sign exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	sig, err := hex.DecodeString(strings.TrimSpace(stdout.String()))
	if err != nil {
		t.Fatalf("signature output is not hex: %v", err)
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), body, sig) {
		t.Fatal("signature from `sign` does not verify under the keygen public key")
	}
}

func TestReleaseKeyCLIErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"frobnicate"}, &stdout, &stderr); code != 2 {
		t.Errorf("unknown command exit code = %d, want 2", code)
	}
	stdout.Reset()
	stderr.Reset()
	t.Setenv("TEMPEST_RELEASE_PRIVATE_KEY", "")
	if code := run([]string{"sign", "manifest.json"}, &stdout, &stderr); code != 1 {
		t.Errorf("sign without a key exit code = %d, want 1", code)
	}
}
