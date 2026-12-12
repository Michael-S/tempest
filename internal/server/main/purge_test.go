package servermain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// redirectGrainsDir points the grain data directory at a temporary tree, so a
// test that deletes a grain's directory never touches a real install. Tests
// run sequentially; the original value is restored when the test ends.
func redirectGrainsDir(t *testing.T) string {
	t.Helper()
	old := grainsDir
	dir := t.TempDir()
	grainsDir = dir
	t.Cleanup(func() { grainsDir = old })
	return dir
}

// makeGrainDir creates a grain's directory with a file in it, standing in for
// the app's data.
func makeGrainDir(t *testing.T, dir string, id types.GrainID) string {
	t.Helper()
	grainDir := filepath.Join(dir, string(id))
	require.NoError(t, os.MkdirAll(filepath.Join(grainDir, "sandbox"), 0700))
	require.NoError(t, os.WriteFile(
		filepath.Join(grainDir, "sandbox", "data"), []byte("precious"), 0600,
	))
	return grainDir
}

// trashGrain seeds the owner's grain and trashes it at the given time,
// committing so the purge's own transactions can see it.
func trashGrain(t *testing.T, db database.DB, trashedAt time.Time) {
	t.Helper()
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	require.NoError(t, tx.TrashGrain("grain123", trashedAt))
	require.NoError(t, tx.Commit())
}

// assertGrainGone checks both halves of a permanent delete: the row and the
// directory.
func assertGrainGone(t *testing.T, db database.DB, grainDir string) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.GrainTrashed("grain123")
	assert.ErrorIs(t, err, database.ErrNoSuchGrain, "the grain row must be deleted")
	assert.NoDirExists(t, grainDir, "the grain directory must be deleted")
}

func TestPurgeRemovesData(t *testing.T) {
	now := time.Now()
	db := openTestDB(t)
	trashGrain(t, db, now.Add(-31*24*time.Hour))

	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	srv.purgeTrashedBefore(now.Add(-grainPurgeRetention))

	assertGrainGone(t, db, grainDir)
}

func TestPurgeKeepsRecentTrash(t *testing.T) {
	now := time.Now()
	db := openTestDB(t)
	trashGrain(t, db, now.Add(-29*24*time.Hour))

	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	srv.purgeTrashedBefore(now.Add(-grainPurgeRetention))

	assert.DirExists(t, grainDir, "trash younger than 30 days must be kept")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	trashed, err := tx.GrainTrashed("grain123")
	require.NoError(t, err)
	assert.True(t, trashed, "the grain row must still be in the trash")
}

func TestPurgeIgnoresLiveGrains(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	// A far-future cutoff still must not touch a grain that was never trashed.
	srv.purgeTrashedBefore(time.Now().Add(24 * time.Hour))

	assert.DirExists(t, grainDir)
	tx2, err := db.Begin()
	require.NoError(t, err)
	defer tx2.Rollback()
	trashed, err := tx2.GrainTrashed("grain123")
	require.NoError(t, err)
	assert.False(t, trashed)
}

func TestPermanentDeleteStopsContainer(t *testing.T) {
	db := openTestDB(t)
	trashGrain(t, db, time.Now())

	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	view := &fakeMainView{permissionCount: 1}
	fake := container.NewTestContainer(capnp.Client(grain.MainView_ServerToClient(view)))
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = fake
	})

	require.NoError(t, srv.purgeGrain("grain123"))

	// Kill released the container's bootstrap client, and purgeGrain returned,
	// which means Wait saw the container exit instead of blocking forever.
	assert.False(t, fake.Bootstrap.IsValid(), "the container must be killed")
	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.False(t, ok, "the container must be dropped from the set")
	})
	assertGrainGone(t, db, grainDir)
}

func TestPurgeStopsOnRelease(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	srv.Release()

	select {
	case <-srv.purgeDone:
		// The goroutine exited.
	case <-time.After(5 * time.Second):
		t.Fatal("the purge goroutine is still running after Release")
	}
}

// TestDeletePermanentlyController proves the shell's path: the owner's
// controller method deletes the grain, and a non-owner is refused.
func TestDeletePermanentlyController(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	aliceCred := addTestCredential(t, tx, alice)
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	bob := uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: bobCred, SessionID: []byte("sid")},
		DB:      db,
		Server:  srv,
	}
	err := bob.DeletePermanently(context.Background(), external.UiView_Controller_deletePermanently{})
	require.Error(t, err, "a non-owner must not delete the grain")
	assert.DirExists(t, grainDir, "a refused delete must not touch the data")

	aliceCtrl := uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: aliceCred, SessionID: []byte("sid")},
		DB:      db,
		Server:  srv,
	}
	require.NoError(t, aliceCtrl.DeletePermanently(
		context.Background(), external.UiView_Controller_deletePermanently{},
	))
	assertGrainGone(t, db, grainDir)
}
