package servermain

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// writeManifestFile writes a framed capnp manifest to path, the way Sandstorm
// stores it in an installed package directory.
func writeManifestFile(t *testing.T, path string, manifest spk.Manifest) {
	t.Helper()
	msg := manifest.Segment().Message()
	var buf bytes.Buffer
	require.NoError(t, capnp.NewEncoder(&buf).Encode(msg))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0600))
}

func TestInstallStoresPackageAppMetadata(t *testing.T) {
	spkPath := testAppSPK(t)
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)
	us := testUserSession(srv, store, cred)

	id := installTestApp(t, us, spkPath)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	pkg, ready, err := tx.PackageByID(types.ID[database.Package](id))
	require.NoError(t, err)
	require.True(t, ready)

	// cmd/test-app/sandstorm-pkgdef.capnp declares this app id. It is stored
	// in Sandstorm's base32 text form, which is what imports and backups use.
	assert.Equal(t,
		"a7nsvn9e01j96upsf9nemw39ggw6dst2nf8zg6fqfqv6u1gjc64h",
		pkg.AppID,
	)
	assert.Equal(t, types.AccountID("id_alice"), pkg.Owner,
		"the installing account is recorded")
	assert.WithinDuration(t, time.Now(), pkg.InstallTime, time.Minute)
}

func TestInstallRejectsIncompatibleApiVersion(t *testing.T) {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	manifest.SetMinApiVersion(SupportedApiVersion + 1)

	err = checkApiVersion(manifest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "API version",
		"the error must name the API version ranges")

	_, seg = capnp.NewSingleSegmentMessage(nil)
	compatible, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	assert.NoError(t, checkApiVersion(compatible),
		"a manifest declaring the supported range must be accepted")
}

func TestBackfillFillsVersions(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)

	// A pre-M1-06 row: the manifest is stored, but there is no appId and
	// the version columns are zero.
	tx, err := db.Begin()
	require.NoError(t, err)
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oldManifest, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkg-legacy",
		Manifest: oldManifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg-legacy"))
	require.NoError(t, tx.Commit())

	// The manifest on disk is what the backfill reads.
	_, seg = capnp.NewSingleSegmentMessage(nil)
	diskManifest, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	diskManifest.SetAppVersion(9)
	diskManifest.SetMinUpgradableAppVersion(4)
	writeManifestFile(t,
		filepath.Join(packagesDir, "pkg-legacy", "sandstorm-manifest"),
		diskManifest,
	)

	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{
		Level: slog.LevelWarn,
	}))
	require.NoError(t, backfillPackageMetadata(db, log))

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	pkg, _, err := tx.PackageByID("pkg-legacy")
	require.NoError(t, err)
	assert.Equal(t, uint32(9), pkg.AppVersion,
		"the version comes from the manifest on disk")
	assert.Equal(t, uint32(4), pkg.MinUpgradableAppVersion)
	assert.Equal(t, "", pkg.AppID,
		"the app id is not recoverable from the manifest")

	assert.Contains(t, logBuf.String(), "pkg-legacy",
		"the warning names the package that cannot be updated")
	assert.Contains(t, logBuf.String(), "reinstalled")
}
