package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// addVersionedPackage installs a ready package for appID at the given version.
// owner "" makes it a global package; otherwise it is private to that account.
func addVersionedPackage(
	t *testing.T,
	tx Tx,
	id types.ID[Package],
	appID string,
	appVersion, minUpgradable uint32,
	owner types.AccountID,
) {
	t.Helper()
	require.NoError(t, tx.AddPackage(Package{
		ID:       id,
		AppID:    appID,
		Owner:    owner,
		Manifest: testManifest(t, appVersion, minUpgradable),
	}))
	require.NoError(t, tx.ReadyPackage(id))
}

func TestUpdatableGrainsFindsNewerVersion(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg_v1", "app1", 1, 0, "id_alice")
		addVersionedPackage(t, tx, "pkg_v2", "app1", 2, 0, "id_alice")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_v1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))

		updates, err := tx.UpdatableGrains("id_alice")
		require.NoError(t, err)
		require.Len(t, updates, 1)
		update := updates[0]
		assert.Equal(t, types.GrainID("grain1"), update.GrainID)
		assert.Equal(t, "Docs", update.Title)
		assert.Equal(t, "app1", update.AppID)
		assert.Equal(t, uint32(1), update.FromVersion)
		assert.Equal(t, uint32(2), update.ToVersion)
		assert.Equal(t, types.ID[Package]("pkg_v2"), update.ToPackageID)
		assert.True(t, update.Upgradable)
	})
}

// TestUpdatableGrainsUsesAppIdReplacement covers M8-01: a grain running a
// package with an old app ID is offered an update to a visible package signed
// with the replacement app ID from Sandstorm's table.
func TestUpdatableGrainsUsesAppIdReplacement(t *testing.T) {
	const (
		mediaWikiOld = "p04q48xd2kgkystkrda5n77kdns6u569wnactgh904tf7s3vev70"
		mediaWikiNew = "yzsw82ka30zwtv4xvq6pkm71zdz19rwx7dgm5qvm5hvjudq8g0a0"
	)
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg_old", mediaWikiOld, 1, 0, "")
		addVersionedPackage(t, tx, "pkg_new", mediaWikiNew, 2, 0, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_old",
			OwnerID: "id_alice",
			Title:   "Wiki",
		}))

		updates, err := tx.UpdatableGrains("id_alice")
		require.NoError(t, err)
		require.Len(t, updates, 1)
		update := updates[0]
		assert.Equal(t, types.GrainID("grain1"), update.GrainID)
		assert.Equal(t, mediaWikiOld, update.AppID,
			"the grain's stored app ID is reported unchanged")
		assert.Equal(t, uint32(1), update.FromVersion)
		assert.Equal(t, uint32(2), update.ToVersion)
		assert.Equal(t, types.ID[Package]("pkg_new"), update.ToPackageID)
		assert.True(t, update.Upgradable)
	})
}

func TestUpdatableGrainsIgnoresSameVersion(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg1", "app1", 5, 0, "")
		// A second package with the same version (a rebuild) is not an
		// update: version comparison is what the shell reports.
		addVersionedPackage(t, tx, "pkg1b", "app1", 5, 0, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))

		updates, err := tx.UpdatableGrains("id_alice")
		require.NoError(t, err)
		assert.Empty(t, updates)
	})
}

func TestUpdatableGrainsReflectsMinUpgradable(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg_v1", "app1", 1, 0, "")
		addVersionedPackage(t, tx, "pkg_v2", "app1", 2, 2, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_v1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))

		updates, err := tx.UpdatableGrains("id_alice")
		require.NoError(t, err)
		require.Len(t, updates, 1)
		assert.False(t, updates[0].Upgradable,
			"v2 requires at least v2 but the grain runs v1")
	})
}

// TestUpdatableGrainsSkipsEmptyAppID is the M1-08 legacy-import guard: rows
// whose appId is unknown must not match each other, or every imported app
// would appear to be an upgrade of every other one.
func TestUpdatableGrainsSkipsEmptyAppID(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg_a", "", 1, 0, "")
		addVersionedPackage(t, tx, "pkg_b", "", 9, 0, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_a",
			OwnerID: "id_alice",
			Title:   "Imported",
		}))

		updates, err := tx.UpdatableGrains("id_alice")
		require.NoError(t, err)
		assert.Empty(t, updates,
			"two legacy packages with no appId are not versions of one app")
	})
}

func TestUpdatableGrainsSkipsTrashed(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg_v1", "app1", 1, 0, "")
		addVersionedPackage(t, tx, "pkg_v2", "app1", 2, 0, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_v1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))
		require.NoError(t, tx.TrashGrain("grain1", time.Now()))

		updates, err := tx.UpdatableGrains("id_alice")
		require.NoError(t, err)
		assert.Empty(t, updates, "a trashed grain must not be offered an update")
	})
}

// TestUpdatableGrainsPackageVisibility covers the M1-07 rule: a private newer
// package is invisible to other users, and an admin sees it.
func TestUpdatableGrainsPackageVisibility(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addTestAccount(t, tx, "id_bob")
		require.NoError(t, tx.AddAccount(NewAccount{
			ID:      "id_admin",
			Role:    types.RoleAdmin,
			Profile: testProfile(t, "Admin", "admin"),
		}))
		// v1 is global; v2 is Bob's private install of the same app.
		addVersionedPackage(t, tx, "pkg_v1", "app1", 1, 0, "")
		addVersionedPackage(t, tx, "pkg_v2", "app1", 2, 0, "id_bob")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_v1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))
		// The admin's grain list is also keyring-scoped; give them a shared
		// entry so this exercises package visibility, not keyring membership.
		require.NoError(t, tx.AccountKeyring("id_admin").AttachGrain("grain1", nil))

		updates, err := tx.UpdatableGrains("id_alice")
		require.NoError(t, err)
		assert.Empty(t, updates,
			"another user's private package is not an update target")

		updates, err = tx.UpdatableGrains("id_admin")
		require.NoError(t, err)
		require.Len(t, updates, 1)
		assert.Equal(t, types.ID[Package]("pkg_v2"), updates[0].ToPackageID)
	})
}

// TestUpdatableGrainsScopedToKeyring: a grain the account cannot see must not
// appear, even if its app has a newer visible version.
func TestUpdatableGrainsScopedToKeyring(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addTestAccount(t, tx, "id_bob")
		addVersionedPackage(t, tx, "pkg_v1", "app1", 1, 0, "")
		addVersionedPackage(t, tx, "pkg_v2", "app1", 2, 0, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_v1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))

		updates, err := tx.UpdatableGrains("id_bob")
		require.NoError(t, err)
		assert.Empty(t, updates, "Bob has no keyring entry for Alice's grain")
	})
}

func TestGrainAppInfo(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg_v1", "app1", 3, 1, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_v1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))

		appID, version, pkgID, err := tx.GrainAppInfo("grain1")
		require.NoError(t, err)
		assert.Equal(t, "app1", appID)
		assert.Equal(t, uint32(3), version)
		assert.Equal(t, types.ID[Package]("pkg_v1"), pkgID)

		_, _, _, err = tx.GrainAppInfo("nosuchgrain")
		assert.ErrorIs(t, err, ErrNoSuchGrain)
	})
}

func TestSetGrainPackage(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestAccount(t, tx, "id_alice")
		addVersionedPackage(t, tx, "pkg_v1", "app1", 1, 0, "")
		addVersionedPackage(t, tx, "pkg_v2", "app1", 2, 0, "")
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1",
			PkgID:   "pkg_v1",
			OwnerID: "id_alice",
			Title:   "Docs",
		}))

		require.NoError(t, tx.SetGrainPackage("grain1", "pkg_v2"))
		_, version, pkgID, err := tx.GrainAppInfo("grain1")
		require.NoError(t, err)
		assert.Equal(t, uint32(2), version)
		assert.Equal(t, types.ID[Package]("pkg_v2"), pkgID)

		assert.ErrorIs(t, tx.SetGrainPackage("nosuchgrain", "pkg_v2"),
			ErrNoSuchGrain)
		assert.ErrorIs(t, tx.SetGrainPackage("grain1", "nosuchpkg"),
			ErrNoSuchPackage)
	})
}
