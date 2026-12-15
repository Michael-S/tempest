package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"zenhack.net/go/tempest/internal/server/update"
)

func testManifest(channel string) update.Manifest {
	return update.Manifest{
		Version:        "1.2.4",
		Channel:        channel,
		MinFromVersion: "1.0.0",
		URL:            "https://releases.example.test/tempest-1.2.4-linux-amd64.tar.zst",
		SHA256:         strings.Repeat("a", 64),
		NotesURL:       "https://releases.example.test/notes/1.2.4",
		PublishedAt:    "2026-12-14T00:00:00Z",
		Files: map[string]string{
			"tempest":                  strings.Repeat("1", 64),
			"tempest-sandbox-launcher": strings.Repeat("2", 64),
			"tempest-grain-agent":      strings.Repeat("3", 64),
		},
	}
}

// signedManifestServer serves canonical manifest bytes at /manifest.json and
// their hex signature at /manifest.json.sig, recording every request as
// "METHOD /path".
func signedManifestServer(t *testing.T, m update.Manifest) (*httptest.Server, ed25519.PublicKey, *[]string) {
	t.Helper()
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sig := hex.EncodeToString(update.SignManifest(priv, body))
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs = append(reqs, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(body)
		case "/manifest.json.sig":
			fmt.Fprintln(w, sig)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, pub, &reqs
}

// TestCheckUpdateWritesNothing runs the real check-update command against a
// local signed manifest and asserts the install-relevant state is untouched:
// the command only GETs the manifest and its signature and writes to stdout
// (M5-05a R6). HOME and TMPDIR are redirected to a temp tree that is
// snapshotted before and after; the working tree's install layout is
// compile-time and is not referenced by check-update at all.
func TestCheckUpdateWritesNothing(t *testing.T) {
	srv, pub, reqs := signedManifestServer(t, testManifest(update.ChannelStable))

	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", root)
	t.Setenv("TEMPEST_RELEASE_KEY", hex.EncodeToString(pub))
	t.Setenv("TEMPEST_MANIFEST_URL", "")

	before := snapshotTree(t, root)

	var stdout, stderr bytes.Buffer
	code := checkUpdateCommand(&stdout, &stderr, []string{"--manifest-url", srv.URL + "/manifest.json"})
	if code != 0 {
		t.Fatalf("check-update exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("check-update wrote to stderr: %q", stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "1.2.4") {
		t.Errorf("stdout %q does not mention the manifest version 1.2.4", out)
	}
	if !strings.Contains(out, testManifest(update.ChannelStable).NotesURL) {
		t.Errorf("stdout %q does not print the notes URL", out)
	}

	after := snapshotTree(t, root)
	if strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Errorf("check-update changed files:\nbefore:\n%s\nafter:\n%s",
			strings.Join(before, "\n"), strings.Join(after, "\n"))
	}

	wantReqs := []string{"GET /manifest.json", "GET /manifest.json.sig"}
	if strings.Join(*reqs, ",") != strings.Join(wantReqs, ",") {
		t.Errorf("requests = %v, want %v", *reqs, wantReqs)
	}
}

// snapshotTree records every path under root with its size, mode and mtime, so
// any creation, write or removal changes the snapshot.
func snapshotTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, fmt.Sprintf("%s %d %v %d", rel, info.Size(), info.Mode(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func TestCheckUpdateRefusesChannelMismatch(t *testing.T) {
	srv, pub, _ := signedManifestServer(t, testManifest(update.ChannelBeta))
	t.Setenv("TEMPEST_RELEASE_KEY", hex.EncodeToString(pub))

	var stdout, stderr bytes.Buffer
	code := checkUpdateCommand(&stdout, &stderr, []string{
		"--channel", "stable",
		"--manifest-url", srv.URL + "/manifest.json",
	})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "channel") || !strings.Contains(stderr.String(), "beta") {
		t.Errorf("stderr %q does not explain the channel mismatch", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("wrote to stdout on channel mismatch: %q", stdout.String())
	}
}

func TestCheckUpdateNeedsManifestURL(t *testing.T) {
	t.Setenv("TEMPEST_MANIFEST_URL", "")
	t.Setenv("TEMPEST_RELEASE_KEY", "")
	var stdout, stderr bytes.Buffer
	code := checkUpdateCommand(&stdout, &stderr, nil)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "no release manifest URL") {
		t.Errorf("stderr %q does not name the missing manifest URL", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("wrote to stdout: %q", stdout.String())
	}
}

func TestCheckUpdateNeedsReleaseKey(t *testing.T) {
	srv, _, _ := signedManifestServer(t, testManifest(update.ChannelStable))
	t.Setenv("TEMPEST_RELEASE_KEY", "")
	var stdout, stderr bytes.Buffer
	code := checkUpdateCommand(&stdout, &stderr, []string{"--manifest-url", srv.URL + "/manifest.json"})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "no release signing key") {
		t.Errorf("stderr %q does not explain the missing key", stderr.String())
	}
}
