package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zenhack.net/go/tempest/internal/server/bundle"
	"zenhack.net/go/tempest/internal/server/update"
)

func writeSignedTestBundle(t *testing.T, dir, version string) (archive string, pub ed25519.PublicKey) {
	t.Helper()
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	var entries []bundle.Entry
	for _, b := range bundle.Binaries {
		entries = append(entries, bundle.Entry{Name: b.Name, Data: []byte("bin-" + version + b.Name), Mode: 0750})
	}
	entries = append(entries,
		bundle.Entry{Name: bundle.ServiceTemplateName, Data: []byte(bundle.ServiceUnitTemplate()), Mode: 0644},
		bundle.Entry{Name: bundle.EnvExampleName, Data: []byte(bundle.EnvExampleTemplate("export BASE_URL=http://localhost\n")), Mode: 0644},
		bundle.Entry{Name: bundle.LicenseName, Data: []byte("license\n"), Mode: 0644},
		bundle.Entry{Name: "doc/index.md", Data: []byte("docs " + version + "\n"), Mode: 0644},
	)
	res, err := bundle.Build(bundle.BuildOptions{
		OutDir:      dir,
		Version:     version,
		Channel:     update.ChannelStable,
		PublishedAt: time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC),
		Entries:     entries,
		SigningKey:  priv,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res.ArchivePath, pub
}

func TestInstallUninstallCommandsUseTempPrefix(t *testing.T) {
	t.Setenv("TEMPEST_RELEASE_KEY", "")
	t.Setenv("TEMPEST_TRUSTED_KEYS", "")
	t.Setenv("TEMPEST_MANIFEST_URL", "")
	t.Setenv("TEMPEST_UPDATE_CHANNEL", "")
	t.Setenv("UPDATE_CHANNEL", "")
	archive, pub := writeSignedTestBundle(t, t.TempDir(), "1.2.3")
	t.Setenv("TEMPEST_RELEASE_KEY", hex.EncodeToString(pub))

	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	systemdDir := filepath.Join(root, "etc", "systemd", "system")
	deps := bundleDeps{setCap: func(string, string) error { return nil }}

	var stdout, stderr bytes.Buffer
	code := runInstall(&stdout, &stderr, []string{
		"--bundle", archive,
		"--prefix", prefix,
		"--systemd-dir", systemdDir,
		"--yes",
	}, deps)
	if code != 0 {
		t.Fatalf("install exit = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Installed Tempest 1.2.3") || !strings.Contains(stdout.String(), "systemctl daemon-reload") {
		t.Errorf("install stdout = %q", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(prefix, "bundle-install.json")); err != nil {
		t.Fatalf("ownership manifest missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(systemdDir, "tempest.service")); err != nil {
		t.Fatalf("unit missing: %v", err)
	}

	// Installing again without --upgrade is a usage error (exit 2).
	stdout.Reset()
	stderr.Reset()
	code = runInstall(&stdout, &stderr, []string{
		"--bundle", archive,
		"--prefix", prefix,
		"--systemd-dir", systemdDir,
	}, deps)
	if code != 2 {
		t.Fatalf("second install without --upgrade exit = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--upgrade") {
		t.Errorf("stderr %q does not tell the operator to pass --upgrade", stderr.String())
	}

	// A data directory makes uninstall refuse without --yes/--purge.
	dataFile := filepath.Join(prefix, "var", "sandstorm", "sandstorm.sqlite3")
	if err := os.WriteFile(dataFile, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := uninstallCommand(&stdout, &stderr, []string{"--prefix", prefix}); code != 1 {
		t.Fatalf("uninstall with data exit = %d, stderr %q", code, stderr.String())
	}
	if _, err := os.Stat(dataFile); err != nil {
		t.Errorf("refused uninstall removed data: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := uninstallCommand(&stdout, &stderr, []string{"--prefix", prefix, "--yes"}); code != 0 {
		t.Fatalf("uninstall --yes exit = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "data preserved in") {
		t.Errorf("uninstall stdout = %q", stdout.String())
	}
	if _, err := os.Stat(dataFile); err != nil {
		t.Errorf("uninstall --yes removed data: %v", err)
	}
}
