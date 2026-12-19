package servermain

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// forceCrossDeviceRename makes renameDir report EXDEV for the rest of the test,
// simulating tempDir and packagesDir on different filesystems.
func forceCrossDeviceRename(t *testing.T) {
	t.Helper()
	old := renameDir
	renameDir = func(src, dest string) error {
		return &os.LinkError{Op: "rename", Old: src, New: dest, Err: unix.EXDEV}
	}
	t.Cleanup(func() { renameDir = old })
}

func TestMoveDirFallsBackOnCrossDeviceRename(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dest := filepath.Join(root, "dest")

	require.NoError(t, os.MkdirAll(filepath.Join(src, "sub"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "file.txt"), []byte("hello"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "sub", "run.sh"), []byte("#!/bin/sh\n"), 0755))
	require.NoError(t, os.Symlink("file.txt", filepath.Join(src, "link")))
	mod := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, os.Chtimes(filepath.Join(src, "file.txt"), mod, mod))

	forceCrossDeviceRename(t)

	require.NoError(t, moveDir(src, dest))

	_, err := os.Stat(src)
	assert.True(t, errors.Is(err, os.ErrNotExist), "source must be removed after copy, got %v", err)

	data, err := os.ReadFile(filepath.Join(dest, "file.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello", string(data))

	fi, err := os.Stat(filepath.Join(dest, "file.txt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0644), fi.Mode().Perm())
	assert.True(t, fi.ModTime().Equal(mod), "mtime = %v, want %v", fi.ModTime(), mod)

	runInfo, err := os.Stat(filepath.Join(dest, "sub", "run.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0755), runInfo.Mode().Perm())

	subInfo, err := os.Stat(filepath.Join(dest, "sub"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0755), subInfo.Mode().Perm())

	link, err := os.Readlink(filepath.Join(dest, "link"))
	require.NoError(t, err)
	assert.Equal(t, "file.txt", link)
}

func TestMoveDirPropagatesNonCrossDeviceError(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dest := filepath.Join(root, "dest")
	require.NoError(t, os.Mkdir(src, 0755))

	old := renameDir
	renameDir = func(src, dest string) error {
		return &os.LinkError{Op: "rename", Old: src, New: dest, Err: unix.EACCES}
	}
	t.Cleanup(func() { renameDir = old })

	err := moveDir(src, dest)
	require.Error(t, err)
	assert.True(t, errors.Is(err, unix.EACCES), "expected EACCES, got %v", err)

	_, statErr := os.Stat(src)
	assert.NoError(t, statErr, "source must remain when rename fails with a non-EXDEV error")
	_, statErr = os.Stat(dest)
	assert.True(t, errors.Is(statErr, os.ErrNotExist))
}

func TestInstallStreamCrossDeviceRename(t *testing.T) {
	spkPath := testAppSPK(t)
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)
	us := testUserSession(srv, store, cred)

	forceCrossDeviceRename(t)

	id := installTestApp(t, us, spkPath)

	entries, err := os.ReadDir(filepath.Join(packagesDir, id))
	require.NoError(t, err, "package files must be present at the destination after cross-device copy")
	assert.NotEmpty(t, entries)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, ready, err := tx.PackageByID(types.ID[database.Package](id))
	require.NoError(t, err)
	assert.True(t, ready)
}
