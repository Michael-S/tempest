package legacy

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"zenhack.net/go/tempest/capnp/identity"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/database/legacy/fixturegen"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// TestImportUserProfileRoundTrip covers the M3-03 legacy-parity mapping:
// Sandstorm's profile.name/profile.handle/profile.pronoun land in the
// accounts.profile capnp Profile, so a migrated user keeps their identity.
func TestImportUserProfileRoundTrip(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":       "acc1",
		"type":      "account",
		"signupKey": "key1",
		"profile": bson.M{
			"name":    "Alice Smith",
			"handle":  "alice_smith",
			"pronoun": "female",
		},
	})
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	profile, err := tx.AccountProfile("acc1")
	require.NoError(t, err)
	dn, err := profile.DisplayName()
	require.NoError(t, err)
	name, err := dn.DefaultText()
	require.NoError(t, err)
	assert.Equal(t, "Alice Smith", name)
	handle, err := profile.PreferredHandle()
	require.NoError(t, err)
	assert.Equal(t, "alice_smith", handle)
	assert.Equal(t, identity.Profile_Pronouns_female, profile.Pronouns())
	assert.False(t, profile.HasPicture(),
		"Sandstorm profile pictures are not imported; the importer has no StaticAssets/GridFS mapping yet")
}

// TestImportLeavesAccountsEnabled covers M3-07b's parity note: Sandstorm
// removes deleted users from the export and Tempest has no suspension state,
// so the importer never sets accounts.disabledAt. Even an account carrying a
// `suspended` object (a field Sandstorm uses for demo/suspension bookkeeping)
// imports as enabled; no admin block is inferred.
func TestImportLeavesAccountsEnabled(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":  "acc1",
		"type": "account",
		"profile": bson.M{
			"name":   "Alice Smith",
			"handle": "alice_smith",
		},
		"suspended": bson.M{
			"voluntary":  false,
			"willDelete": false,
		},
	})
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	disabled, err := tx.AccountDisabled("acc1")
	require.NoError(t, err)
	assert.False(t, disabled, "imported accounts must be able to log in")
}

// TestImportAccountsWantEmailNotifications covers M4-06b's parity note: a
// Sandstorm export records no per-user email-notification preference, so the
// importer leaves accounts.emailNotifications at its default and the migrated
// account receives digests until it opts out.
func TestImportAccountsWantEmailNotifications(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":  "acc1",
		"type": "account",
		"profile": bson.M{
			"name":   "Alice Smith",
			"handle": "alice_smith",
		},
	})
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	wants, err := tx.AccountWantsEmailNotifications("acc1")
	require.NoError(t, err)
	assert.True(t, wants, "an imported account keeps the column default (on)")
}

// importOK runs Import and fails the test on error, returning the summary.
func importOK(t *testing.T, sqlitePath, snapshotDir string) Summary {
	t.Helper()
	summary, err := Import(sqlitePath, snapshotDir, Options{})
	require.NoError(t, err)
	return summary
}

// writeCollection writes a Sandstorm-style BSON collection file: a sequence
// of little-endian uint32 length prefixes followed by that many bytes of
// BSON document.
func writeCollection(t *testing.T, dir, name string, docs ...bson.M) {
	t.Helper()
	var buf []byte
	for _, doc := range docs {
		raw, err := bson.Marshal(doc)
		require.NoError(t, err)
		var lenBuf [4]byte
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(raw)))
		buf = append(buf, lenBuf[:]...)
		buf = append(buf, raw...)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), buf, 0o644))
}

// writeManifest writes a framed capnp manifest for a fake installed package
// into the apps directory, so importPackages can read it.
func writeManifest(t *testing.T, apps, id string, appVersion, minUpgradable uint32) {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	manifest.SetAppVersion(appVersion)
	manifest.SetMinUpgradableAppVersion(minUpgradable)
	var buf bytes.Buffer
	require.NoError(t, capnp.NewEncoder(&buf).Encode(manifest.Segment().Message()))
	dir := filepath.Join(apps, id)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sandstorm-manifest"), buf.Bytes(), 0o600))
}

// importTestPackage makes the apps dir and the package document that a grain's
// packageId must reference. Foreign keys are enforced now, so a grain whose
// package has no row is rejected by the import; a real export always carries
// the package (and its unpacked manifest) alongside the grains.
func importTestPackage(t *testing.T, packageID string) bson.M {
	t.Helper()
	apps := t.TempDir()
	oldApps := appsDir
	appsDir = apps
	t.Cleanup(func() { appsDir = oldApps })
	writeManifest(t, apps, packageID, 1, 0)
	return bson.M{"_id": packageID}
}

// TestImportPackagesCarryAppIdentity covers the M1-06 legacy-parity mapping:
// the Mongo package document supplies appId and (when present) a timestamp,
// and the manifest on disk supplies the version columns. Two packages with
// different appIds must stay distinct, or updates and backups would confuse
// them.
func TestImportPackagesCarryAppIdentity(t *testing.T) {
	apps := t.TempDir()
	oldApps := appsDir
	appsDir = apps
	t.Cleanup(func() { appsDir = oldApps })

	writeManifest(t, apps, "pkgA", 3, 1)
	writeManifest(t, apps, "pkgB", 7, 0)

	createdAt := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users")
	writeCollection(t, snapshotDir, "packages",
		bson.M{"_id": "pkgA", "appId": "appA", "createdAt": createdAt},
		bson.M{"_id": "pkgB", "appId": "appB"},
	)
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	a, ready, err := tx.PackageByID("pkgA")
	require.NoError(t, err)
	assert.True(t, ready)
	assert.Equal(t, "appA", a.AppID)
	assert.Equal(t, uint32(3), a.AppVersion)
	assert.Equal(t, uint32(1), a.MinUpgradableAppVersion)
	assert.Equal(t, createdAt.Unix(), a.InstallTime.Unix(),
		"the Mongo document's createdAt is the install time")
	assert.Equal(t, types.AccountID(""), a.Owner,
		"Sandstorm packages are global")

	b, _, err := tx.PackageByID("pkgB")
	require.NoError(t, err)
	assert.Equal(t, "appB", b.AppID)
	assert.NotEqual(t, a.AppID, b.AppID)
	assert.Equal(t, uint32(7), b.AppVersion)
	assert.True(t, b.InstallTime.IsZero(),
		"a document with no timestamp leaves the install time unknown")

	// Sandstorm apps are server-wide, so imported packages have a NULL owner
	// and must be visible to an account the import did not create.
	freshPkgs, err := tx.CredentialPackages(types.Credential{
		Type:     "dev",
		ScopedID: "Newly Seeded Visitor",
	})
	require.NoError(t, err)
	freshIDs := make([]string, len(freshPkgs))
	for i, pkg := range freshPkgs {
		freshIDs[i] = string(pkg.ID)
	}
	assert.Contains(t, freshIDs, "pkgA")
	assert.Contains(t, freshIDs, "pkgB")
}

// TestImportPackagesWithoutAppIdNeverUpdate covers the M1-08 legacy-parity
// requirement: packages whose Mongo document had no appId are "unknown", and
// two unknown packages must not be treated as versions of one app. Otherwise
// every imported grain would show a spurious update to an unrelated app.
func TestImportPackagesWithoutAppIdNeverUpdate(t *testing.T) {
	apps := t.TempDir()
	oldApps := appsDir
	appsDir = apps
	t.Cleanup(func() { appsDir = oldApps })

	writeManifest(t, apps, "pkgOld", 1, 0)
	writeManifest(t, apps, "pkgOther", 9, 0)

	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":       "id_alice",
		"type":      "account",
		"signupKey": true,
		"profile":   bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages",
		bson.M{"_id": "pkgOld"},
		bson.M{"_id": "pkgOther"},
	)
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkgOld",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary := importOK(t, sqlitePath, snapshotDir)
	require.Len(t, summary.Warnings, 2,
		"a package without an appId is reported, not silently imported")
	for _, w := range summary.Warnings {
		assert.Contains(t, w, "no appId")
	}

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	for _, id := range []types.ID[database.Package]{"pkgOld", "pkgOther"} {
		pkg, _, err := tx.PackageByID(id)
		require.NoError(t, err)
		assert.Equal(t, "", pkg.AppID, "the snapshot had no appId")
	}

	updates, err := tx.UpdatableGrains("id_alice")
	require.NoError(t, err)
	assert.Empty(t, updates,
		"unknown app ids must never be matched to each other")
}

// TestImportOldAppIdBecomesUpdatable covers M8-01 R6: imported app IDs are not
// rewritten, but a grain whose imported package carries an old Sandstorm app
// ID is offered an update once a package signed with the replacement app ID is
// installed.
func TestImportOldAppIdBecomesUpdatable(t *testing.T) {
	const (
		mediaWikiOld = "p04q48xd2kgkystkrda5n77kdns6u569wnactgh904tf7s3vev70"
		mediaWikiNew = "yzsw82ka30zwtv4xvq6pkm71zdz19rwx7dgm5qvm5hvjudq8g0a0"
	)
	apps := t.TempDir()
	oldApps := appsDir
	appsDir = apps
	t.Cleanup(func() { appsDir = oldApps })

	writeManifest(t, apps, "pkgOld", 1, 0)
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":       "id_alice",
		"type":      "account",
		"signupKey": true,
		"profile":   bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", bson.M{
		"_id":   "pkgOld",
		"appId": mediaWikiOld,
	})
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkgOld",
		"title":     "Imported Wiki",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	oldPkg, _, err := tx.PackageByID("pkgOld")
	require.NoError(t, err)
	assert.Equal(t, mediaWikiOld, oldPkg.AppID,
		"the imported app ID must not be rewritten")

	// Install the replacement package into the imported database.
	_, seg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	manifest.SetAppVersion(2)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkgNew",
		AppID:    mediaWikiNew,
		Manifest: manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkgNew"))

	updates, err := tx.UpdatableGrains("id_alice")
	require.NoError(t, err)
	require.Len(t, updates, 1)
	assert.Equal(t, types.GrainID("grain123"), updates[0].GrainID)
	assert.Equal(t, types.ID[database.Package]("pkgNew"), updates[0].ToPackageID)
	assert.Equal(t, uint32(2), updates[0].ToVersion)
}

// TestImportGrainAttachIsIdempotent imports a grain and then re-attaches it
// to its owner (what happens when a share link is redeemed by the owner, or
// when attach() follows a sync()). The keyring entry must be updated in
// place, not duplicated: importGrains uses AddGrain, which calls
// Keyring.AttachGrain.
func TestImportGrainAttachIsIdempotent(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id": "id_alice", "type": "account", "signupKey": true,
		"profile": bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	// A second attach for the same owner must update the existing row.
	require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain123", nil))

	// One row means one entry: a duplicate keyring row would join twice and
	// produce two views here.
	views, err := tx.AccountKeyring("id_alice").AllUiViews()
	require.NoError(t, err)
	require.Equal(t, 1, len(views))
	assert.Equal(t, "Imported Grain", views[0].Grain.Title)
}

// TestImportGrainsAreLive covers the M1-02a legacy-parity requirement: the
// Sandstorm export drops trashed grains, so every imported grain must land
// with deletedAt NULL (live). If a future change starts setting deletedAt in
// importGrains, this fails.
func TestImportGrainsAreLive(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id": "id_alice", "type": "account", "signupKey": true,
		"profile": bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	var deletedAt sql.NullInt64
	require.NoError(t, sqlDB.QueryRow(
		`SELECT deletedAt FROM grains WHERE id = ?`, "grain123",
	).Scan(&deletedAt))
	assert.False(t, deletedAt.Valid, "imported grains must be live")
}

// TestImportedKeyringRowsMapOrRecordNoMapping covers M17-17's legacy-parity
// requirement: Sandstorm has no per-view keyring rows to import, so imported
// grains get only their owner's root view entry (with the new per-view columns
// filled) and no non-root views appear.
func TestImportedKeyringRowsMapOrRecordNoMapping(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id": "id_alice", "type": "account", "signupKey": true,
		"profile": bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	keyring := tx.AccountKeyring("id_alice")
	views, err := keyring.ViewsForAccount()
	require.NoError(t, err)
	require.Len(t, views, 1, "import creates only the owner's root view")
	root := views[0]
	assert.True(t, root.IsRoot)
	assert.Equal(t, "grain123", string(root.ID))
	assert.Equal(t, "grain123", string(root.GrainID))
	assert.Equal(t, "id_alice", string(root.AccountID))
	assert.Equal(t, "id_alice", string(root.GrainOwner))
	assert.Equal(t, "Imported Grain", root.Title)
	assert.False(t, root.ObjectID.IsValid())
	assert.NotZero(t, root.CreatedAt)

	nonRoot, err := keyring.Views()
	require.NoError(t, err)
	assert.Empty(t, nonRoot, "no per-view keyring rows are imported")
}

// TestImportGrainLimitsDefault covers M6-05a's legacy-parity note: Sandstorm
// has no per-grain cgroup limit fields, so grains.memoryMax/grains.cpuMax are
// left NULL and the imported grain uses the server-wide defaults.
func TestImportGrainLimitsDefault(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id": "id_alice", "type": "account", "signupKey": true,
		"profile": bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)
	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	mem, cpu, err := tx.GrainLimits("grain123")
	require.NoError(t, err)
	assert.Empty(t, mem, "memoryMax must stay NULL (server default) on import")
	assert.Empty(t, cpu, "cpuMax must stay NULL (server default) on import")
}

// TestImportGrainDiskQuotaDefault covers M6-05b's legacy-parity note:
// Sandstorm has no per-grain disk quota fields, so grains.diskQuota stays
// NULL (DISK_QUOTA_BYTES applies), the measured usage starts at 0 and not
// over quota, and no project id is assigned at import time.
func TestImportGrainDiskQuotaDefault(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id": "id_alice", "type": "account", "signupKey": true,
		"profile": bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)
	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rec, err := tx.GrainDisk("grain123")
	require.NoError(t, err)
	assert.Empty(t, rec.DiskQuota, "diskQuota must stay NULL (server default) on import")
	assert.Zero(t, rec.DiskUsed, "no measurement until the first size check")
	assert.False(t, rec.DiskOverQuota)
	assert.Zero(t, rec.ProjectID, "project id is assigned by the first disk-quota pass, not import")
}

// TestImportGrainStandbyDefault covers M17-10's legacy-parity note: Sandstorm
// has no per-grain standby timeout or disable setting, so
// grains.standbyTimeout and grains.standbyDisabled stay NULL and imported
// grains use the server-wide GRAIN_STANDBY_TIMEOUT / GRAIN_STANDBY_ENABLED
// defaults.
func TestImportGrainStandbyDefault(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id": "id_alice", "type": "account", "signupKey": true,
		"profile": bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)
	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	o, err := tx.GrainStandby("grain123")
	require.NoError(t, err)
	assert.Nil(t, o.TimeoutSeconds, "standbyTimeout must stay NULL (server default) on import")
	assert.Nil(t, o.Disabled, "standbyDisabled must stay NULL (server default) on import")
}

// TestImportPackageDeletionBlockedWhileGrainExists covers M1-09's legacy
// parity case: an imported app is global (owner NULL), so the server-side
// uninstall rule makes it admin-only, and the imported grain still counts as
// a use. The new DeletePackage check must see imported grains exactly like
// natively created ones, or an admin could uninstall an app whose imported
// grains would then be orphaned.
func TestImportPackageDeletionBlockedWhileGrainExists(t *testing.T) {
	apps := t.TempDir()
	oldApps := appsDir
	appsDir = apps
	t.Cleanup(func() { appsDir = oldApps })

	writeManifest(t, apps, "pkgImported", 2, 0)

	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":       "id_alice",
		"type":      "account",
		"signupKey": true,
		"profile":   bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages", bson.M{
		"_id":   "pkgImported",
		"appId": "appImported",
	})
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkgImported",
		"title":     "Imported Grain",
		"userId":    "id_alice",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	pkg, _, err := tx.PackageByID("pkgImported")
	require.NoError(t, err)
	assert.Equal(t, types.AccountID(""), pkg.Owner,
		"an imported package is global, so uninstalling it is admin-only")

	n, err := tx.CountGrainsForPackage("pkgImported")
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the imported grain still uses its package")

	err = tx.DeletePackage("pkgImported")
	assert.ErrorIs(t, err, database.ErrPackageInUse,
		"an imported grain must block deleting its package")
}

// TestImportOAuthCredentials covers M3-05's legacy-parity mapping: Sandstorm
// kept a user's Google and GitHub logins in services.google/services.github,
// keyed by the same identifiers Tempest's providers use (Google's subject, and
// GitHub's numeric user id). A migrated user must log back in to the same
// account, so the credential rows must match exactly.
func TestImportOAuthCredentials(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users",
		bson.M{
			"_id":              "id_google",
			"type":             "account",
			"signupKey":        true,
			"profile":          bson.M{"name": "Gee Owl", "handle": "gee"},
			"loginCredentials": []bson.M{{"id": "cred_google"}},
		},
		bson.M{
			"_id":  "cred_google",
			"type": "credential",
			"services": bson.M{
				"google": bson.M{
					"id":             "google-sub-1",
					"email":          "gee@example.com",
					"verified_email": true,
					"name":           "Gee Owl",
				},
			},
		},
		bson.M{
			"_id":              "id_github",
			"type":             "account",
			"signupKey":        true,
			"profile":          bson.M{"name": "Hub Cat", "handle": "hubcat"},
			"loginCredentials": []bson.M{{"id": "cred_github"}},
		},
		bson.M{
			"_id":  "cred_github",
			"type": "credential",
			"services": bson.M{
				// Meteor stores GitHub's id as a number, not a string.
				"github": bson.M{"id": int32(4242), "username": "hubcat"},
			},
		},
	)
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	got, err := tx.CredentialAccountID(types.Credential{
		Type:     types.GoogleCredential,
		ScopedID: "google-sub-1",
	})
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_google"), got,
		"the google credential must keep its subject, so the next login re-links")

	got, err = tx.CredentialAccountID(types.Credential{
		Type:     types.GitHubCredential,
		ScopedID: "4242",
	})
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_github"), got,
		"GitHub's numeric id must arrive as its decimal string, matching the provider")
}

// TestImportSignupKeysRedeem covers M3-02's legacy-parity requirement: a
// Sandstorm signupKeys document becomes an invite row keyed by
// sha256(_id), an unused key redeems successfully, and a used key does not.
// Sandstorm's key documents carry no role, creator, or timestamp; the role
// defaults to "user" (a signup key is what made a Sandstorm account a user),
// the first imported admin is the creator, and "used" is a boolean with no
// redeemer.
func TestImportSignupKeysRedeem(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":       "id_admin",
		"type":      "account",
		"isAdmin":   true,
		"signupKey": true,
		"profile":   bson.M{"name": "Admin", "handle": "admin"},
	})
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")
	writeCollection(t, snapshotDir, "signupKeys",
		bson.M{
			"_id":   "sandstormInviteToken",
			"note":  "imported invite",
			"email": "invitee@example.com",
		},
		bson.M{
			"_id":  "alreadyUsedToken",
			"used": true,
		},
	)

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	// The plaintext key is not in the database; the hash is.
	var storedHash []byte
	require.NoError(t, sqlDB.QueryRow(
		`SELECT tokenHash FROM invites WHERE tokenHash = ?`,
		tokenutil.HashToken("sandstormInviteToken"),
	).Scan(&storedHash))

	inv, err := tx.InviteByToken(tokenutil.HashToken("sandstormInviteToken"))
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, inv.Role)
	assert.Equal(t, types.AccountID("id_admin"), inv.CreatedBy,
		"the first imported admin is the invite's creator")
	assert.Equal(t, "imported invite", inv.Note)
	assert.Equal(t, "invitee@example.com", inv.Email)
	assert.False(t, inv.Used())

	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:   "id_newcomer",
		Role: types.RoleUser,
	}))
	role, err := tx.RedeemInvite(
		tokenutil.HashToken("sandstormInviteToken"), "id_newcomer", time.Now())
	require.NoError(t, err, "an unused Sandstorm invite URL must keep working")
	assert.Equal(t, types.RoleUser, role)

	_, err = tx.RedeemInvite(
		tokenutil.HashToken("alreadyUsedToken"), "id_newcomer", time.Now())
	assert.ErrorIs(t, err, database.ErrInviteUsed,
		"a used Sandstorm key must not be redeemable")
}

// TestImportOrganization covers the M3-08 mapping: an Oasis-style snapshot
// carries one `organization` document, which lands in orgs with its name,
// domain, policy and terms links. Membership is not imported (it is derived
// from verified email domains and is recreated by the startup backfill), and
// branding assets remain an accepted gap.
func TestImportOrganization(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":     "acc1",
		"type":    "account",
		"profile": bson.M{"name": "Alice", "handle": "alice"},
	})
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")
	writeCollection(t, snapshotDir, "organization", bson.M{
		"_id":                          "oasisOrg",
		"name":                         "Oasis Inc",
		"domain":                       "Oasis.Example",
		"disallowOutsideCollaboration": true,
		"tosUrl":                       "https://oasis.example/tos",
		"privacyUrl":                   "https://oasis.example/privacy",
	})

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	org, err := tx.OrgByID("oasisOrg")
	require.NoError(t, err)
	assert.Equal(t, "Oasis Inc", org.Name)
	assert.Equal(t, "oasis.example", org.Domain, "the domain is normalised")
	assert.True(t, org.DisallowOutsideCollaboration)
	assert.Equal(t, "https://oasis.example/tos", org.TOSURL)
	assert.Equal(t, "https://oasis.example/privacy", org.PrivacyURL)
	assert.Empty(t, org.LogoPath, "branding assets are an accepted gap")

	members, err := tx.OrgMembers("oasisOrg")
	require.NoError(t, err)
	assert.Empty(t, members, "membership is recomputed by the startup backfill")

	admins, err := tx.OrgAdmins("oasisOrg")
	require.NoError(t, err)
	assert.Empty(t, admins, "Sandstorm exports no org admins; imported orgs stay server-admin-only")
}

// TestImportWithoutOrganization covers the self-hosted shape: there is no
// organization collection, and the import must not require one.
func TestImportWithoutOrganization(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users")
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)
}

// TestImportMigratesToLatest covers M5-03's legacy-parity gate: the importer
// runs the versioned migrations before it writes any rows, so an imported
// database ends up at the same schema version as a migrated one.
func TestImportMigratesToLatest(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users")
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	var version int
	require.NoError(t, sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, database.LatestVersion(), version)
}

// TestImportPublicId covers the M6-02 parity mapping: Sandstorm keeps a
// grain's public id at grains.publicId; an imported grain that had one gets a
// published publishedSites row at the same 22-character id, owned by the
// grain's owner, with scripts allowed (Sandstorm puts no CSP on published
// sites).
func TestImportPublicId(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users", bson.M{
		"_id":  "acc1",
		"type": "account",
		"profile": bson.M{
			"name":   "Alice Smith",
			"handle": "alice_smith",
		},
	})
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains",
		bson.M{
			"_id":       "grain1",
			"packageId": "pkg123",
			"title":     "Published",
			"userId":    "acc1",
			"publicId":  "abcdefghijklmnopqrstuv",
		},
		bson.M{
			"_id":       "grain2",
			"packageId": "pkg123",
			"title":     "Unpublished",
			"userId":    "acc1",
		},
	)

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	site, err := tx.PublishedSiteByPublicID("abcdefghijklmnopqrstuv")
	require.NoError(t, err)
	assert.Equal(t, types.GrainID("grain1"), site.GrainID)
	assert.Equal(t, types.AccountID("acc1"), site.AccountID)
	assert.True(t, site.Published)
	assert.True(t, site.AllowScripts)
	assert.Empty(t, site.Path)

	_, err = tx.PublishedSiteForGrainPath("grain2", "")
	assert.ErrorIs(t, err, database.ErrNoSuchPublishedSite,
		"a grain with no publicId imports no site row")
}

// useFixtureApps points the package-manifest directory at the committed
// fixture's unpacked package manifests for the duration of the test.
func useFixtureApps(t *testing.T) string {
	t.Helper()
	old := appsDir
	appsDir = filepath.Join("testdata", "apps")
	t.Cleanup(func() { appsDir = old })
	return appsDir
}

// TestImportFixtureMatrix is the M7-05a parity gate: the committed,
// deterministic Sandstorm fixture imports with every supported feature
// preserved, row by row. It asserts the counts, roles, credentials, package
// identities and versions, grains, exact grant permission sets, the
// redeemable invite, the published site and the imported API token.
//
// "Grains openable" is asserted at the data layer here: each grain has its
// grain row, owner keyring entry, ready package and resolvable app info (the
// join the shell uses before starting a container). Container startup itself
// is covered by internal/server/main's M0-05 fake-container tests.
func TestImportFixtureMatrix(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")
	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")

	summary := importOK(t, sqlitePath, snapshotDir)

	// The fixture has three accounts (one admin, two users): R2 asks for at
	// least two users and a grain shared with two grantees, which requires the
	// owner plus two non-owner accounts.
	assert.Equal(t, 3, summary.Accounts)
	assert.Equal(t, 1, summary.Admins)
	assert.Equal(t, 2, summary.Users)
	assert.Zero(t, summary.Visitors)
	assert.Equal(t, 5, summary.Credentials)
	assert.Equal(t, map[types.CredentialType]int{
		types.DevCredential:    1,
		types.EmailCredential:  2,
		types.GoogleCredential: 1,
		types.GitHubCredential: 1,
	}, summary.CredentialTypes)
	assert.Equal(t, 2, summary.Packages)
	assert.Equal(t, 3, summary.Grains)
	assert.Equal(t, 2, summary.Grants)
	assert.Equal(t, 1, summary.Invites)
	assert.Equal(t, 1, summary.APITokens)
	assert.Zero(t, summary.Orgs)
	assert.Equal(t, 1, summary.PublishedSites)
	assert.Empty(t, summary.Warnings, "the fixture contains only supported data")

	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { tx.Rollback() })

	// Accounts: roles, profiles and enabled state.
	accounts, total, err := tx.ListAccounts("", 0, 0)
	require.NoError(t, err)
	require.Equal(t, 3, total)
	byID := make(map[types.AccountID]database.AccountSummary, len(accounts))
	for _, a := range accounts {
		byID[a.ID] = a
	}
	admin := byID[fixturegen.AdminAccountID]
	assert.Equal(t, types.RoleAdmin, admin.Role)
	assert.Equal(t, "Ada Admin", admin.DisplayName)
	assert.Equal(t, "ada", admin.Handle)
	assert.False(t, admin.Disabled)
	bob := byID[fixturegen.BobAccountID]
	assert.Equal(t, types.RoleUser, bob.Role)
	assert.Equal(t, "Bob Builder", bob.DisplayName)
	assert.Equal(t, "bob", bob.Handle)
	assert.Equal(t, "bob@example.com", bob.Email)
	assert.False(t, bob.Disabled)
	carol := byID[fixturegen.CarolAccountID]
	assert.Equal(t, types.RoleUser, carol.Role)
	assert.Equal(t, "Carol Coder", carol.DisplayName)
	assert.Equal(t, "carol@example.com", carol.Email)
	assert.False(t, carol.Disabled)

	adminProfile, err := tx.AccountProfile(fixturegen.AdminAccountID)
	require.NoError(t, err)
	assert.Equal(t, identity.Profile_Pronouns_female, adminProfile.Pronouns())
	bobProfile, err := tx.AccountProfile(fixturegen.BobAccountID)
	require.NoError(t, err)
	assert.Equal(t, identity.Profile_Pronouns_male, bobProfile.Pronouns())

	// Credentials: all four supported services land on the right account.
	for _, tc := range []struct {
		cred types.Credential
		want types.AccountID
	}{
		{types.Credential{Type: types.DevCredential, ScopedID: "Ada Admin"}, fixturegen.AdminAccountID},
		{types.Credential{Type: types.GoogleCredential, ScopedID: "google-sub-ada-001"}, fixturegen.AdminAccountID},
		{types.Credential{Type: types.EmailCredential, ScopedID: "bob@example.com"}, fixturegen.BobAccountID},
		{types.Credential{Type: types.GitHubCredential, ScopedID: "424242"}, fixturegen.BobAccountID},
		{types.Credential{Type: types.EmailCredential, ScopedID: "carol@example.com"}, fixturegen.CarolAccountID},
	} {
		got, err := tx.CredentialAccountID(tc.cred)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, "credential %s/%s", tc.cred.Type, tc.cred.ScopedID)
	}
	bobLogin, err := tx.LoginCredentials(fixturegen.BobAccountID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []types.Credential{
		{Type: types.EmailCredential, ScopedID: "bob@example.com"},
		{Type: types.GitHubCredential, ScopedID: "424242"},
	}, bobLogin)

	// Packages: two distinct apps, versions from the unpacked manifests.
	alphaPkg, ready, err := tx.PackageByID(fixturegen.AlphaPackageID)
	require.NoError(t, err)
	assert.True(t, ready)
	assert.Equal(t, fixturegen.AlphaAppID, alphaPkg.AppID)
	assert.Equal(t, uint32(2), alphaPkg.AppVersion)
	assert.Equal(t, uint32(0), alphaPkg.MinUpgradableAppVersion)
	assert.Equal(t, types.AccountID(""), alphaPkg.Owner, "imported packages are global")
	assert.Equal(t, fixturegen.BaseTime.Unix(), alphaPkg.InstallTime.Unix())

	betaPkg, ready, err := tx.PackageByID(fixturegen.BetaPackageID)
	require.NoError(t, err)
	assert.True(t, ready)
	assert.Equal(t, fixturegen.BetaAppID, betaPkg.AppID)
	assert.Equal(t, uint32(5), betaPkg.AppVersion)
	assert.Equal(t, uint32(1), betaPkg.MinUpgradableAppVersion)
	assert.NotEqual(t, alphaPkg.AppID, betaPkg.AppID)
	allPkgs, err := tx.AllPackages()
	require.NoError(t, err)
	assert.Len(t, allPkgs, 2)

	// Grains: three rows with the right owners, packages and titles.
	allGrains, err := tx.ListGrainsWithLimits()
	require.NoError(t, err)
	require.Len(t, allGrains, 3)
	for _, tc := range []struct {
		id     types.GrainID
		title  string
		owner  types.AccountID
		pkg    types.ID[database.Package]
		appID  string
		appVer uint32
	}{
		{fixturegen.AlphaGrainID, "Alpha Shared", fixturegen.AdminAccountID, fixturegen.AlphaPackageID, fixturegen.AlphaAppID, 2},
		{fixturegen.BetaGrainID, "Beta Published", fixturegen.AdminAccountID, fixturegen.BetaPackageID, fixturegen.BetaAppID, 5},
		{fixturegen.GammaGrainID, "Bob's Notes", fixturegen.BobAccountID, fixturegen.BetaPackageID, fixturegen.BetaAppID, 5},
	} {
		info, err := tx.GrainInfo(tc.id)
		require.NoError(t, err)
		assert.Equal(t, tc.title, info.Title)
		assert.Equal(t, string(tc.owner), info.Owner)
		pkgID, err := tx.GrainPackageID(tc.id)
		require.NoError(t, err)
		assert.Equal(t, string(tc.pkg), pkgID)
		// The join the shell uses to open the grain: package app identity.
		appID, appVer, joinedPkg, err := tx.GrainAppInfo(tc.id)
		require.NoError(t, err)
		assert.Equal(t, tc.appID, appID)
		assert.Equal(t, tc.appVer, appVer)
		assert.Equal(t, tc.pkg, joinedPkg)
	}

	// Grants: one shared grain, two grantees, different exact permission sets.
	grants, err := tx.GrantsForGrain(fixturegen.AlphaGrainID)
	require.NoError(t, err)
	require.Len(t, grants, 2)
	byGrantee := make(map[types.AccountID]database.Grant, len(grants))
	for _, g := range grants {
		byGrantee[g.GranteeID] = g
	}
	bobGrant, ok := byGrantee[fixturegen.BobAccountID]
	require.True(t, ok, "Bob must have a grant on the shared grain")
	assert.Equal(t, []bool{true, false, false}, bobGrant.Permissions)
	assert.Equal(t, types.AccountID(fixturegen.AdminAccountID), bobGrant.GrantorID)
	carolGrant, ok := byGrantee[fixturegen.CarolAccountID]
	require.True(t, ok, "Carol must have a grant on the shared grain")
	assert.Equal(t, []bool{true, true, true}, carolGrant.Permissions)
	assert.Equal(t, types.AccountID(fixturegen.AdminAccountID), carolGrant.GrantorID)
	assert.NotEqual(t, bobGrant.Permissions, carolGrant.Permissions)

	// Keyrings: owners see their grains and grantees see the shared grain with
	// their exact permission set (so the grain list can open it).
	adminViews, err := tx.AccountKeyring(fixturegen.AdminAccountID).AllUiViews()
	require.NoError(t, err)
	assert.Len(t, adminViews, 2)
	for _, v := range adminViews {
		assert.Contains(t, []types.GrainID{fixturegen.AlphaGrainID, fixturegen.BetaGrainID}, v.Grain.ID)
	}
	bobViews, err := tx.AccountKeyring(fixturegen.BobAccountID).AllUiViews()
	require.NoError(t, err)
	require.Len(t, bobViews, 2)
	bobViewsByID := map[types.GrainID]database.UiViewInfo{}
	for _, v := range bobViews {
		bobViewsByID[v.Grain.ID] = v
	}
	assert.Equal(t, []bool{true, false, false}, bobViewsByID[fixturegen.AlphaGrainID].Permissions)
	assert.Equal(t, "Bob's Notes", bobViewsByID[fixturegen.GammaGrainID].Grain.Title)
	carolViews, err := tx.AccountKeyring(fixturegen.CarolAccountID).AllUiViews()
	require.NoError(t, err)
	require.Len(t, carolViews, 1)
	assert.Equal(t, types.GrainID(fixturegen.AlphaGrainID), carolViews[0].Grain.ID)
	assert.Equal(t, []bool{true, true, true}, carolViews[0].Permissions)

	// Invite: one unused key that still redeems, created by the imported admin.
	inv, err := tx.InviteByToken(tokenutil.HashToken(fixturegen.InviteToken))
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, inv.Role)
	assert.Equal(t, types.AccountID(fixturegen.AdminAccountID), inv.CreatedBy)
	assert.Equal(t, "fixture invite", inv.Note)
	assert.Equal(t, "invitee@example.com", inv.Email)
	assert.False(t, inv.Used())
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:   "fixture-newcomer",
		Role: types.RoleUser,
	}))
	role, err := tx.RedeemInvite(
		tokenutil.HashToken(fixturegen.InviteToken), "fixture-newcomer", time.Now())
	require.NoError(t, err, "the unused imported invite must be redeemable")
	assert.Equal(t, types.RoleUser, role)

	// Published site (M6-02) matches the grain's publicId.
	site, err := tx.PublishedSiteForGrainPath(fixturegen.BetaGrainID, "")
	require.NoError(t, err)
	assert.Equal(t, fixturegen.BetaPublicID, site.PublicID)
	assert.Equal(t, types.AccountID(fixturegen.AdminAccountID), site.AccountID)
	assert.True(t, site.Published)
	assert.True(t, site.AllowScripts)

	// Webkey API token (M6-03a) is keyed by the raw sha256 of the token.
	apiHash := sha256.Sum256([]byte(fixturegen.APIToken))
	tok, err := tx.APITokenByHash(apiHash[:])
	require.NoError(t, err)
	assert.Equal(t, types.AccountID(fixturegen.AdminAccountID), tok.AccountID)
	assert.Equal(t, types.GrainID(fixturegen.AlphaGrainID), tok.GrainID)
	assert.Equal(t, "fixture api token", tok.Label)
	assert.Equal(t, []bool{true, false, false}, tok.Permissions)
	assert.Equal(t, database.APITokenDeliveryBearer, tok.Delivery)
	assert.Equal(t, fixturegen.APITokenTime.Unix(), tok.CreatedAt.Unix())
	assert.False(t, tok.Revoked())
	assert.Nil(t, tok.ExpiresAt)
}

// TestImportTwiceRefused covers M7-05a R4: a fresh database imports the same
// fixture deterministically, while a second import into an already-populated
// database is refused with a clear error and leaves the data untouched.
func TestImportTwiceRefused(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")

	firstPath := filepath.Join(t.TempDir(), "first.sqlite3")
	first := importOK(t, firstPath, snapshotDir)

	secondPath := filepath.Join(t.TempDir(), "second.sqlite3")
	second := importOK(t, secondPath, snapshotDir)
	assert.Equal(t, first, second, "two fresh imports of the same fixture agree")

	// Second import into the populated database must be refused.
	summary, err := Import(firstPath, snapshotDir, Options{})
	require.Error(t, err)
	assert.ErrorIs(t, err, database.ErrDatabaseNotEmpty)
	assert.Contains(t, err.Error(), "refusing to import")
	assert.Zero(t, summary.Accounts, "a refused import must not report imported rows")

	// The existing rows are unchanged.
	db, err := database.OpenPath(firstPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, total, err := tx.ListAccounts("", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	grants, err := tx.GrantsForGrain(fixturegen.AlphaGrainID)
	require.NoError(t, err)
	assert.Len(t, grants, 2)
}

// TestImportReportsUnknownCredentialService covers M7-05a R6: a credential
// whose Sandstorm service has no Tempest provider (here password) is skipped
// and reported by name, and the report carries no credential secret.
func TestImportReportsUnknownCredentialService(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users",
		bson.M{
			"_id":              "acc_pw",
			"type":             "account",
			"signupKey":        true,
			"profile":          bson.M{"name": "Password User", "handle": "pwuser"},
			"loginCredentials": []bson.M{{"id": "cred_pw"}},
		},
		bson.M{
			"_id":  "cred_pw",
			"type": "credential",
			"services": bson.M{
				"password": bson.M{
					"id":    "secret-pw-id",
					"email": "pwuser@example.com",
				},
			},
		},
	)
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary, err := Import(sqlitePath, snapshotDir, Options{})
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Accounts)
	assert.Zero(t, summary.Credentials, "an unsupported credential must not be imported")
	require.Len(t, summary.Warnings, 1)
	assert.Contains(t, summary.Warnings[0], "password")
	assert.NotContains(t, summary.Warnings[0], "secret-pw-id",
		"the summary must not leak credential material")
	assert.NotContains(t, summary.Warnings[0], "pwuser@example.com",
		"the summary must not leak credential material")

	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	creds, err := tx.LoginCredentials("acc_pw")
	require.NoError(t, err)
	assert.Empty(t, creds)
}

// TestImportLDAPCredential covers M17-02's legacy-import parity mapping:
// Sandstorm's services.ldap.id (the user's directory DN) lands in credentials
// as type ldap with the same scoped id, so the migrated account logs in with
// its next LDAP bind. Nothing else from the service document is stored, and
// the summary carries no identifier or secret.
func TestImportLDAPCredential(t *testing.T) {
	snapshotDir := t.TempDir()
	const dn = "uid=ldapuser,ou=people,dc=example,dc=com"
	writeCollection(t, snapshotDir, "users",
		bson.M{
			"_id":              "acc_ldap",
			"type":             "account",
			"signupKey":        true,
			"profile":          bson.M{"name": "Ldap User", "handle": "ldapuser"},
			"loginCredentials": []bson.M{{"id": "cred_ldap"}},
		},
		bson.M{
			"_id":  "cred_ldap",
			"type": "credential",
			"services": bson.M{
				"ldap": bson.M{
					"id":    dn,
					"email": "ldapuser@example.com",
				},
			},
		},
	)
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary, err := Import(sqlitePath, snapshotDir, Options{})
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Accounts)
	assert.Equal(t, 1, summary.Credentials)
	assert.Equal(t, 1, summary.CredentialTypes[types.LDAPCredential])
	assert.Empty(t, summary.Warnings)
	assert.NotContains(t, summary.Format(false), dn)
	assert.NotContains(t, summary.Format(false), "ldapuser@example.com")

	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	creds, err := tx.LoginCredentials("acc_ldap")
	require.NoError(t, err)
	require.Len(t, creds, 1)
	assert.Equal(t, types.Credential{Type: types.LDAPCredential, ScopedID: dn}, creds[0])
}

// TestImportSAMLCredential covers M17-03's legacy-import parity mapping:
// Sandstorm's services.saml.id (the assertion NameID) lands in credentials as
// type saml with the same bare scoped id; the SAML provider accepts that
// legacy bare id as a fallback on the next login. Nothing else from the
// service document is stored, and the summary carries no identifier or secret.
func TestImportSAMLCredential(t *testing.T) {
	snapshotDir := t.TempDir()
	const nameID = "saml-user-123@example.com"
	writeCollection(t, snapshotDir, "users",
		bson.M{
			"_id":              "acc_saml",
			"type":             "account",
			"signupKey":        true,
			"profile":          bson.M{"name": "Saml User", "handle": "samluser"},
			"loginCredentials": []bson.M{{"id": "cred_saml"}},
		},
		bson.M{
			"_id":  "cred_saml",
			"type": "credential",
			"services": bson.M{
				"saml": bson.M{
					"id":    nameID,
					"email": "samluser@example.com",
				},
			},
		},
	)
	writeCollection(t, snapshotDir, "packages")
	writeCollection(t, snapshotDir, "grains")

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary, err := Import(sqlitePath, snapshotDir, Options{})
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Accounts)
	assert.Equal(t, 1, summary.Credentials)
	assert.Equal(t, 1, summary.CredentialTypes[types.SAMLCredential])
	assert.Empty(t, summary.Warnings)
	assert.NotContains(t, summary.Format(false), nameID)
	assert.NotContains(t, summary.Format(false), "samluser@example.com")

	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	creds, err := tx.LoginCredentials("acc_saml")
	require.NoError(t, err)
	require.Len(t, creds, 1)
	assert.Equal(t, types.Credential{Type: types.SAMLCredential, ScopedID: nameID}, creds[0])
}

// TestImportDoesNotStartContainers covers the M7-05a pitfall that import must
// not start containers: it runs the fixture import with a decoy
// tempest-sandbox-launcher on PATH and a temporary localstatedir, then asserts
// the decoy never ran and no grain runtime directory was created.
func TestImportDoesNotStartContainers(t *testing.T) {
	useFixtureApps(t)
	oldRoot := config.Localstatedir
	config.SetLocalstatedir(t.TempDir())
	t.Cleanup(func() { config.SetLocalstatedir(oldRoot) })

	decoyDir := t.TempDir()
	marker := filepath.Join(decoyDir, "launcher-ran")
	decoy := "#!/bin/sh\n: > " + marker + "\n"
	require.NoError(t, os.WriteFile(
		filepath.Join(decoyDir, "tempest-sandbox-launcher"), []byte(decoy), 0o755))
	t.Setenv("PATH", decoyDir)

	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary := importOK(t, sqlitePath, filepath.Join("testdata", "snapshot"))
	assert.Equal(t, 3, summary.Grains)

	_, err := os.Stat(marker)
	assert.True(t, os.IsNotExist(err), "import must not invoke the sandbox launcher")
	_, err = os.Stat(config.GrainsDir)
	assert.True(t, os.IsNotExist(err), "import must not create grain runtime directories")
}

// readTree returns every file under root keyed by its relative path.
func readTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files := make(map[string][]byte)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path) //nolint:gosec // reads the test fixture tree created by the test itself
		if err != nil {
			return err
		}
		files[rel] = data
		return nil
	})
	require.NoError(t, err)
	return files
}

// assertDirBytesEqual compares two directory trees byte for byte.
func assertDirBytesEqual(t *testing.T, wantDir, gotDir string) {
	t.Helper()
	want := readTree(t, wantDir)
	got := readTree(t, gotDir)
	require.Equal(t, len(want), len(got), "file count differs between %s and %s", wantDir, gotDir)
	for rel, wantBytes := range want {
		gotBytes, ok := got[rel]
		if !assert.True(t, ok, "missing file %s", rel) {
			continue
		}
		assert.True(t, bytes.Equal(wantBytes, gotBytes), "file %s differs", rel)
	}
}

// TestImportFixtureIsDeterministic covers the M7-05a fixture requirement:
// regenerating the fixture produces byte-identical collections and package
// manifests, matching the committed copy under testdata/.
func TestImportFixtureIsDeterministic(t *testing.T) {
	genSnap := filepath.Join(t.TempDir(), "snapshot")
	genApps := filepath.Join(t.TempDir(), "apps")
	require.NoError(t, fixturegen.WriteFixture(genSnap, genApps))

	assertDirBytesEqual(t, filepath.Join("testdata", "snapshot"), genSnap)
	assertDirBytesEqual(t, filepath.Join("testdata", "apps"), genApps)

	// A second generation in the same process also agrees, so a map
	// iteration order or a clock read cannot leak into the output.
	againSnap := filepath.Join(t.TempDir(), "snapshot")
	againApps := filepath.Join(t.TempDir(), "apps")
	require.NoError(t, fixturegen.WriteFixture(againSnap, againApps))
	assertDirBytesEqual(t, genSnap, againSnap)
	assertDirBytesEqual(t, genApps, againApps)
}

// TestImportFixtureCreatesNoCrossGrainAttachments covers M17-13's legacy
// parity row: Sandstorm has no cross-grain powerbox attachment with a
// permission cap, so importing the feature-complete fixture creates no rows
// with attenuatedPermissions and no grain-owned row whose grainId is a
// different grain (owner=T, grainId=S).
func TestImportFixtureCreatesNoCrossGrainAttachments(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")
	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")

	importOK(t, sqlitePath, snapshotDir)

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	var n int
	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sturdyRefs WHERE attenuatedPermissions IS NOT NULL`,
	).Scan(&n))
	assert.Zero(t, n, "the importer must not create attenuated attachment rows")

	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sturdyRefs
		 WHERE ownerType = 'grain' AND grainId IS NOT NULL AND grainId <> owner`,
	).Scan(&n))
	assert.Zero(t, n, "the importer must not create cross-grain target attachments")
}
