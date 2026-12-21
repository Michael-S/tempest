package update

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// fakeService records the stop/start calls an apply makes.
type fakeService struct {
	availableErr error
	stopErr      error
	startErr     error
	calls        []string
}

func (f *fakeService) Available() error { return f.availableErr }
func (f *fakeService) Stop() error {
	f.calls = append(f.calls, "stop")
	return f.stopErr
}
func (f *fakeService) Start() error {
	f.calls = append(f.calls, "start")
	return f.startErr
}

type capCall struct {
	path, caps string
}

type applyFixture struct {
	t         *testing.T
	layout    Layout
	current   string
	backupDir string
	svc       *fakeService
	capCalls  []capCall
	backups   []string
	healthErr error
	now       time.Time
}

func writeVersionDir(t *testing.T, dir, contentPrefix string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, bin := range InstallBinaries {
		p := filepath.Join(dir, bin.Name)
		if err := os.WriteFile(p, []byte(contentPrefix+bin.Name), 0750); err != nil {
			t.Fatal(err)
		}
	}
}

func newApplyFixture(t *testing.T, currentVersion string) *applyFixture {
	t.Helper()
	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	layout := DefaultLayout(prefix)
	writeVersionDir(t, layout.VersionDir(currentVersion), "old-")
	if err := os.MkdirAll(layout.StagingRoot(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := swapSymlink(layout.CurrentLink(), VersionName(currentVersion)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(layout.BinLink), 0755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Dir(layout.BinLink), filepath.Join(layout.CurrentLink(), "tempest"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, layout.BinLink); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		t.Fatal(err)
	}
	return &applyFixture{
		t:         t,
		layout:    layout,
		current:   currentVersion,
		backupDir: backupDir,
		svc:       &fakeService{},
		now:       time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
	}
}

func (f *applyFixture) options(m Manifest) ApplyOptions {
	return ApplyOptions{
		Layout:         f.layout,
		Manifest:       m,
		CurrentVersion: f.current,
		Service:        f.svc,
		HealthCheck: func(ctx context.Context) error {
			return f.healthErr
		},
		Backup: func(dest string) error {
			f.backups = append(f.backups, dest)
			return os.WriteFile(dest, []byte("backup"), 0600)
		},
		BackupDir:          f.backupDir,
		SetCap:             func(p, caps string) error { f.capCalls = append(f.capCalls, capCall{p, caps}); return nil },
		HealthTimeout:      40 * time.Millisecond,
		HealthPollInterval: 5 * time.Millisecond,
		Now:                func() time.Time { return f.now },
	}
}

func (f *applyFixture) currentTarget() string {
	f.t.Helper()
	target, err := os.Readlink(f.layout.CurrentLink())
	if err != nil {
		f.t.Fatalf("readlink latest: %v", err)
	}
	if strings.HasPrefix(target, "tempest-") {
		return strings.TrimPrefix(target, "tempest-")
	}
	return target
}

func (f *applyFixture) assertExists(p string, want bool) {
	f.t.Helper()
	_, err := os.Lstat(p)
	if want && err != nil {
		f.t.Errorf("%s: want it to exist (%v)", p, err)
	}
	if !want && err == nil {
		f.t.Errorf("%s: want it to be absent", p)
	}
}

func releaseFiles(version string) map[string][]byte {
	files := make(map[string][]byte, len(InstallBinaries))
	for _, bin := range InstallBinaries {
		files[bin.Name] = []byte("new-" + version + "-" + bin.Name)
	}
	return files
}

// newRelease builds a tar.zst release archive from files, serves it over
// httptest, and returns the manifest that describes it plus a request hit
// counter. Entries are written in sorted name order so the archive bytes are
// deterministic.
func newRelease(t *testing.T, version string, files map[string][]byte) (Manifest, *int) {
	t.Helper()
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
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0750,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write(archive)
	}))
	t.Cleanup(srv.Close)

	m := Manifest{
		Version: version,
		Channel: ChannelStable,
		URL:     srv.URL + "/tempest-" + version + ".tar.zst",
		SHA256:  hex.EncodeToString(sum[:]),
		Files:   make(map[string]string, len(files)),
	}
	for name, data := range files {
		h := sha256.Sum256(data)
		m.Files[name] = hex.EncodeToString(h[:])
	}
	return m, &hits
}

// TestAtomicSwap: a full apply swaps the version directory and the current
// symlink, writes the backup, prepares modes and capabilities, keeps the old
// directory as <version>.old and restarts the service (R2).
func TestAtomicSwap(t *testing.T) {
	f := newApplyFixture(t, "1.0.0")
	rel := releaseFiles("1.2.0")
	m, hits := newRelease(t, "1.2.0", rel)

	res, err := Apply(context.Background(), f.options(m))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if *hits != 1 {
		t.Errorf("archive requests = %d, want 1", *hits)
	}
	if res.UpToDate || res.RolledBack || res.NewVersion != "1.2.0" || res.OldVersion != "1.0.0" {
		t.Errorf("result = %+v", res)
	}
	if got := f.currentTarget(); got != "1.2.0" {
		t.Errorf("current -> %q, want 1.2.0", got)
	}
	if len(f.svc.calls) != 2 || f.svc.calls[0] != "stop" || f.svc.calls[1] != "start" {
		t.Errorf("service calls = %v, want [stop start]", f.svc.calls)
	}
	if len(f.backups) != 1 || res.BackupPath != f.backups[0] {
		t.Fatalf("backups = %v, result backup = %q", f.backups, res.BackupPath)
	}
	if _, err := os.Stat(res.BackupPath); err != nil {
		t.Errorf("backup file %s: %v", res.BackupPath, err)
	}
	f.assertExists(f.layout.VersionDir("1.0.0"), false)
	f.assertExists(f.layout.OldDir("1.0.0"), true)
	f.assertExists(filepath.Join(f.layout.StagingRoot(), "1.2.0"), false)
	for _, bin := range InstallBinaries {
		p := f.layout.VersionDir("1.2.0") + "/" + bin.Name
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("reading %s: %v", p, err)
		}
		if string(data) != "new-1.2.0-"+bin.Name {
			t.Errorf("%s content = %q", p, data)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0750 {
			t.Errorf("%s mode = %v, want 0750", p, fi.Mode().Perm())
		}
	}
	oldData, err := os.ReadFile(filepath.Join(f.layout.OldDir("1.0.0"), "tempest"))
	if err != nil || string(oldData) != "old-tempest" {
		t.Errorf("old version content = %q, %v", oldData, err)
	}
	// The stable bin symlink still resolves, now to the new version.
	if data, err := os.ReadFile(f.layout.BinLink); err != nil || string(data) != "new-1.2.0-tempest" {
		t.Errorf("bin/tempest via symlink = %q, %v", data, err)
	}
	// Capabilities: the two privileged binaries, and only them.
	wantCaps := map[string]string{
		"tempest":                  "cap_net_bind_service+ep",
		"tempest-sandbox-launcher": "cap_sys_admin,cap_net_admin,cap_mknod+ep",
	}
	gotCaps := map[string]string{}
	for _, c := range f.capCalls {
		gotCaps[filepath.Base(c.path)] = c.caps
		if filepath.Base(filepath.Dir(c.path)) != "1.2.0" {
			t.Errorf("setcap on %s, want a file staged for 1.2.0", c.path)
		}
	}
	if len(gotCaps) != len(wantCaps) {
		t.Errorf("setcap calls = %v, want %v", f.capCalls, wantCaps)
	}
	for name, caps := range wantCaps {
		if gotCaps[name] != caps {
			t.Errorf("caps for %s = %q, want %q", name, gotCaps[name], caps)
		}
	}
}

// TestSha256MismatchRefused: a wrong archive digest and a wrong per-file
// digest are both checked before anything is stopped or swapped.
func TestSha256MismatchRefused(t *testing.T) {
	t.Run("archive digest", func(t *testing.T) {
		f := newApplyFixture(t, "1.0.0")
		m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
		m.SHA256 = strings.Repeat("0", 64)
		_, err := Apply(context.Background(), f.options(m))
		if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
			t.Fatalf("Apply err = %v, want a sha256 mismatch", err)
		}
		assertRefused(t, f, "1.2.0")
	})
	t.Run("file digest", func(t *testing.T) {
		f := newApplyFixture(t, "1.0.0")
		m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
		m.Files["tempest"] = strings.Repeat("0", 64)
		_, err := Apply(context.Background(), f.options(m))
		if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
			t.Fatalf("Apply err = %v, want a file sha256 mismatch", err)
		}
		assertRefused(t, f, "1.2.0")
	})
}

func assertRefused(t *testing.T, f *applyFixture, newVersion string) {
	t.Helper()
	if got := f.currentTarget(); got != f.current {
		t.Errorf("current -> %q, want it unchanged at %q", got, f.current)
	}
	f.assertExists(f.layout.VersionDir(newVersion), false)
	f.assertExists(filepath.Join(f.layout.StagingRoot(), newVersion), false)
	if len(f.svc.calls) != 0 {
		t.Errorf("service calls = %v, want none", f.svc.calls)
	}
	if len(f.backups) != 0 {
		t.Errorf("backups = %v, want none", f.backups)
	}
}

// TestArchiveRejectsUnexpectedEntry: the archive may only contain the files
// the manifest lists; an extra file or a symlink entry is refused.
func TestArchiveRejectsUnexpectedEntry(t *testing.T) {
	cases := map[string]func(*tar.Header){
		"unlisted file": func(h *tar.Header) { h.Name = "evil"; h.Typeflag = tar.TypeReg; h.Size = int64(len("extra")) },
		"symlink": func(h *tar.Header) {
			h.Name = "tempest"
			h.Typeflag = tar.TypeSymlink
			h.Linkname = "/etc/passwd"
			h.Size = 0
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newApplyFixture(t, "1.0.0")
			files := releaseFiles("1.2.0")
			m, _ := newRelease(t, "1.2.0", files)
			var buf bytes.Buffer
			zw, _ := zstd.NewWriter(&buf)
			tw := tar.NewWriter(zw)
			data := files["tempest"]
			hdr := &tar.Header{Name: "tempest", Mode: 0750, Size: int64(len(data)), Typeflag: tar.TypeReg}
			// Write the manifest-listed files first.
			for _, bin := range InstallBinaries {
				d := files[bin.Name]
				if err := tw.WriteHeader(&tar.Header{Name: bin.Name, Mode: 0750, Size: int64(len(d)), Typeflag: tar.TypeReg}); err != nil {
					t.Fatal(err)
				}
				if _, err := tw.Write(d); err != nil {
					t.Fatal(err)
				}
			}
			mutate(hdr)
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
			if hdr.Typeflag == tar.TypeReg {
				if _, err := tw.Write([]byte("extra")); err != nil {
					t.Fatal(err)
				}
			}
			_ = tw.Close()
			_ = zw.Close()
			archive := buf.Bytes()
			sum := sha256.Sum256(archive)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(archive)
			}))
			t.Cleanup(srv.Close)
			m.URL = srv.URL + "/release.tar.zst"
			m.SHA256 = hex.EncodeToString(sum[:])
			if _, err := Apply(context.Background(), f.options(m)); err == nil {
				t.Fatal("Apply accepted an archive with an unexpected entry")
			}
			assertRefused(t, f, "1.2.0")
		})
	}
}

// TestMinFromVersionEnforced: a running version below minFromVersion is
// refused with the intermediate version named, before any download.
func TestMinFromVersionEnforced(t *testing.T) {
	f := newApplyFixture(t, "1.0.0")
	m, hits := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
	m.MinFromVersion = "1.1.0"
	_, err := Apply(context.Background(), f.options(m))
	if err == nil || !strings.Contains(err.Error(), "requires intermediate 1.1.0") {
		t.Fatalf("Apply err = %v, want requires intermediate 1.1.0", err)
	}
	if *hits != 0 {
		t.Errorf("archive was fetched %d times, want 0", *hits)
	}
	assertRefused(t, f, "1.2.0")
}

// TestMajorVersionRequiresFlag: a major-version jump is refused without
// AllowMajor and applied with it.
func TestMajorVersionRequiresFlag(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		f := newApplyFixture(t, "1.2.0")
		m, hits := newRelease(t, "2.0.0", releaseFiles("2.0.0"))
		_, err := Apply(context.Background(), f.options(m))
		if err == nil || !strings.Contains(err.Error(), "--allow-major") {
			t.Fatalf("Apply err = %v, want --allow-major refusal", err)
		}
		if *hits != 0 {
			t.Errorf("archive was fetched %d times, want 0", *hits)
		}
		assertRefused(t, f, "2.0.0")
	})
	t.Run("allowed", func(t *testing.T) {
		f := newApplyFixture(t, "1.2.0")
		m, _ := newRelease(t, "2.0.0", releaseFiles("2.0.0"))
		opts := f.options(m)
		opts.AllowMajor = true
		if _, err := Apply(context.Background(), opts); err != nil {
			t.Fatalf("Apply with AllowMajor: %v", err)
		}
		if got := f.currentTarget(); got != "2.0.0" {
			t.Errorf("current -> %q, want 2.0.0", got)
		}
	})
}

// TestRollbackOnFailedHealth: when the new version fails its health check,
// the old version directory and symlink are restored, the old service is
// started, and Apply returns an error.
func TestRollbackOnFailedHealth(t *testing.T) {
	f := newApplyFixture(t, "1.0.0")
	f.healthErr = errors.New("connection refused")
	m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))

	res, err := Apply(context.Background(), f.options(m))
	if err == nil || !strings.Contains(err.Error(), "rolled back to 1.0.0") {
		t.Fatalf("Apply err = %v, want a rollback error", err)
	}
	if !res.RolledBack {
		t.Error("result.RolledBack = false, want true")
	}
	if got := f.currentTarget(); got != "1.0.0" {
		t.Errorf("current -> %q, want 1.0.0", got)
	}
	f.assertExists(f.layout.VersionDir("1.0.0"), true)
	f.assertExists(f.layout.OldDir("1.0.0"), false)
	f.assertExists(f.layout.VersionDir("1.2.0"), false)
	f.assertExists(f.layout.VersionDir("1.2.0")+".failed", false)
	data, err := os.ReadFile(f.layout.VersionDir("1.0.0") + "/tempest")
	if err != nil || string(data) != "old-tempest" {
		t.Errorf("restored tempest content = %q, %v", data, err)
	}
	if clean := strings.Join(f.svc.calls, ","); clean != "stop,start,stop,start" {
		t.Errorf("service calls = %v, want stop,start,stop,start", f.svc.calls)
	}
}

// TestStartFailureRollsBack: a failing service start takes the same rollback
// path without waiting for the health check.
func TestStartFailureRollsBack(t *testing.T) {
	f := newApplyFixture(t, "1.0.0")
	f.svc.startErr = errors.New("start failed")
	// Let the second start (the old version) succeed.
	origStart := f.svc.startErr
	f.svc.calls = nil
	m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
	opts := f.options(m)
	var starts int
	svc := &scriptedService{availableErr: nil, onStart: func() error {
		starts++
		if starts == 1 {
			return origStart
		}
		return nil
	}}
	opts.Service = svc
	res, err := Apply(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "rolled back to 1.0.0") {
		t.Fatalf("Apply err = %v, want a rollback error", err)
	}
	if !res.RolledBack {
		t.Error("result.RolledBack = false")
	}
	if got := f.currentTarget(); got != "1.0.0" {
		t.Errorf("current -> %q, want 1.0.0", got)
	}
	f.assertExists(f.layout.VersionDir("1.2.0"), false)
	f.assertExists(f.layout.VersionDir("1.0.0"), true)
}

type scriptedService struct {
	availableErr error
	onStart      func() error
	calls        []string
}

func (s *scriptedService) Available() error { return s.availableErr }
func (s *scriptedService) Stop() error      { s.calls = append(s.calls, "stop"); return nil }
func (s *scriptedService) Start() error {
	s.calls = append(s.calls, "start")
	return s.onStart()
}

// TestKeepsLastTwoOldVersions: after applying, only the two most recent old
// version directories remain; the current target and rollback target are
// never pruned.
func TestKeepsLastTwoOldVersions(t *testing.T) {
	f := newApplyFixture(t, "1.1.0")
	base := f.now.Add(-24 * time.Hour)
	for i, v := range []string{"0.8.0", "0.9.0", "1.0.0"} {
		dir := f.layout.OldDir(v)
		writeVersionDir(t, dir, "old-"+v+"-")
		ts := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(dir, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
	if _, err := Apply(context.Background(), f.options(m)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	f.assertExists(f.layout.OldDir("1.0.0"), true)
	f.assertExists(f.layout.OldDir("1.1.0"), true)
	f.assertExists(f.layout.OldDir("0.9.0"), false)
	f.assertExists(f.layout.OldDir("0.8.0"), false)
	f.assertExists(f.layout.VersionDir("1.2.0"), true)
	if got := f.currentTarget(); got != "1.2.0" {
		t.Errorf("current -> %q, want 1.2.0", got)
	}
}

// TestRefusesWithoutServiceManager: without a usable service manager the
// updater refuses before downloading, backing up or touching the install
// (R5).
func TestRefusesWithoutServiceManager(t *testing.T) {
	t.Run("unavailable", func(t *testing.T) {
		f := newApplyFixture(t, "1.0.0")
		f.svc.availableErr = errors.New("systemd is not running")
		m, hits := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
		_, err := Apply(context.Background(), f.options(m))
		if err == nil || !strings.Contains(err.Error(), "refusing to update") {
			t.Fatalf("Apply err = %v, want a refusal", err)
		}
		if *hits != 0 {
			t.Errorf("archive fetched %d times, want 0", *hits)
		}
		assertRefused(t, f, "1.2.0")
	})
	t.Run("nil manager", func(t *testing.T) {
		f := newApplyFixture(t, "1.0.0")
		m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
		opts := f.options(m)
		opts.Service = nil
		if _, err := Apply(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "service manager") {
			t.Fatalf("Apply err = %v, want no-service-manager refusal", err)
		}
		assertRefused(t, f, "1.2.0")
	})
}

// TestBackupFailureAborts: a failed database backup aborts the update before
// the service is stopped (Pitfalls).
func TestBackupFailureAborts(t *testing.T) {
	f := newApplyFixture(t, "1.0.0")
	m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
	opts := f.options(m)
	opts.Backup = func(string) error { return errors.New("disk full") }
	_, err := Apply(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "backup failed") {
		t.Fatalf("Apply err = %v, want a backup failure", err)
	}
	assertRefused(t, f, "1.2.0")
}

func TestApplyUpToDate(t *testing.T) {
	f := newApplyFixture(t, "1.2.0")
	m, hits := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
	res, err := Apply(context.Background(), f.options(m))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.UpToDate {
		t.Error("result.UpToDate = false, want true")
	}
	if *hits != 0 || len(f.svc.calls) != 0 || len(f.backups) != 0 {
		t.Errorf("up-to-date apply did work: hits=%d service=%v backups=%v", *hits, f.svc.calls, f.backups)
	}
	f.assertExists(f.layout.VersionDir("1.2.0"), true)
}

func TestApplyUnknownCurrentVersionRefused(t *testing.T) {
	f := newApplyFixture(t, "dev")
	m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
	_, err := Apply(context.Background(), f.options(m))
	if err == nil || !strings.Contains(err.Error(), "not a release") {
		t.Fatalf("Apply err = %v, want a non-release refusal", err)
	}
	assertRefused(t, f, "1.2.0")
}

func TestApplyRequiresRequiredBinariesInManifest(t *testing.T) {
	f := newApplyFixture(t, "1.0.0")
	files := releaseFiles("1.2.0")
	delete(files, "tempest-sandbox-launcher")
	m, _ := newRelease(t, "1.2.0", files)
	_, err := Apply(context.Background(), f.options(m))
	if err == nil || !strings.Contains(err.Error(), "tempest-sandbox-launcher") {
		t.Fatalf("Apply err = %v, want a missing-binary refusal", err)
	}
	assertRefused(t, f, "1.2.0")
}

func TestApplyMismatchedInstalledVersion(t *testing.T) {
	f := newApplyFixture(t, "1.0.0")
	// Pretend the running binary reports a different version than the
	// current symlink points at.
	m, _ := newRelease(t, "1.2.0", releaseFiles("1.2.0"))
	opts := f.options(m)
	opts.CurrentVersion = "1.0.1"
	_, err := Apply(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "installed version") {
		t.Fatalf("Apply err = %v, want an installed-version mismatch", err)
	}
	assertRefused(t, f, "1.2.0")
}

func TestWaitHealthyRetriesUntilPass(t *testing.T) {
	var attempts int
	check := func(context.Context) error {
		attempts++
		if attempts < 3 {
			return fmt.Errorf("attempt %d failed", attempts)
		}
		return nil
	}
	if err := waitHealthy(context.Background(), check, time.Second, time.Millisecond); err != nil {
		t.Fatalf("waitHealthy: %v", err)
	}
	if attempts != 3 {
		t.Errorf("attempts = %d, want 3", attempts)
	}
}
