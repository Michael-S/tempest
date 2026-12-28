package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"zenhack.net/go/tempest/internal/server/market"
	"zenhack.net/go/tempest/internal/server/update"
	"zenhack.net/go/tempest/pkg/exp/spk"
)

func TestSpkDevMissingManifestFailsClearly(t *testing.T) {
	setupSpkTest(t)
	stdout, stderr, code := runCLI("dev")
	if code != 1 {
		t.Fatalf("spk dev in empty dir: code=%d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "sandstorm-pkgdef.capnp") || !strings.Contains(stderr, "not found") {
		t.Fatalf("spk dev stderr = %q, want a clear missing-manifest message", stderr)
	}
	if stdout != "" {
		t.Errorf("spk dev stdout = %q, want empty", stdout)
	}
}

func newPublishTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	old := publishHTTPClient
	publishHTTPClient = srv.Client()
	t.Cleanup(func() { publishHTTPClient = old })
	return srv
}

func TestSpkPublishPacksAndSendsSignedPackage(t *testing.T) {
	setupSpkTest(t)
	appID := makeAppFixture(t, true)

	const token = "secret-publish-token-1"
	t.Setenv(envAppIndexToken, token)

	var gotMethod, gotPath, gotAuth string
	var gotBody []byte
	srv := newPublishTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	})

	stdout, stderr, code := runCLI("publish", "--yes", "--index-url", srv.URL, "--allow-private-network", "hello.spk")
	if code != 0 {
		t.Fatalf("spk publish: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if gotMethod != http.MethodPost || gotPath != "/upload" {
		t.Errorf("server saw %s %s, want POST /upload", gotMethod, gotPath)
	}
	if gotAuth != "Bearer "+token {
		t.Errorf("Authorization = %q, want Bearer token", gotAuth)
	}
	if len(gotBody) == 0 {
		t.Fatal("index received an empty package body")
	}
	meta, err := spk.Verify(t.TempDir(), bytes.NewReader(gotBody))
	if err != nil {
		t.Fatalf("uploaded bytes are not a valid signed .spk: %v", err)
	}
	if meta.AppID.String() != appID {
		t.Errorf("uploaded appId = %s, want %s", meta.AppID, appID)
	}
	if !strings.Contains(stdout, "published") || !strings.Contains(stdout, appID) {
		t.Errorf("publish stdout = %q, want published summary with app id", stdout)
	}
	if strings.Contains(stdout+stderr, token) {
		t.Error("publish output leaked the token")
	}
	onDisk, err := os.ReadFile("hello.spk")
	if err != nil {
		t.Fatalf("output .spk not written: %v", err)
	}
	if !bytes.Equal(onDisk, gotBody) {
		t.Error("written .spk differs from the uploaded package")
	}
}

func TestSpkPublishRequiresExplicitAuthAndRedactsToken(t *testing.T) {
	setupSpkTest(t)
	appID := makeAppFixture(t, true)
	const token = "super-secret-token-123"

	var calls int32
	status := http.StatusOK
	srv := newPublishTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q, want Bearer token", got)
		}
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = io.WriteString(w, "bad package for token "+token)
		}
	})

	// Without --yes or a configured token, publish is a dry run and sends nothing.
	t.Setenv(envAppIndexToken, "")
	stdout, stderr, code := runCLI("publish", "--index-url", srv.URL, "--allow-private-network")
	if code != 0 {
		t.Fatalf("dry-run publish: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("dry-run publish contacted the index")
	}
	if !strings.Contains(stdout, "dry run") || !strings.Contains(stdout, appID) {
		t.Errorf("dry-run stdout = %q, want dry-run summary with app id", stdout)
	}
	if strings.Contains(stdout+stderr, token) {
		t.Error("dry-run output leaked the token")
	}

	// --yes without a token must refuse before uploading.
	stdout, stderr, code = runCLI("publish", "--yes", "--index-url", srv.URL, "--allow-private-network")
	if code != 1 {
		t.Fatalf("publish --yes without token: code=%d, want 1", code)
	}
	if !strings.Contains(strings.ToLower(stderr), "token") {
		t.Errorf("missing-token stderr = %q, want a token error", stderr)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("publish without a token contacted the index")
	}

	// An explicitly configured token is enough to allow the upload without --yes.
	t.Setenv(envAppIndexToken, token)
	stdout, stderr, code = runCLI("publish", "--index-url", srv.URL, "--allow-private-network")
	if code != 0 {
		t.Fatalf("publish with explicit token: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("index calls = %d, want 1 (token alone must allow publish)", calls)
	}
	if strings.Contains(stdout+stderr, token) {
		t.Errorf("publish output leaked the token: stdout=%q stderr=%q", stdout, stderr)
	}

	// A 0600 token file supplies the credential; a server error echoing the
	// token must be redacted in the CLI output.
	t.Setenv(envAppIndexToken, "")
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	status = http.StatusBadRequest
	stdout, stderr, code = runCLI("publish", "--yes", "--index-url", srv.URL,
		"--allow-private-network", "--token-file", tokenPath)
	if code != 1 {
		t.Fatalf("publish with rejecting index: code=%d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("index calls = %d, want 2", calls)
	}
	if strings.Contains(stdout+stderr, token) {
		t.Errorf("publish error leaked the token: stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stderr, "app index returned 400") || !strings.Contains(stderr, "[REDACTED]") {
		t.Errorf("publish error = %q, want server status and redacted body", stderr)
	}

	// A readable-by-others token file is refused.
	loosePath := filepath.Join(t.TempDir(), "token-loose")
	if err := os.WriteFile(loosePath, []byte(token+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = runCLI("publish", "--yes", "--index-url", srv.URL,
		"--allow-private-network", "--token-file", loosePath)
	if code != 1 || !strings.Contains(stderr, "chmod 600") {
		t.Errorf("loose token file: code=%d stderr=%q, want chmod 600 refusal", code, stderr)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Errorf("loose token file still contacted the index (calls=%d)", calls)
	}

	// No configured index host: refuse, never invent a default.
	t.Setenv(envAppIndexURL, "")
	_, stderr, code = runCLI("publish", "--yes")
	if code != 1 || !strings.Contains(stderr, "no app-index URL configured") {
		t.Errorf("unconfigured publish: code=%d stderr=%q", code, stderr)
	}
}

func TestSpkPublishRejectsOversizeResponse(t *testing.T) {
	setupSpkTest(t)
	makeAppFixture(t, true)
	t.Setenv(envAppIndexToken, "oversize-token")
	srv := newPublishTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("x"), spk.MaxPublishResponseBytes+1))
	})
	stdout, stderr, code := runCLI("publish", "--yes", "--index-url", srv.URL, "--allow-private-network")
	if code != 1 {
		t.Fatalf("oversize publish response: code=%d stdout=%q stderr=%q, want 1", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "exceeds") {
		t.Errorf("oversize response stderr = %q, want size-cap error", stderr)
	}
}

func signedIndexFixture(t *testing.T, priv ed25519.PrivateKey, doc any) []byte {
	t.Helper()
	canonical, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	sig := update.SignManifest(priv, canonical)
	out := make([]byte, 0, len(canonical)+len(sig)*2+32)
	out = append(out, canonical[:len(canonical)-1]...)
	out = append(out, `,"signature":"`...)
	out = append(out, base64.StdEncoding.EncodeToString(sig)...)
	out = append(out, '"', '}')
	return out
}

func TestSpkQueryReadsSignedAndLegacyIndexes(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pubText := base64.StdEncoding.EncodeToString(pub)
	doc := map[string]any{
		"apps": []map[string]any{{
			"appId":       "app1",
			"name":        "App One",
			"tagline":     "A tagline",
			"description": "A description",
			"categories":  []string{"Tools"},
			"version":     "1.0.0",
			"packageUrl":  "https://example.test/app1.spk",
			"iconUrl":     "https://example.test/icon.png",
		}},
	}
	signed := signedIndexFixture(t, priv, doc)

	var calls int32
	body := signed
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	old := queryHTTPClient
	queryHTTPClient = srv.Client()
	t.Cleanup(func() { queryHTTPClient = old })

	// Fetch and verify a signed index.
	stdout, stderr, code := runCLI("query", "--index-url", srv.URL, "--allow-private-network", "--public-key", pubText)
	if code != 0 {
		t.Fatalf("spk query signed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, want := range []string{"app1", "App One", "1.0.0", "https://example.test/app1.spk"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("query stdout = %q, missing %q", stdout, want)
		}
	}

	// --json prints the normalized apps document.
	stdout, stderr, code = runCLI("query", "--json", "--index-url", srv.URL, "--allow-private-network", "--public-key", pubText)
	if code != 0 {
		t.Fatalf("spk query --json: code=%d stderr=%q", code, stderr)
	}
	var parsed struct {
		Apps []market.IndexApp `json:"apps"`
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatalf("query --json output is not JSON: %v\n%s", err, stdout)
	}
	if len(parsed.Apps) != 1 || parsed.Apps[0].AppID != "app1" || parsed.Apps[0].Name != "App One" {
		t.Errorf("query --json apps = %+v", parsed.Apps)
	}

	// Exact app filter and missing app.
	_, stderr, code = runCLI("query", "--index-url", srv.URL, "--allow-private-network", "--public-key", pubText, "app1")
	if code != 0 {
		t.Fatalf("query filtered app: code=%d stderr=%q", code, stderr)
	}
	_, stderr, code = runCLI("query", "--index-url", srv.URL, "--allow-private-network", "--public-key", pubText, "missing")
	if code != 1 || !strings.Contains(stderr, "app not found") {
		t.Errorf("query missing app: code=%d stderr=%q", code, stderr)
	}

	// The wrong public key is refused.
	otherPub, _, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	_, stderr, code = runCLI("query", "--index-url", srv.URL, "--allow-private-network",
		"--public-key", base64.StdEncoding.EncodeToString(otherPub))
	if code != 1 || !strings.Contains(stderr, "signature") {
		t.Errorf("query with wrong key: code=%d stderr=%q", code, stderr)
	}

	// Local mirror directory, no network.
	mirror := t.TempDir()
	if err := os.WriteFile(filepath.Join(mirror, "index.json"), signed, 0o600); err != nil {
		t.Fatal(err)
	}
	before := atomic.LoadInt32(&calls)
	stdout, stderr, code = runCLI("query", "--mirror-dir", mirror, "--public-key", pubText)
	if code != 0 || !strings.Contains(stdout, "App One") {
		t.Errorf("query mirror: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if atomic.LoadInt32(&calls) != before {
		t.Error("query --mirror-dir contacted the network")
	}

	// Legacy unsigned Sandstorm market index (network).
	legacy := map[string]any{
		"apps": []map[string]any{{
			"appId":            "app2",
			"name":             "Legacy App",
			"shortDescription": "Legacy tagline",
			"categories":       []string{},
			"version":          "2.0.0",
			"packageId":        "pkg2",
			"imageId":          "img2",
			"versionNumber":    10,
		}},
	}
	legacyBody, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	body = legacyBody
	stdout, stderr, code = runCLI("query", "--format", "sandstorm-market", "--index-url", srv.URL, "--allow-private-network")
	if code != 0 {
		t.Fatalf("spk query legacy: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "app2") {
		t.Errorf("legacy query stdout = %q, missing app2", stdout)
	}
	if !strings.Contains(stdout, srv.URL+"/packages/pkg2") {
		t.Errorf("legacy query stdout = %q, want URL derived from index origin (%s/packages/pkg2)", stdout, srv.URL)
	}

	// Signed format refuses the unsigned legacy document.
	_, stderr, code = runCLI("query", "--index-url", srv.URL, "--allow-private-network", "--public-key", pubText)
	if code != 1 || !strings.Contains(stderr, "signature") {
		t.Errorf("signed query accepted legacy doc: code=%d stderr=%q", code, stderr)
	}
}

func TestSpkQueryRefusesPrivateHostsByDefault(t *testing.T) {
	setupSpkTest(t)
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	body := signedIndexFixture(t, priv, map[string]any{"apps": []map[string]any{{
		"appId": "app1", "name": "App One", "version": "1.0.0",
		"packageUrl": "https://example.test/app1.spk",
	}}})
	var calls int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	old := queryHTTPClient
	queryHTTPClient = srv.Client()
	t.Cleanup(func() { queryHTTPClient = old })

	_, stderr, code := runCLI("query", "--index-url", srv.URL,
		"--public-key", base64.StdEncoding.EncodeToString(pub))
	if code != 1 || !strings.Contains(stderr, "--allow-private-network") {
		t.Errorf("private-host query: code=%d stderr=%q, want policy refusal", code, stderr)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Error("policy-refused query still contacted the server")
	}
}

func TestSpkPublishRefusesCrossHostRedirect(t *testing.T) {
	setupSpkTest(t)
	makeAppFixture(t, true)
	t.Setenv(envAppIndexToken, "redirect-token")
	srv := newPublishTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.invalid/upload", http.StatusTemporaryRedirect)
	})
	stdout, stderr, code := runCLI("publish", "--yes", "--index-url", srv.URL, "--allow-private-network")
	if code != 1 {
		t.Fatalf("cross-host redirect publish: code=%d stdout=%q stderr=%q, want 1", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "redirect") {
		t.Errorf("redirect refusal stderr = %q, want redirect error", stderr)
	}
}
