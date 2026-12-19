package database

import (
	"database/sql"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
)

// testManifest builds a manifest with the given app version fields. Only the
// fields AddPackage inspects are populated.
func testManifest(t *testing.T, appVersion, minUpgradableAppVersion uint32) spk.Manifest {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	manifest.SetAppVersion(appVersion)
	manifest.SetMinUpgradableAppVersion(minUpgradableAppVersion)
	return manifest
}

func TestAddPackageStoresAppMetadata(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		before := time.Now().Add(-time.Second)
		require.NoError(t, tx.AddPackage(Package{
			ID:          "pkg1",
			AppID:       "app1",
			Owner:       "id_alice",
			InstallTime: time.Now(),
			Manifest:    testManifest(t, 7, 3),
		}))

		pkg, ready, err := tx.PackageByID("pkg1")
		require.NoError(t, err)
		assert.False(t, ready)
		assert.Equal(t, "app1", pkg.AppID)
		assert.Equal(t, uint32(7), pkg.AppVersion,
			"appVersion must be copied from the manifest")
		assert.Equal(t, uint32(3), pkg.MinUpgradableAppVersion)
		assert.Equal(t, types.AccountID("id_alice"), pkg.Owner)
		assert.False(t, pkg.InstallTime.Before(before),
			"installTime round-trips")
	})
}

// TestAddPackageZeroInstallTime covers imported rows: a zero InstallTime is
// stored as NULL and read back as the zero value, not as 1970.
func TestAddPackageZeroInstallTime(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		require.NoError(t, tx.AddPackage(Package{
			ID:       "pkg1",
			Manifest: testManifest(t, 1, 0),
		}))
		pkg, _, err := tx.PackageByID("pkg1")
		require.NoError(t, err)
		assert.True(t, pkg.InstallTime.IsZero())
	})
}

// TestAddPackageReinstallFillsAppId covers the upgrade path for rows written
// before M1-06: reinstalling the same package must fill in the app id rather
// than leaving the unknown value in place.
func TestAddPackageReinstallFillsAppId(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		manifest := testManifest(t, 7, 3)
		require.NoError(t, tx.AddPackage(Package{ID: "pkg1", Manifest: manifest}))
		first, _, err := tx.PackageByID("pkg1")
		require.NoError(t, err)
		require.Equal(t, "", first.AppID)

		require.NoError(t, tx.AddPackage(Package{
			ID:       "pkg1",
			AppID:    "app1",
			Manifest: manifest,
		}))
		second, _, err := tx.PackageByID("pkg1")
		require.NoError(t, err)
		assert.Equal(t, "app1", second.AppID)
		assert.Equal(t, first.InstallTime, second.InstallTime,
			"reinstall keeps the original install time")
	})
}

// TestGlobalPackages covers M11-02b R1: the global-install scope sees only
// globally installed rows (NULL owner), never per-user packages.
func TestGlobalPackages(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-global", AppID: "app1", Manifest: testManifest(t, 5, 0),
		}))
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-alice", AppID: "app1", Owner: "id_alice",
			Manifest: testManifest(t, 7, 0),
		}))
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-bob", AppID: "app2", Owner: "id_bob",
			Manifest: testManifest(t, 2, 0),
		}))

		global, err := tx.GlobalPackages()
		require.NoError(t, err)
		require.Len(t, global, 1)
		assert.Equal(t, types.ID[Package]("pkg-global"), global[0].ID)
		assert.Equal(t, types.AccountID(""), global[0].Owner)

		visible, err := tx.AccountPackages("id_alice")
		require.NoError(t, err)
		require.Len(t, visible, 2)
	})
}

func TestPackagesByAppIdAndNewest(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-old", AppID: "app1", Manifest: testManifest(t, 3, 1),
		}))
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-new", AppID: "app1", Manifest: testManifest(t, 5, 3),
		}))
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-other", AppID: "app2", Manifest: testManifest(t, 9, 0),
		}))

		pkgs, err := tx.PackagesByAppId("app1")
		require.NoError(t, err)
		require.Len(t, pkgs, 2)
		assert.Equal(t, types.ID[Package]("pkg-new"), pkgs[0].ID,
			"newest version comes first")
		assert.Equal(t, types.ID[Package]("pkg-old"), pkgs[1].ID)

		newest, err := tx.NewestPackageForApp("app1")
		require.NoError(t, err)
		assert.Equal(t, types.ID[Package]("pkg-new"), newest.ID)
		assert.Equal(t, uint32(5), newest.AppVersion)

		other, err := tx.NewestPackageForApp("app2")
		require.NoError(t, err)
		assert.Equal(t, types.ID[Package]("pkg-other"), other.ID)

		_, err = tx.NewestPackageForApp("app-unknown")
		assert.ErrorIs(t, err, ErrNoSuchPackage)

		none, err := tx.PackagesByAppId("app-unknown")
		require.NoError(t, err)
		assert.Empty(t, none)
	})
}

func TestPackagesWithoutAppId(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-known", AppID: "app1", Manifest: testManifest(t, 1, 0),
		}))
		require.NoError(t, tx.AddPackage(Package{
			ID: "pkg-legacy", Manifest: testManifest(t, 2, 0),
		}))

		pkgs, err := tx.PackagesWithoutAppId()
		require.NoError(t, err)
		require.Len(t, pkgs, 1)
		assert.Equal(t, types.ID[Package]("pkg-legacy"), pkgs[0].ID)
	})
}

func TestCountGrainsForPackageCountsTrashed(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		require.NoError(t, tx.AddPackage(Package{ID: "pkg1", Manifest: testManifest(t, 1, 0)}))
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain-live", PkgID: "pkg1", OwnerID: "id_a", Title: "live",
		}))
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain-trash", PkgID: "pkg1", OwnerID: "id_a", Title: "trash",
		}))
		require.NoError(t, tx.TrashGrain("grain-trash", time.Now()))

		n, err := tx.CountGrainsForPackage("pkg1")
		require.NoError(t, err)
		assert.Equal(t, 2, n, "trashed grains still reference the package")
	})
}

func TestDeletePackageRefusesInUse(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		require.NoError(t, tx.AddPackage(Package{ID: "pkg1", Manifest: testManifest(t, 1, 0)}))
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain1", PkgID: "pkg1", OwnerID: "id_a", Title: "g",
		}))

		err := tx.DeletePackage("pkg1")
		assert.ErrorIs(t, err, ErrPackageInUse)
		assert.Contains(t, err.Error(), "1 grain")

		_, _, err = tx.PackageByID("pkg1")
		assert.NoError(t, err, "the refused delete must leave the row intact")
	})
}

func TestDeletePackageRemovesRow(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		require.NoError(t, tx.AddPackage(Package{ID: "pkg1", Manifest: testManifest(t, 1, 0)}))
		require.NoError(t, tx.DeletePackage("pkg1"))

		_, _, err := tx.PackageByID("pkg1")
		assert.ErrorIs(t, err, sql.ErrNoRows)
	})
}

func TestDeletePackageMissing(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		assert.ErrorIs(t, tx.DeletePackage("pkg-nope"), ErrNoSuchPackage)
	})
}
