package servermain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// addUpdatePackage installs a ready package for appID at a given version.
// owner "" makes it global; otherwise it is private to the account.
func addUpdatePackage(
	t *testing.T,
	tx database.Tx,
	id types.ID[database.Package],
	appID string,
	version, minUpgradable uint32,
	owner types.AccountID,
) {
	t.Helper()
	manifest := testManifest(t, 1)
	manifest.SetAppVersion(version)
	manifest.SetMinUpgradableAppVersion(minUpgradable)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       id,
		AppID:    appID,
		Owner:    owner,
		Manifest: manifest,
	}))
	require.NoError(t, tx.ReadyPackage(id))
}

// seedUpdateFixture installs app1 v1 (minUpgradable 0) and v2 (minUpgradable
// minV2), both owned by Alice, plus alice's grain123 on v1. Everything is
// committed so the update's own transactions can see it.
func seedUpdateFixture(t *testing.T, db database.DB, minV2 uint32) types.Credential {
	t.Helper()
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addUpdatePackage(t, tx, "pkg_v1", "app1", 1, 0, "id_alice")
	addUpdatePackage(t, tx, "pkg_v2", "app1", 2, minV2, "id_alice")
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123",
		PkgID:   "pkg_v1",
		OwnerID: "id_alice",
		Title:   "Test grain",
	}))
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())
	return cred
}

// redirectBackupsDir points the update-backup directory at a temporary tree.
func redirectBackupsDir(t *testing.T) string {
	t.Helper()
	old := backupsDir
	dir := t.TempDir()
	backupsDir = dir
	t.Cleanup(func() { backupsDir = old })
	return dir
}

// callUpdateApp invokes UpdateApp through a real capnp client, so the result
// struct is allocated the way the shell's calls allocate it.
func callUpdateApp(t *testing.T, ctrl uiViewControllerImpl) (bool, string, error) {
	t.Helper()
	client := external.UiView_Controller_ServerToClient(ctrl)
	defer client.Release()
	fut, rel := client.UpdateApp(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return false, "", err
	}
	message, err := res.Message_()
	require.NoError(t, err)
	return res.Ok(), message, nil
}

func TestUpdatableGrains(t *testing.T) {
	db := openTestDB(t)
	seedUpdateFixture(t, db, 0)

	tx := beginTestTx(t, db)
	updates, err := tx.UpdatableGrains("id_alice")
	require.NoError(t, err)
	require.Len(t, updates, 1)
	assert.Equal(t, types.GrainID("grain123"), updates[0].GrainID)
	assert.Equal(t, uint32(2), updates[0].ToVersion)
	assert.Equal(t, types.ID[database.Package]("pkg_v2"), updates[0].ToPackageID)
	assert.True(t, updates[0].Upgradable)
}

func TestUpdateRefusesWhenMinUpgradableTooHigh(t *testing.T) {
	db := openTestDB(t)
	cred := seedUpdateFixture(t, db, 2)
	redirectGrainsDir(t)
	backups := redirectBackupsDir(t)

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	ok, message, err := callUpdateApp(t, restartController(t, db, srv, cred))
	require.NoError(t, err)
	assert.False(t, ok, "the update must be refused")
	assert.Contains(t, message, "cannot upgrade from v1 to v2")

	entries, err := os.ReadDir(backups)
	require.NoError(t, err)
	assert.Empty(t, entries, "a refused update must not write a backup")

	tx := beginTestTx(t, db)
	_, version, pkgID, err := tx.GrainAppInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, uint32(1), version)
	assert.Equal(t, types.ID[database.Package]("pkg_v1"), pkgID,
		"a refused update must leave the grain on its old package")
}

func TestUpdateKeepsVarData(t *testing.T) {
	db := openTestDB(t)
	cred := seedUpdateFixture(t, db, 0)
	dir := redirectGrainsDir(t)
	redirectBackupsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	ok, message, err := callUpdateApp(t, restartController(t, db, srv, cred))
	require.NoError(t, err)
	require.True(t, ok, message)

	data, err := os.ReadFile(filepath.Join(grainDir, "sandbox", "data"))
	require.NoError(t, err)
	assert.Equal(t, []byte("precious"), data,
		"the update must not touch the grain's var/ directory")

	tx := beginTestTx(t, db)
	_, version, pkgID, err := tx.GrainAppInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, uint32(2), version)
	assert.Equal(t, types.ID[database.Package]("pkg_v2"), pkgID)
}

func TestUpdateWritesBackupBeforeSwitch(t *testing.T) {
	db := openTestDB(t)
	cred := seedUpdateFixture(t, db, 0)
	dir := redirectGrainsDir(t)
	backups := redirectBackupsDir(t)
	makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	ok, message, err := callUpdateApp(t, restartController(t, db, srv, cred))
	require.NoError(t, err)
	require.True(t, ok, message)

	entries, err := os.ReadDir(backups)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	require.Len(t, names, 1, "the update must write exactly one backup")
	assert.Contains(t, names[0], "grain123-")
	assert.True(t, strings.HasSuffix(names[0], ".zip"))

	body, err := os.ReadFile(filepath.Join(backups, names[0]))
	require.NoError(t, err)
	_, files := readBackupZip(t, body)
	require.Contains(t, files, "metadata")
	info := parseBackupMetadata(t, files["metadata"])
	assert.Equal(t, uint32(1), info.AppVersion(),
		"the backup must describe the version the grain ran before the update")
	assert.Equal(t, []byte("precious"), files["var/data"],
		"the backup must contain the grain's data")
}

// TestUpdateStopsContainerFirst swaps the package-switch seam for one that
// asserts the container is already gone, proving the ordering.
func TestUpdateStopsContainerFirst(t *testing.T) {
	db := openTestDB(t)
	cred := seedUpdateFixture(t, db, 0)
	redirectGrainsDir(t)
	redirectBackupsDir(t)

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	oldSwitcher := grainPackageSwitcher
	grainPackageSwitcher = func(tx database.Tx, grainID types.GrainID, pkgID types.ID[database.Package]) error {
		running := false
		srv.state.With(func(st *serverState) {
			_, running = st.containers.containersByGrainID[grainID]
		})
		assert.False(t, running,
			"the container must be stopped before packageId changes")
		return tx.SetGrainPackage(grainID, pkgID)
	}
	t.Cleanup(func() { grainPackageSwitcher = oldSwitcher })

	ok, message, err := callUpdateApp(t, restartController(t, db, srv, cred))
	require.NoError(t, err)
	require.True(t, ok, message)

	srv.state.With(func(st *serverState) {
		_, running := st.containers.containersByGrainID["grain123"]
		assert.False(t, running)
	})
}

const (
	mediaWikiOldAppID = "p04q48xd2kgkystkrda5n77kdns6u569wnactgh904tf7s3vev70"
	mediaWikiNewAppID = "yzsw82ka30zwtv4xvq6pkm71zdz19rwx7dgm5qvm5hvjudq8g0a0"
)

// seedReplacementFixture installs an old MediaWiki package (v1) with Alice's
// grain on it, plus a v2 package signed with the replacement app ID owned by
// owner ("" = global).
func seedReplacementFixture(t *testing.T, db database.DB, owner types.AccountID) types.Credential {
	t.Helper()
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addUpdatePackage(t, tx, "pkg_old", mediaWikiOldAppID, 1, 0, "")
	addUpdatePackage(t, tx, "pkg_new", mediaWikiNewAppID, 2, 0, owner)
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123",
		PkgID:   "pkg_old",
		OwnerID: "id_alice",
		Title:   "Wiki",
	}))
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())
	return cred
}

// TestUpdateAppSwitchesToReplacementPackage covers M8-01 R3: updateApp finds
// the replacement package through the alias table and switches the grain to
// it, leaving stored app IDs untouched.
func TestUpdateAppSwitchesToReplacementPackage(t *testing.T) {
	db := openTestDB(t)
	cred := seedReplacementFixture(t, db, "")
	dir := redirectGrainsDir(t)
	redirectBackupsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	ok, message, err := callUpdateApp(t, restartController(t, db, srv, cred))
	require.NoError(t, err)
	require.True(t, ok, message)
	assert.Contains(t, message, "updated from v1 to v2")

	tx := beginTestTx(t, db)
	_, version, pkgID, err := tx.GrainAppInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, uint32(2), version)
	assert.Equal(t, types.ID[database.Package]("pkg_new"), pkgID)

	oldPkg, _, err := tx.PackageByID("pkg_old")
	require.NoError(t, err)
	assert.Equal(t, mediaWikiOldAppID, oldPkg.AppID,
		"the old package row keeps its historical app ID")
	newPkg, _, err := tx.PackageByID("pkg_new")
	require.NoError(t, err)
	assert.Equal(t, mediaWikiNewAppID, newPkg.AppID,
		"the replacement package row keeps its app ID")

	data, err := os.ReadFile(filepath.Join(grainDir, "sandbox", "data"))
	require.NoError(t, err)
	assert.Equal(t, []byte("precious"), data, "the grain's var/ data survives")
}

// TestUpdateAppRespectsReplacementVisibility covers M8-01 R5/M1-07: another
// user's private replacement package is not an update target, while a global
// one is visible to everyone and an admin sees every package.
func TestUpdateAppRespectsReplacementVisibility(t *testing.T) {
	t.Run("other user's private replacement is not offered", func(t *testing.T) {
		db := openTestDB(t)
		cred := seedReplacementFixture(t, db, "id_bob")
		redirectGrainsDir(t)
		redirectBackupsDir(t)

		tx := beginTestTx(t, db)
		addTestAccount(t, tx, "id_bob")
		require.NoError(t, tx.Commit())

		srv, _ := newTestServer(t, db)
		t.Cleanup(srv.Release)

		ok, message, err := callUpdateApp(t, restartController(t, db, srv, cred))
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "already up to date", message)

		tx = beginTestTx(t, db)
		_, version, pkgID, err := tx.GrainAppInfo("grain123")
		require.NoError(t, err)
		assert.Equal(t, uint32(1), version)
		assert.Equal(t, types.ID[database.Package]("pkg_old"), pkgID)
	})

	t.Run("global replacement is visible", func(t *testing.T) {
		db := openTestDB(t)
		cred := seedReplacementFixture(t, db, "")
		redirectGrainsDir(t)
		redirectBackupsDir(t)

		srv, _ := newTestServer(t, db)
		t.Cleanup(srv.Release)

		ok, message, err := callUpdateApp(t, restartController(t, db, srv, cred))
		require.NoError(t, err)
		require.True(t, ok, message)

		tx := beginTestTx(t, db)
		_, _, pkgID, err := tx.GrainAppInfo("grain123")
		require.NoError(t, err)
		assert.Equal(t, types.ID[database.Package]("pkg_new"), pkgID)
	})

	t.Run("admin sees another user's private replacement", func(t *testing.T) {
		db := openTestDB(t)
		seedReplacementFixture(t, db, "id_bob")
		redirectGrainsDir(t)
		redirectBackupsDir(t)

		tx := beginTestTx(t, db)
		addTestAccount(t, tx, "id_bob")
		adminCred := addTestAccountWithCredential(t, tx, "id_admin", types.RoleAdmin)
		require.NoError(t, tx.Commit())

		srv, _ := newTestServer(t, db)
		t.Cleanup(srv.Release)

		ok, message, err := callUpdateApp(t, restartController(t, db, srv, adminCred))
		require.NoError(t, err)
		require.True(t, ok, message)

		tx = beginTestTx(t, db)
		_, _, pkgID, err := tx.GrainAppInfo("grain123")
		require.NoError(t, err)
		assert.Equal(t, types.ID[database.Package]("pkg_new"), pkgID)
	})
}

func TestUpdateNotOwner(t *testing.T) {
	db := openTestDB(t)
	seedUpdateFixture(t, db, 0)
	redirectGrainsDir(t)
	redirectBackupsDir(t)

	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, _, err := callUpdateApp(t, restartController(t, db, srv, bobCred))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no access to grain")
}

// recordedUpdate is the subset of UiView's update fields the sync sets.
type recordedUpdate struct {
	AppVersion       uint32
	UpdateAvailable  bool
	UpdateAppVersion uint32
	UpdateUpgradable bool
}

// updateStateRecorder is a collection.Pusher that records the update fields the
// keyring sync puts on each UiView.
type updateStateRecorder struct {
	mu      sync.Mutex
	updates []recordedUpdate
}

func (r *updateStateRecorder) Upsert(_ context.Context, p collection.Pusher_upsert) error {
	kv := p.Args()
	viewPtr, err := kv.Value()
	if err != nil {
		return err
	}
	view := external.UiView{}.DecodeFromPtr(viewPtr)
	r.mu.Lock()
	r.updates = append(r.updates, recordedUpdate{
		AppVersion:       view.AppVersion(),
		UpdateAvailable:  view.UpdateAvailable(),
		UpdateAppVersion: view.UpdateAppVersion(),
		UpdateUpgradable: view.UpdateUpgradable(),
	})
	r.mu.Unlock()
	return nil
}

func (r *updateStateRecorder) Remove(context.Context, collection.Pusher_remove) error { return nil }
func (r *updateStateRecorder) Clear(context.Context, collection.Pusher_clear) error   { return nil }
func (r *updateStateRecorder) Ready(context.Context, collection.Pusher_ready) error   { return nil }

// TestKeyringSyncCarriesUpdateState proves the shell-facing contract: the
// grain list's UiView says which version the grain runs, that an update
// exists, and whether it can be applied.
func TestKeyringSyncCarriesUpdateState(t *testing.T) {
	db := openTestDB(t)
	cred := seedUpdateFixture(t, db, 0)

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	rec := &updateStateRecorder{}
	puller := collection.Puller_ServerToClient(viewsPuller{externalApiImpl: externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
		sessionStore: store,
	}})
	defer puller.Release()

	fut, rel := puller.Sync(context.Background(), func(p collection.Puller_sync_Params) error {
		return p.SetInto(collection.Pusher_ServerToClient(rec))
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.Len(t, rec.updates, 1)
	update := rec.updates[0]
	assert.Equal(t, uint32(1), update.AppVersion)
	assert.True(t, update.UpdateAvailable)
	assert.Equal(t, uint32(2), update.UpdateAppVersion)
	assert.True(t, update.UpdateUpgradable)
}
