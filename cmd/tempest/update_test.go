package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/update"
)

type fakeUpdateService struct {
	availableErr error
	calls        []string
}

func (f *fakeUpdateService) Available() error { return f.availableErr }
func (f *fakeUpdateService) Stop() error {
	f.calls = append(f.calls, "stop")
	return nil
}
func (f *fakeUpdateService) Start() error {
	f.calls = append(f.calls, "start")
	return nil
}

// releaseServer builds a tar.zst archive of the three binaries at version,
// serves the archive and the signed manifest at /manifest.json, and returns
// the manifest URL plus the release public key in hex.
func releaseServer(t *testing.T, version string) (manifestURL, pubHex string) {
	t.Helper()
	files := map[string][]byte{}
	for _, bin := range update.InstallBinaries {
		files[bin.Name] = []byte("new-" + version + "-" + bin.Name)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, name := range names {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0750, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = zw.Close()
	archive := buf.Bytes()
	archiveSum := sha256.Sum256(archive)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	m := update.Manifest{
		Version: version,
		Channel: update.ChannelStable,
		URL:     base + "/tempest-" + version + ".tar.zst",
		SHA256:  hex.EncodeToString(archiveSum[:]),
		Files:   map[string]string{},
	}
	for name, data := range files {
		h := sha256.Sum256(data)
		m.Files[name] = hex.EncodeToString(h[:])
	}
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	manifestBody, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sig := hex.EncodeToString(update.SignManifest(priv, manifestBody))
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(manifestBody)
		case "/manifest.json.sig":
			fmt.Fprintln(w, sig)
		default:
			_, _ = w.Write(archive)
		}
	}))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return base + "/manifest.json", hex.EncodeToString(pub)
}

func setupInstalledLayout(t *testing.T, version string) (prefix, sandstormDir string) {
	t.Helper()
	root := t.TempDir()
	prefix = filepath.Join(root, "opt", "tempest")
	layout := update.DefaultLayout(prefix)
	versionDir := layout.VersionDir(version)
	if err := os.MkdirAll(versionDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, bin := range update.InstallBinaries {
		if err := os.WriteFile(filepath.Join(versionDir, bin.Name), []byte("old-"+bin.Name), 0750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(layout.StagingRoot(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(update.VersionName(version), layout.CurrentLink()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(layout.BinLink), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../latest/tempest", layout.BinLink); err != nil {
		t.Fatal(err)
	}
	sandstormDir = filepath.Join(prefix, "var", "sandstorm")
	if err := os.MkdirAll(sandstormDir, 0755); err != nil {
		t.Fatal(err)
	}
	return prefix, sandstormDir
}

// TestIsTerminalRejectsDevNull: /dev/null is a character device but not a
// terminal; cron runs `tempest update` with stdin there and it must refuse
// without --yes (R4).
func TestIsTerminalRejectsDevNull(t *testing.T) {
	f, err := os.Open("/dev/null")
	if err != nil {
		t.Skipf("no /dev/null: %v", err)
	}
	defer func() { _ = f.Close() }()
	if isTerminal(f) {
		t.Fatal("isTerminal(/dev/null) = true, want false")
	}
}

// TestNonTTYWithoutYesRefuses: without --yes on a non-TTY stdin the update
// command refuses before fetching or touching anything (R4).
func TestNonTTYWithoutYesRefuses(t *testing.T) {
	var stdout, stderr bytes.Buffer
	deps := updateDeps{
		isTTY: func() bool { return false },
	}
	code := runUpdate(&stdout, &stderr, nil, deps)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--yes") || !strings.Contains(stderr.String(), "TTY") {
		t.Errorf("stderr %q does not explain the non-TTY refusal", stderr.String())
	}
}

// TestUpdateCheckOnlyDelegates: update --check-only is check-update (R3).
func TestUpdateCheckOnlyDelegates(t *testing.T) {
	manifestURL, pub := releaseServer(t, "1.2.4")
	t.Setenv("TEMPEST_RELEASE_KEY", pub)
	t.Setenv("TEMPEST_MANIFEST_URL", "")

	var stdout, stderr bytes.Buffer
	deps := updateDeps{isTTY: func() bool { return false }}
	code := runUpdate(&stdout, &stderr, []string{"--check-only", "--manifest-url", manifestURL}, deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "1.2.4") {
		t.Errorf("stdout %q does not mention the manifest version", stdout.String())
	}
}

// TestUpdateInteractivePromptDeclines: on a TTY the operator is prompted; an
// "n" answer cancels without touching the install.
func TestUpdateInteractivePromptDeclines(t *testing.T) {
	manifestURL, pub := releaseServer(t, "1.2.4")
	t.Setenv("TEMPEST_RELEASE_KEY", pub)
	oldVersion := updateRunningVersion
	t.Cleanup(func() { updateRunningVersion = oldVersion })
	updateRunningVersion = func() string { return "1.0.0" }
	prefix, sandstormDir := setupInstalledLayout(t, "1.0.0")
	svc := &fakeUpdateService{}
	deps := updateDeps{
		isTTY:   func() bool { return true },
		stdin:   strings.NewReader("n\n"),
		service: svc,
	}
	var stdout, stderr bytes.Buffer
	code := runUpdate(&stdout, &stderr, []string{
		"--manifest-url", manifestURL,
		"--prefix", prefix,
		"--sandstorm-dir", sandstormDir,
	}, deps)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "cancelled") {
		t.Errorf("stderr %q does not say the update was cancelled", stderr.String())
	}
	if len(svc.calls) != 0 {
		t.Errorf("service calls = %v, want none", svc.calls)
	}
	if fi, err := os.Readlink(update.DefaultLayout(prefix).CurrentLink()); err != nil || fi != update.VersionName("1.0.0") {
		t.Errorf("latest symlink = %q, %v; want unchanged %s", fi, err, update.VersionName("1.0.0"))
	}
}

// TestUpdateAppliesWithYes exercises the whole CLI path: signed manifest,
// archive download, backup, service stop/start, health check via
// --health-url and the versioned swap.
func TestUpdateAppliesWithYes(t *testing.T) {
	manifestURL, pub := releaseServer(t, "1.2.4")
	t.Setenv("TEMPEST_RELEASE_KEY", pub)
	oldVersion := updateRunningVersion
	t.Cleanup(func() { updateRunningVersion = oldVersion })
	updateRunningVersion = func() string { return "1.0.0" }
	prefix, sandstormDir := setupInstalledLayout(t, "1.0.0")

	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(health.Close)

	svc := &fakeUpdateService{}
	var capCalls []string
	var backups []string
	deps := updateDeps{
		isTTY:   func() bool { return false },
		service: svc,
		setCap: func(path, caps string) error {
			capCalls = append(capCalls, caps)
			return nil
		},
		backup: func(dest string, opts backup.Options) error {
			if !opts.ExcludeGrains {
				t.Error("update backup did not set ExcludeGrains")
			}
			backups = append(backups, dest)
			return os.WriteFile(dest, []byte("backup"), 0600)
		},
		healthCheck: func(string, string) (func(context.Context) error, error) {
			t.Error("healthCheck factory used despite --health-url")
			return nil, fmt.Errorf("unexpected")
		},
	}
	var stdout, stderr bytes.Buffer
	code := runUpdate(&stdout, &stderr, []string{
		"--yes",
		"--manifest-url", manifestURL,
		"--prefix", prefix,
		"--sandstorm-dir", sandstormDir,
		"--health-url", health.URL + "/health",
	}, deps)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	layout := update.DefaultLayout(prefix)
	if target, err := os.Readlink(layout.CurrentLink()); err != nil || target != update.VersionName("1.2.4") {
		t.Errorf("latest -> %q, %v; want %s", target, err, update.VersionName("1.2.4"))
	}
	if clean := strings.Join(svc.calls, ","); clean != "stop,start" {
		t.Errorf("service calls = %v, want stop,start", svc.calls)
	}
	if len(capCalls) != 2 {
		t.Errorf("setcap calls = %v, want 2 (tempest and launcher)", capCalls)
	}
	if len(backups) != 1 || !strings.HasPrefix(backups[0], filepath.Join(sandstormDir, "backups")) {
		t.Errorf("backups = %v, want one under %s/backups", backups, sandstormDir)
	}
	if !strings.Contains(stdout.String(), "Updated to 1.2.4") {
		t.Errorf("stdout %q does not report the update", stdout.String())
	}
}

// TestLocalHealthCheckUsesSettings proves the default health probe derives
// its address and Host header from the layered settings (env file + DB +
// defaults).
func TestLocalHealthCheckUsesSettings(t *testing.T) {
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		if r.Host != "tempest.example.test" {
			http.Error(w, "unexpected Host "+r.Host, http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(health.Close)
	u, err := url.Parse(health.URL)
	if err != nil {
		t.Fatal(err)
	}
	port := u.Port()

	sandstormDir := t.TempDir()
	dbPath := filepath.Join(sandstormDir, "sandstorm.sqlite3")
	db, err := database.OpenPath(dbPath)
	if err != nil {
		t.Fatalf("OpenPath: %v", err)
	}
	if err := db.SetSettingValue("BASE_URL", "http://tempest.example.test", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSettingValue("HTTP_PORT", port, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	check, err := localHealthCheck(sandstormDir, filepath.Join(sandstormDir, "no-such-env"))
	if err != nil {
		t.Fatalf("localHealthCheck: %v", err)
	}
	if err := check(context.Background()); err != nil {
		t.Fatalf("health check failed: %v", err)
	}
}

func TestLocalHealthCheckMissingDatabase(t *testing.T) {
	if _, err := localHealthCheck(t.TempDir(), ""); err == nil {
		t.Fatal("localHealthCheck accepted a directory without a database")
	}
}

func TestLocalProbeAddr(t *testing.T) {
	for _, tc := range []struct{ bind, want string }{
		{"", "127.0.0.1"},
		{"0.0.0.0", "127.0.0.1"},
		{"::", "::1"},
		{"[::]", "::1"},
		{"127.0.0.1", "127.0.0.1"},
		{"10.0.0.5", "10.0.0.5"},
		{" , 127.0.0.1", "127.0.0.1"},
		{"10.0.0.5,127.0.0.1", "10.0.0.5"},
	} {
		if got := localProbeAddr(tc.bind); got != tc.want {
			t.Errorf("localProbeAddr(%q) = %q, want %q", tc.bind, got, tc.want)
		}
	}
}

func TestReadEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env")
	content := "# comment\nBASE_URL=http://a.example.test\nexport HTTP_PORT=\"8080\"\nBIND_ADDRESS='127.0.0.1'\n\nNOEQUALS\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	got := readEnvFile(path)
	want := map[string]string{
		"BASE_URL":     "http://a.example.test",
		"HTTP_PORT":    "8080",
		"BIND_ADDRESS": "127.0.0.1",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("readEnvFile[%q] = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got["NOEQUALS"]; ok {
		t.Error("readEnvFile accepted a line without '='")
	}
	if got := readEnvFile(filepath.Join(dir, "missing")); len(got) != 0 {
		t.Errorf("readEnvFile(missing) = %v, want empty", got)
	}
}

func TestConfirmYes(t *testing.T) {
	for _, s := range []string{"y\n", "YES\n", " Yes "} {
		if !confirmYes(s) {
			t.Errorf("confirmYes(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "\n", "n\n", "no\n", "yeah\n", "yess\n"} {
		if confirmYes(s) {
			t.Errorf("confirmYes(%q) = true, want false", s)
		}
	}
}
