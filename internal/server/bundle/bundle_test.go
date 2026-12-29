package bundle

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zenhack.net/go/tempest/internal/server/update"
)

func testEntries(version string) []Entry {
	entries := []Entry{
		{Name: ServiceTemplateName, Data: []byte(ServiceUnitTemplate()), Mode: 0644},
		{Name: EnvExampleName, Data: []byte(EnvExampleTemplate("export BASE_URL=http://localhost\n")), Mode: 0644},
		{Name: LicenseName, Data: []byte("license text\n"), Mode: 0644},
		{Name: "doc/index.md", Data: []byte("# Tempest " + version + "\n"), Mode: 0644},
	}
	for _, b := range Binaries {
		entries = append(entries, Entry{Name: b.Name, Data: []byte("binary-" + version + "-" + b.Name), Mode: 0750})
	}
	return entries
}

func buildTestBundle(t *testing.T, dir, version string, sign bool) (bundlePath, manifestPath string, pub ed25519.PublicKey) {
	t.Helper()
	var priv ed25519.PrivateKey
	if sign {
		var err error
		pub, priv, err = update.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
	}
	res, err := Build(BuildOptions{
		OutDir:      dir,
		Version:     version,
		Channel:     update.ChannelStable,
		PublishedAt: time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC),
		Entries:     testEntries(version),
		SigningKey:  priv,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return res.ArchivePath, res.ManifestPath, pub
}

func TestBundleManifestVerifiesAndTamperFails(t *testing.T) {
	out := t.TempDir()
	bundlePath, manifestPath, pub := buildTestBundle(t, out, "1.2.3", true)

	m, _, err := LoadVerifiedManifest(manifestPath, pub)
	if err != nil {
		t.Fatalf("LoadVerifiedManifest: %v", err)
	}
	if m.Version != "1.2.3" || m.Channel != update.ChannelStable {
		t.Fatalf("manifest = %+v", m)
	}
	for _, b := range Binaries {
		if _, ok := m.Files[b.Name]; !ok {
			t.Errorf("manifest files missing binary %q", b.Name)
		}
	}
	if _, ok := m.Files["doc/index.md"]; !ok {
		t.Errorf("manifest files missing doc/index.md")
	}

	// Tampering with the signed manifest bytes must fail verification.
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(body), `"version":"1.2.3"`, `"version":"1.2.4"`, 1)
	if tampered == string(body) {
		t.Fatal("tamper substitution did not match the manifest")
	}
	tamperedPath := filepath.Join(out, "tampered.json")
	if err := os.WriteFile(tamperedPath, []byte(tampered), 0644); err != nil {
		t.Fatal(err)
	}
	sig, _ := os.ReadFile(manifestPath + ".sig")
	if err := os.WriteFile(tamperedPath+".sig", sig, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadVerifiedManifest(tamperedPath, pub); !errors.Is(err, update.ErrBadSignature) {
		t.Fatalf("tampered manifest error = %v, want ErrBadSignature", err)
	}

	// An unsigned bundle is refused by install.
	unsignedArchive, unsignedManifest, _ := buildTestBundle(t, t.TempDir(), "1.2.3", false)
	if _, _, err := LoadVerifiedManifest(unsignedManifest, pub); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Fatalf("unsigned manifest error = %v, want not-signed refusal", err)
	}
	if _, err := Install(context.Background(), InstallOptions{
		BundlePath:   unsignedArchive,
		ManifestPath: unsignedManifest,
		Key:          pub,
		Prefix:       filepath.Join(t.TempDir(), "prefix"),
		SystemdDir:   filepath.Join(t.TempDir(), "systemd"),
		SetCap:       func(string, string) error { return nil },
	}); err == nil {
		t.Fatal("Install accepted an unsigned manifest")
	}

	// Tampering with the archive breaks its manifest SHA-256 check.
	archiveBytes, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes[len(archiveBytes)/2] ^= 0xff
	tamperedArchive := filepath.Join(out, "tampered.tar.zst")
	if err := os.WriteFile(tamperedArchive, archiveBytes, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), InstallOptions{
		BundlePath:   tamperedArchive,
		ManifestPath: manifestPath,
		Key:          pub,
		Prefix:       filepath.Join(t.TempDir(), "prefix"),
		SystemdDir:   filepath.Join(t.TempDir(), "systemd"),
		SetCap:       func(string, string) error { return nil },
	}); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("tampered archive error = %v, want sha256 mismatch", err)
	}
}

func installOptions(bundlePath, manifestPath string, pub ed25519.PublicKey, prefix, systemdDir string, setCapCalls *[]string) InstallOptions {
	return InstallOptions{
		BundlePath:   bundlePath,
		ManifestPath: manifestPath,
		Key:          pub,
		Prefix:       prefix,
		SystemdDir:   systemdDir,
		User:         "sandstorm",
		Group:        "sandstorm",
		SetCap: func(path, caps string) error {
			if setCapCalls != nil {
				*setCapCalls = append(*setCapCalls, filepath.Base(path)+":"+caps)
			}
			return nil
		},
	}
}

func TestBundleInstallWritesOwnershipManifestAndService(t *testing.T) {
	out := t.TempDir()
	bundlePath, manifestPath, pub := buildTestBundle(t, out, "1.2.3", true)
	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	systemdDir := filepath.Join(root, "etc", "systemd", "system")
	var setcapCalls []string
	res, err := Install(context.Background(), installOptions(bundlePath, manifestPath, pub, prefix, systemdDir, &setcapCalls))
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.Version != "1.2.3" || res.Upgraded || !res.WroteUnit {
		t.Fatalf("result = %+v", res)
	}

	// Binaries in the version directory, with capabilities requested.
	for _, b := range Binaries {
		p := filepath.Join(prefix, "tempest-1.2.3", b.Name)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing installed binary %s: %v", p, err)
		}
	}
	joinedCaps := strings.Join(setcapCalls, ",")
	for _, want := range []string{"tempest:cap_net_bind_service+ep", "tempest-sandbox-launcher:cap_sys_admin,cap_net_admin,cap_mknod+ep"} {
		if !strings.Contains(joinedCaps, want) {
			t.Errorf("setcap calls %v missing %q", setcapCalls, want)
		}
	}

	// Stable symlinks.
	latest, err := os.Readlink(filepath.Join(prefix, "latest"))
	if err != nil || latest != "tempest-1.2.3" {
		t.Errorf("latest symlink = %q (err %v), want tempest-1.2.3", latest, err)
	}
	for _, name := range []string{"tempest", "spk"} {
		target, err := os.Readlink(filepath.Join(prefix, "bin", name))
		if err != nil || target != "../latest/"+name {
			t.Errorf("bin/%s symlink = %q (err %v), want ../latest/%s", name, target, err, name)
		}
	}

	// Rendered unit and env example.
	unitBody, err := os.ReadFile(filepath.Join(systemdDir, "tempest.service"))
	if err != nil {
		t.Fatalf("reading unit: %v", err)
	}
	unit := string(unitBody)
	for _, want := range []string{
		"User=sandstorm",
		"Group=sandstorm",
		"ExecStart=" + prefix + "/bin/tempest",
		"EnvironmentFile=-" + prefix + "/tempest.conf",
		"ReadWritePaths=" + prefix + "/var/sandstorm " + prefix + "/tmp",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "@") {
		t.Errorf("unit still has an unreplaced placeholder:\n%s", unit)
	}
	envBody, err := os.ReadFile(filepath.Join(prefix, "tempest.conf.example"))
	if err != nil {
		t.Fatalf("reading env example: %v", err)
	}
	if !strings.Contains(string(envBody), "Copy this file to "+prefix+"/tempest.conf") || !strings.Contains(string(envBody), "BASE_URL=http://localhost") {
		t.Errorf("env example unexpected:\n%s", envBody)
	}
	if _, err := os.Stat(filepath.Join(prefix, "doc", "index.md")); err != nil {
		t.Errorf("doc not installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(prefix, "doc", LicenseName)); err != nil {
		t.Errorf("license not installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(prefix, "var", "sandstorm", "mnt")); err != nil {
		t.Errorf("mnt dir not created: %v", err)
	}

	// Ownership manifest records every installed path.
	ownBody, err := os.ReadFile(filepath.Join(prefix, OwnershipFileName))
	if err != nil {
		t.Fatalf("reading ownership manifest: %v", err)
	}
	var own Ownership
	if err := json.Unmarshal(ownBody, &own); err != nil {
		t.Fatal(err)
	}
	if own.Version != "1.2.3" || own.Channel != update.ChannelStable {
		t.Errorf("ownership = %+v", own)
	}
	recorded := map[string]bool{}
	for _, p := range own.Paths {
		recorded[p] = true
	}
	for _, want := range []string{
		filepath.Join(prefix, "tempest-1.2.3"),
		filepath.Join(prefix, "latest"),
		filepath.Join(prefix, "bin", "tempest"),
		filepath.Join(prefix, "bin", "spk"),
		filepath.Join(systemdDir, "tempest.service"),
		filepath.Join(prefix, "tempest.conf.example"),
		filepath.Join(prefix, "doc"),
		filepath.Join(prefix, OwnershipFileName),
	} {
		if !recorded[want] {
			t.Errorf("ownership paths missing %q: %v", want, own.Paths)
		}
	}

	// An existing install refuses a non-upgrade install.
	_, err = Install(context.Background(), installOptions(bundlePath, manifestPath, pub, prefix, systemdDir, nil))
	if !errors.Is(err, ErrNeedsUpgrade) {
		t.Fatalf("second install error = %v, want ErrNeedsUpgrade", err)
	}

	// An existing unit is preserved without --force.
	if err := os.WriteFile(filepath.Join(systemdDir, "tempest.service"), []byte("custom unit\n"), 0644); err != nil {
		t.Fatal(err)
	}
	prefix2 := filepath.Join(root, "opt2", "tempest")
	if _, err := Install(context.Background(), installOptions(bundlePath, manifestPath, pub, prefix2, systemdDir, nil)); err != nil {
		t.Fatalf("install over existing unit: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(systemdDir, "tempest.service"))
	if string(got) != "custom unit\n" {
		t.Errorf("existing unit was overwritten without --force: %q", got)
	}
}

func TestBundleUninstallPreservesDataAndRefusesWithoutForce(t *testing.T) {
	out := t.TempDir()
	bundlePath, manifestPath, pub := buildTestBundle(t, out, "1.2.3", true)

	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	systemdDir := filepath.Join(root, "etc", "systemd", "system")
	if _, err := Install(context.Background(), installOptions(bundlePath, manifestPath, pub, prefix, systemdDir, nil)); err != nil {
		t.Fatalf("Install: %v", err)
	}
	dataFile := filepath.Join(prefix, "var", "sandstorm", "sandstorm.sqlite3")
	if err := os.WriteFile(dataFile, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}

	// Without --yes/--purge, uninstall refuses and leaves everything in place.
	_, err := Uninstall(UninstallOptions{Prefix: prefix})
	if !errors.Is(err, ErrDataPresent) {
		t.Fatalf("uninstall with data error = %v, want ErrDataPresent", err)
	}
	if _, err := os.Stat(filepath.Join(prefix, "tempest-1.2.3", "tempest")); err != nil {
		t.Errorf("refused uninstall removed binaries: %v", err)
	}

	// --yes proceeds, removing program files and preserving data.
	var stdout strings.Builder
	res, err := Uninstall(UninstallOptions{Prefix: prefix, Yes: true, Stdout: &stdout})
	if err != nil {
		t.Fatalf("uninstall --yes: %v", err)
	}
	if res.DataPreserved != filepath.Join(prefix, "var", "sandstorm") {
		t.Errorf("data preserved = %q", res.DataPreserved)
	}
	if _, err := os.Stat(dataFile); err != nil {
		t.Errorf("data file was removed: %v", err)
	}
	for _, gone := range []string{
		filepath.Join(prefix, "tempest-1.2.3"),
		filepath.Join(prefix, "latest"),
		filepath.Join(prefix, "bin", "tempest"),
		filepath.Join(systemdDir, "tempest.service"),
		filepath.Join(prefix, OwnershipFileName),
	} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("%s still exists after uninstall (err=%v)", gone, err)
		}
	}
	if !strings.Contains(stdout.String(), "data preserved in") {
		t.Errorf("stdout %q does not report the preserved data path", stdout.String())
	}

	// --purge implies confirmation and deletes the data.
	prefix2 := filepath.Join(root, "opt2", "tempest")
	if _, err := Install(context.Background(), installOptions(bundlePath, manifestPath, pub, prefix2, systemdDir, nil)); err != nil {
		t.Fatalf("Install prefix2: %v", err)
	}
	dataFile2 := filepath.Join(prefix2, "var", "sandstorm", "sandstorm.sqlite3")
	if err := os.WriteFile(dataFile2, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err = Uninstall(UninstallOptions{Prefix: prefix2, Purge: true, Stdout: &stdout})
	if err != nil {
		t.Fatalf("uninstall --purge: %v", err)
	}
	if res.DataRemoved == "" {
		t.Error("purge did not report removed data")
	}
	if _, err := os.Stat(filepath.Join(prefix2, "var", "sandstorm")); !os.IsNotExist(err) {
		t.Errorf("data directory still exists after --purge (err=%v)", err)
	}
}

type fakeService struct {
	available error
	calls     []string
}

func (f *fakeService) Available() error { return f.available }
func (f *fakeService) Stop() error      { f.calls = append(f.calls, "stop"); return nil }
func (f *fakeService) Start() error     { f.calls = append(f.calls, "start"); return nil }

func TestBundleUpgradeRollsBackOnHealthFailure(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	systemdDir := filepath.Join(root, "etc", "systemd", "system")

	v1Archive, v1Manifest, pub := buildTestBundle(t, t.TempDir(), "1.0.0", true)
	if _, err := Install(context.Background(), installOptions(v1Archive, v1Manifest, pub, prefix, systemdDir, nil)); err != nil {
		t.Fatalf("install v1: %v", err)
	}

	v2Archive, v2Manifest, pub2 := buildTestBundle(t, t.TempDir(), "1.1.0", true)
	key := pub2

	svc := &fakeService{}
	backupCalled := false
	opts := installOptions(v2Archive, v2Manifest, key, prefix, systemdDir, nil)
	opts.Upgrade = true
	opts.Service = svc
	opts.BackupDir = filepath.Join(prefix, "var", "sandstorm", "backups")
	opts.Backup = func(dest string) error {
		backupCalled = true
		return os.WriteFile(dest, []byte("backup"), 0644)
	}
	opts.HealthCheck = func(ctx context.Context) error {
		return errors.New("not healthy")
	}
	opts.HealthTimeout = 30 * time.Millisecond
	opts.HealthPollInterval = 5 * time.Millisecond

	res, err := Install(context.Background(), opts)
	if err == nil {
		t.Fatal("upgrade with failing health check succeeded")
	}
	if !res.RolledBack {
		t.Errorf("result RolledBack = false; result = %+v, err = %v", res, err)
	}
	if !backupCalled {
		t.Error("pre-update backup was not written")
	}
	latest, err := os.Readlink(filepath.Join(prefix, "latest"))
	if err != nil || latest != "tempest-1.0.0" {
		t.Errorf("latest symlink = %q (err %v), want rolled back to tempest-1.0.0", latest, err)
	}
	if _, err := os.Stat(filepath.Join(prefix, "tempest-1.1.0")); !os.IsNotExist(err) {
		t.Errorf("failed v1.1.0 directory still present (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(prefix, "tempest-1.0.0", "tempest")); err != nil {
		t.Errorf("old version binary missing after rollback: %v", err)
	}
	if len(svc.calls) < 3 {
		t.Errorf("service calls = %v, want stop/start/stop/start", svc.calls)
	}
}

func TestSourceInstallNotClobberedByBundleUninstall(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	versionDir := filepath.Join(prefix, "tempest-1.0.0")
	if err := os.MkdirAll(versionDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(versionDir, "tempest"), []byte("binary"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("tempest-1.0.0", filepath.Join(prefix, "latest")); err != nil {
		t.Fatal(err)
	}

	_, err := Uninstall(UninstallOptions{Prefix: prefix})
	if !errors.Is(err, ErrSourceInstall) {
		t.Fatalf("uninstall source tree error = %v, want ErrSourceInstall", err)
	}
	if !strings.Contains(err.Error(), "make uninstall") {
		t.Errorf("error %q does not point at make uninstall", err)
	}
	if _, err := os.Stat(filepath.Join(versionDir, "tempest")); err != nil {
		t.Errorf("source install was touched: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(prefix, "latest")); err != nil || target != "tempest-1.0.0" {
		t.Errorf("latest symlink was touched: %q (err %v)", target, err)
	}
}

func TestBundleUpgradeSuccessUpdatesOwnership(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	systemdDir := filepath.Join(root, "etc", "systemd", "system")

	v1Archive, v1Manifest, pub := buildTestBundle(t, t.TempDir(), "1.0.0", true)
	if _, err := Install(context.Background(), installOptions(v1Archive, v1Manifest, pub, prefix, systemdDir, nil)); err != nil {
		t.Fatalf("install v1: %v", err)
	}
	v2Archive, v2Manifest, pub2 := buildTestBundle(t, t.TempDir(), "1.1.0", true)
	svc := &fakeService{}
	opts := installOptions(v2Archive, v2Manifest, pub2, prefix, systemdDir, nil)
	opts.Upgrade = true
	opts.Service = svc
	opts.BackupDir = filepath.Join(prefix, "var", "sandstorm", "backups")
	opts.Backup = func(dest string) error {
		return os.WriteFile(dest, []byte("backup"), 0644)
	}
	opts.HealthCheck = func(ctx context.Context) error { return nil }
	res, err := Install(context.Background(), opts)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if !res.Upgraded || res.Version != "1.1.0" {
		t.Fatalf("result = %+v", res)
	}
	latest, err := os.Readlink(filepath.Join(prefix, "latest"))
	if err != nil || latest != "tempest-1.1.0" {
		t.Fatalf("latest = %q (err %v), want tempest-1.1.0", latest, err)
	}
	body, err := os.ReadFile(filepath.Join(prefix, OwnershipFileName))
	if err != nil {
		t.Fatal(err)
	}
	var own Ownership
	if err := json.Unmarshal(body, &own); err != nil {
		t.Fatal(err)
	}
	if own.Version != "1.1.0" {
		t.Errorf("ownership version = %q, want 1.1.0", own.Version)
	}
	recorded := map[string]bool{}
	for _, p := range own.Paths {
		recorded[p] = true
	}
	if !recorded[filepath.Join(prefix, "tempest-1.1.0")] {
		t.Errorf("ownership paths do not record tempest-1.1.0: %v", own.Paths)
	}
	if recorded[filepath.Join(prefix, "tempest-1.0.0")] {
		t.Errorf("ownership paths still record old tempest-1.0.0: %v", own.Paths)
	}
}
