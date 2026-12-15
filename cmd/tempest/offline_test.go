package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"zenhack.net/go/tempest/internal/server/database"
)

func TestOfflineModeBlocksUpdateCheck(t *testing.T) {
	t.Setenv("OFFLINE_MODE", "true")

	var stdout, stderr bytes.Buffer
	code := checkUpdateCommand(&stdout, &stderr, []string{
		"--manifest-url", "https://example.invalid/manifest.json",
		"--sandstorm-dir", t.TempDir(),
		"--env-file", filepath.Join(t.TempDir(), "missing-env"),
	})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(strings.ToLower(stderr.String()), "offline mode") {
		t.Errorf("stderr %q does not mention offline mode", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("wrote to stdout while offline: %q", stdout.String())
	}
}

func TestOfflineModeReadsStoredSetting(t *testing.T) {
	t.Setenv("OFFLINE_MODE", "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sandstorm.sqlite3")
	db, err := database.OpenPath(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.SetSetting(database.Setting{Name: "OFFLINE_MODE", Value: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if !offlineModeActive(dir, "") {
		t.Fatal("offlineModeActive must read the stored OFFLINE_MODE setting")
	}
}
