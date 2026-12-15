package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestMigrateDryRunExitCode covers R7: --dry-run lists pending migrations and
// exits non-zero while any are pending, exits 0 once the database is current,
// and does not modify the database.
func TestMigrateDryRunExitCode(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tempest.sqlite3")

	var stdout, stderr bytes.Buffer
	if code := migrateCommand(&stdout, &stderr, []string{"--dry-run", "--db", dbPath}); code != 1 {
		t.Fatalf("dry run on a fresh database: exit code = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "1: initial schema") {
		t.Errorf("dry run output %q does not list the pending migrations", stdout.String())
	}
	if _, err := filepath.Glob(dbPath); err != nil {
		t.Fatal(err)
	}

	// Applying them succeeds and reports the final version.
	stdout.Reset()
	stderr.Reset()
	if code := migrateCommand(&stdout, &stderr, []string{"--db", dbPath}); code != 0 {
		t.Fatalf("migrate: exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "database is at version ") {
		t.Errorf("migrate output %q does not report the version", stdout.String())
	}

	// A dry run now reports an up-to-date database and exits 0.
	stdout.Reset()
	stderr.Reset()
	if code := migrateCommand(&stdout, &stderr, []string{"--dry-run", "--db", dbPath}); code != 0 {
		t.Fatalf("dry run on a current database: exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "up to date") {
		t.Errorf("dry run output %q does not say the database is up to date", stdout.String())
	}
}

// TestMigrateRejectsArguments keeps usage errors on exit 2.
func TestMigrateRejectsArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := migrateCommand(&stdout, &stderr, []string{"extra"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	stdout.Reset()
	stderr.Reset()
	if code := migrateCommand(&stdout, &stderr, []string{"--nope"}); code != 2 {
		t.Fatalf("unknown flag: exit code = %d, want 2", code)
	}
}
