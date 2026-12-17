package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zenhack.net/go/tempest/internal/server/database"
)

// TestInstallPackageCommand installs the built test app from a local file
// (M5-07 R7's offline install path).
func TestInstallPackageCommand(t *testing.T) {
	spkPath, err := filepath.Abs("../../_build/test-app.spk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(spkPath); err != nil {
		t.Skip("_build/test-app.spk is missing; run `make test-app`")
	}

	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := installPackageCommand(&stdout, &stderr, []string{
		"--sandstorm-dir", dir,
		"--temp-dir", filepath.Join(dir, "tmp"),
		spkPath,
	})
	if code != 0 {
		t.Fatalf("install-package exit code = %d (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Installed package") {
		t.Errorf("stdout = %q, want an Installed package line", stdout.String())
	}

	db, err := database.OpenPath(filepath.Join(dir, "sandstorm.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	pkgs, err := tx.AllPackages()
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("installed packages = %d, want 1", len(pkgs))
	}
	if pkgs[0].Owner != "" {
		t.Errorf("default install owner = %q, want global (empty)", pkgs[0].Owner)
	}
	if _, err := os.Stat(filepath.Join(dir, "apps", string(pkgs[0].ID))); err != nil {
		t.Errorf("package directory missing: %v", err)
	}

	// --global and --account together are a usage error.
	stdout.Reset()
	stderr.Reset()
	code = installPackageCommand(&stdout, &stderr, []string{"--global", "--account", "id_x", spkPath})
	if code != 2 {
		t.Errorf("conflicting flags exit code = %d, want 2", code)
	}
}
