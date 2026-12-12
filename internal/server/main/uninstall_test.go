package servermain

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// seedPackage inserts a ready package owned by owner ("" means global) and
// creates its directory, so an uninstall has something to remove.
func seedPackage(
	t *testing.T,
	db database.DB,
	owner types.AccountID,
	pkgID types.ID[database.Package],
) database.Package {
	t.Helper()
	pkg := database.Package{
		ID:       pkgID,
		AppID:    "app-" + string(pkgID),
		Owner:    owner,
		Manifest: testManifest(t, 1),
	}
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddPackage(pkg))
	require.NoError(t, tx.ReadyPackage(pkgID))
	require.NoError(t, tx.Commit())
	require.NoError(t, os.MkdirAll(filepath.Join(packagesDir, string(pkgID)), 0700))
	return pkg
}

// seedUninstallGrain inserts a grain for pkgID, trashed or live. It is named
// apart from server_test.go's seedGrain, which seeds a shared fixture.
func seedUninstallGrain(
	t *testing.T,
	db database.DB,
	pkgID types.ID[database.Package],
	grainID types.GrainID,
	owner types.AccountID,
	trashed bool,
) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: grainID,
		PkgID:   pkgID,
		OwnerID: owner,
		Title:   "grain " + string(grainID),
	}))
	if trashed {
		require.NoError(t, tx.TrashGrain(grainID, time.Now()))
	}
	require.NoError(t, tx.Commit())
}

// callUninstall drives the UserSession.uninstallPackage RPC through a real
// client, so the server's role and ownership checks are exercised.
func callUninstall(
	t *testing.T,
	us userSessionImpl,
	pkgID types.ID[database.Package],
) (ok bool, reason string, err error) {
	t.Helper()
	sess := external.UserSession_ServerToClient(us)
	defer sess.Release()

	fut, rel := sess.UninstallPackage(context.Background(),
		func(p external.UserSession_uninstallPackage_Params) error {
			return p.SetId(string(pkgID))
		})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return false, "", err
	}
	reason, err = res.Reason()
	if err != nil {
		return res.Ok(), "", err
	}
	return res.Ok(), reason, nil
}

func TestUninstallRemovesRowAndDir(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)

	pkgID := types.ID[database.Package]("pkg_alice")
	seedPackage(t, db, "id_alice", pkgID)

	ok, reason, err := callUninstall(t, testUserSession(srv, store, cred), pkgID)
	require.NoError(t, err)
	require.True(t, ok, "uninstall must succeed: %s", reason)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, _, err = tx.PackageByID(pkgID)
	assert.ErrorIs(t, err, sql.ErrNoRows,
		"the package row must be gone")

	_, err = os.Stat(filepath.Join(packagesDir, string(pkgID)))
	assert.True(t, os.IsNotExist(err), "the package directory must be removed")
}

func TestUninstallBlockedByGrains(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)

	pkgID := types.ID[database.Package]("pkg_alice")
	seedPackage(t, db, "id_alice", pkgID)
	seedUninstallGrain(t, db, pkgID, "grain1", "id_alice", false)

	ok, reason, err := callUninstall(t, testUserSession(srv, store, cred), pkgID)
	require.NoError(t, err)
	assert.False(t, ok, "a package with a live grain must not be uninstalled")
	assert.Contains(t, reason, "1 grain", "the reason names the blocking count")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, _, err = tx.PackageByID(pkgID)
	assert.NoError(t, err, "a refused uninstall must leave the row intact")
}

// TestUninstallBlockedByTrashedGrain is the M1-09 pitfall made concrete: a
// trashed grain can still be restored, so it keeps its package installed even
// though it is not in the live grain list.
func TestUninstallBlockedByTrashedGrain(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)

	pkgID := types.ID[database.Package]("pkg_alice")
	seedPackage(t, db, "id_alice", pkgID)
	seedUninstallGrain(t, db, pkgID, "grain1", "id_alice", true)

	ok, reason, err := callUninstall(t, testUserSession(srv, store, cred), pkgID)
	require.NoError(t, err)
	assert.False(t, ok, "a package used only by a trashed grain must not be uninstalled")
	assert.Contains(t, reason, "1 grain")
}

func TestUninstallForeignPackageRejected(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "bob"}
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, cred)

	pkgID := types.ID[database.Package]("pkg_alice")
	seedPackage(t, db, "id_alice", pkgID)

	ok, _, err := callUninstall(t, testUserSession(srv, store, cred), pkgID)
	require.NoError(t, err, "an authorization refusal is a normal outcome")
	assert.False(t, ok, "another user's private package must not be uninstalled")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, _, err = tx.PackageByID(pkgID)
	assert.NoError(t, err, "the foreign package must be untouched")
}

// TestUninstallGlobalRequiresAdmin covers the legacy-import case: imported
// packages are global (owner ""), so only an admin may uninstall them.
func TestUninstallGlobalRequiresAdmin(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)

	userCred := types.Credential{Type: "dev", ScopedID: "bob"}
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, userCred)
	adminCred := types.Credential{Type: "dev", ScopedID: "admin"}
	addTestAccountWithRole(t, db, "id_admin", types.RoleAdmin, adminCred)

	pkgID := types.ID[database.Package]("pkg_global")
	seedPackage(t, db, "", pkgID)

	ok, reason, err := callUninstall(t, testUserSession(srv, store, userCred), pkgID)
	require.NoError(t, err)
	assert.False(t, ok, "a non-admin must not uninstall a global package")
	assert.Contains(t, reason, "admin")

	tx, err := db.Begin()
	require.NoError(t, err)
	_, _, err = tx.PackageByID(pkgID)
	require.NoError(t, err, "the refused uninstall must leave the row intact")
	require.NoError(t, tx.Rollback())

	ok, _, err = callUninstall(t, testUserSession(srv, store, adminCred), pkgID)
	require.NoError(t, err)
	assert.True(t, ok, "an admin may uninstall a global package")
}

func TestUninstallMissingPackage(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)

	ok, reason, err := callUninstall(
		t, testUserSession(srv, store, cred), "pkg-nope")
	require.NoError(t, err, "an unknown id is a refusal, not an RPC error")
	assert.False(t, ok)
	assert.NotEmpty(t, reason)
}
