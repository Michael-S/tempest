package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/database/legacy/fixturegen"
)

// setupImportFixture writes the deterministic Sandstorm fixture into a temp
// tree and points config.Localstatedir at an install-shaped apps directory, so
// importCommand resolves the fixture's package manifests like a real install.
func setupImportFixture(t *testing.T) (snapshotDir, dbPath string) {
	t.Helper()
	root := t.TempDir()
	snapshotDir = filepath.Join(root, "snapshot")
	localstatedir := filepath.Join(root, "localstatedir")
	appsDir := filepath.Join(localstatedir, "sandstorm", "apps")
	require.NoError(t, fixturegen.WriteFixture(snapshotDir, appsDir))
	old := config.Localstatedir
	config.SetLocalstatedir(localstatedir)
	t.Cleanup(func() { config.SetLocalstatedir(old) })
	return snapshotDir, filepath.Join(root, "tempest.sqlite3")
}

// TestImportExitCodes covers M7-05b R5 and R2/R3 on the CLI: a dry run exits 0
// and creates nothing; a real import migrates, imports, verifies and exits 0;
// a non-empty database, an unreadable snapshot and bad usage exit non-zero
// with a one-line reason; and a dry run against an existing database still
// writes nothing.
func TestImportExitCodes(t *testing.T) {
	snapshotDir, dbPath := setupImportFixture(t)

	t.Run("dry run exits 0 and creates nothing", func(t *testing.T) {
		dryDB := filepath.Join(t.TempDir(), "never-created.sqlite3")
		var stdout, stderr bytes.Buffer
		code := importCommand(&stdout, &stderr,
			[]string{"--snapshot-dir", snapshotDir, "--sqlite-path", dryDB, "--dry-run"})
		require.Equal(t, 0, code, "stderr %q", stderr.String())
		assert.Contains(t, stdout.String(), "users: 3 (1 admin, 2 users)")
		assert.Contains(t, stdout.String(), "credentials: 5 (dev 1, email 2, github 1, google 1)")
		assert.Contains(t, stdout.String(), "packages: 2")
		assert.Contains(t, stdout.String(), "grains: 3 (grants: 2)")
		assert.Contains(t, stdout.String(), "invites: 1")
		assert.Contains(t, stdout.String(), "warnings: 0")
		assert.Contains(t, stdout.String(), "dry-run: no changes written")
		_, err := os.Stat(dryDB)
		assert.True(t, os.IsNotExist(err), "a dry run must not create the target database")
	})

	t.Run("real import migrates, imports and exits 0", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := importCommand(&stdout, &stderr,
			[]string{"--snapshot-dir", snapshotDir, "--sqlite-path", dbPath})
		require.Equal(t, 0, code, "stderr %q", stderr.String())
		assert.Contains(t, stdout.String(), "grains: 3 (grants: 2)")
		assert.NotContains(t, stdout.String(), "dry-run:")
		_, err := os.Stat(dbPath)
		require.NoError(t, err, "a real import must create the target database")

		sqlDB, err := database.OpenSQL(dbPath)
		require.NoError(t, err)
		defer func() { _ = sqlDB.Close() }()
		var version int
		require.NoError(t, sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
		assert.Equal(t, database.LatestVersion(), version,
			"the importer must leave the database at the current schema version")
	})

	t.Run("dry run leaves an existing database untouched", func(t *testing.T) {
		before, err := os.ReadFile(dbPath)
		require.NoError(t, err)
		var stdout, stderr bytes.Buffer
		code := importCommand(&stdout, &stderr,
			[]string{"--snapshot-dir", snapshotDir, "--sqlite-path", dbPath, "--dry-run"})
		require.Equal(t, 0, code, "stderr %q", stderr.String())
		assert.Contains(t, stdout.String(), "dry-run: no changes written")
		after, err := os.ReadFile(dbPath)
		require.NoError(t, err)
		assert.Equal(t, before, after, "a dry run must not write the target database")
	})

	t.Run("non-empty database is refused with one line", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := importCommand(&stdout, &stderr,
			[]string{"--snapshot-dir", snapshotDir, "--sqlite-path", dbPath})
		require.Equal(t, 1, code)
		assert.Contains(t, stderr.String(), "tempest: import:")
		assert.Contains(t, stderr.String(), "not empty")
		lines := strings.Split(strings.TrimRight(stderr.String(), "\n"), "\n")
		assert.Len(t, lines, 1, "a refusal must be one diagnostic line: %q", stderr.String())
		assert.Empty(t, stdout.String(), "a refusal must not print a summary")
	})

	t.Run("unreadable snapshot exits non-zero", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := importCommand(&stdout, &stderr, []string{
			"--snapshot-dir", filepath.Join(t.TempDir(), "missing"),
			"--sqlite-path", filepath.Join(t.TempDir(), "other.sqlite3"),
		})
		require.Equal(t, 1, code)
		assert.Contains(t, stderr.String(), "tempest: import:")
		lines := strings.Split(strings.TrimRight(stderr.String(), "\n"), "\n")
		assert.Len(t, lines, 1, "a failure must be one diagnostic line: %q", stderr.String())
	})

	t.Run("usage errors exit 2", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := importCommand(&stdout, &stderr, []string{"--nope"}); code != 2 {
			t.Fatalf("unknown flag: exit code = %d, want 2", code)
		}
		stdout.Reset()
		stderr.Reset()
		if code := importCommand(&stdout, &stderr, []string{"extra"}); code != 2 {
			t.Fatalf("positional argument: exit code = %d, want 2", code)
		}
	})
}
