package backup_test

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/capnp/identity"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/database"
)

// testEnv is a temporary installation layout: a localstatedir-like root with
// sandstorm/, an env file and the backup destination. Every path is inside
// t.TempDir(), so no test touches the real installation.
type testEnv struct {
	t       *testing.T
	root    string
	opts    backup.Options
	archive string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	root := t.TempDir()
	sandstorm := filepath.Join(root, "sandstorm")
	e := &testEnv{
		t:       t,
		root:    root,
		archive: filepath.Join(root, "backup.tar.zst"),
	}
	e.opts = backup.DefaultOptions()
	e.opts.SandstormDir = sandstorm
	e.opts.DBPath = filepath.Join(sandstorm, "sandstorm.sqlite3")
	e.opts.GrainsDir = filepath.Join(sandstorm, "grains")
	e.opts.PackagesDir = filepath.Join(sandstorm, "apps")
	e.opts.EnvFile = filepath.Join(root, "etc", "env")
	e.opts.Version = "test-1.2.3"
	e.opts.Hostname = "testhost"
	fixed := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	e.opts.Now = func() time.Time { return fixed }
	return e
}

// seed creates a database with two accounts, two packages, two grains, the
// package images, both grains' sandboxes, a session key and an env file.
func (e *testEnv) seed() {
	e.t.Helper()
	for _, dir := range []string{e.opts.SandstormDir, e.opts.GrainsDir, e.opts.PackagesDir} {
		require.NoError(e.t, os.MkdirAll(dir, 0755))
	}

	sqlDB, err := database.OpenSQL(e.opts.DBPath)
	require.NoError(e.t, err)
	db, err := database.InitDB(sqlDB)
	require.NoError(e.t, err)
	require.NoError(e.t, e.seedRows(db))
	require.NoError(e.t, db.Close())

	// Package images: one file each.
	for _, pkgID := range []string{"pkg1", "pkg2"} {
		dir := filepath.Join(e.opts.PackagesDir, pkgID)
		require.NoError(e.t, os.MkdirAll(dir, 0755))
		require.NoError(e.t, os.WriteFile(filepath.Join(dir, "sandstorm-manifest"), []byte(pkgID+"-manifest"), 0644))
	}

	// Grain sandboxes: one file each, plus a subdirectory and a symlink.
	for _, grainID := range []string{"grainA", "grainB"} {
		dir := filepath.Join(e.opts.GrainsDir, grainID, "sandbox")
		require.NoError(e.t, os.MkdirAll(filepath.Join(dir, "sub"), 0755))
		require.NoError(e.t, os.WriteFile(filepath.Join(dir, "data.txt"), []byte(grainID+"-data"), 0644))
		require.NoError(e.t, os.WriteFile(filepath.Join(dir, "sub", "nested.txt"), []byte("nested"), 0644))
		require.NoError(e.t, os.Symlink("data.txt", filepath.Join(dir, "link")))
	}

	// The session key is what keeps cookies valid across a restore.
	require.NoError(e.t, os.WriteFile(filepath.Join(e.opts.SandstormDir, "session-key"),
		make([]byte, 64), 0600))
	// M5-06: the ACME account key and the certificate store are backed up.
	require.NoError(e.t, os.MkdirAll(filepath.Join(e.opts.SandstormDir, "acme"), 0700))
	require.NoError(e.t, os.WriteFile(filepath.Join(e.opts.SandstormDir, "acme", "account.key"),
		[]byte("acme-account-key"), 0600))
	certDir := filepath.Join(e.opts.SandstormDir, "certs", "example.com")
	require.NoError(e.t, os.MkdirAll(certDir, 0700))
	require.NoError(e.t, os.WriteFile(filepath.Join(certDir, "cert.pem"), []byte("cert-pem"), 0644))
	require.NoError(e.t, os.WriteFile(filepath.Join(certDir, "key.pem"), []byte("key-pem"), 0600))
	require.NoError(e.t, os.MkdirAll(filepath.Dir(e.opts.EnvFile), 0755))
	require.NoError(e.t, os.WriteFile(e.opts.EnvFile, []byte("PORT=8080\n"), 0644))
}

func (e *testEnv) seedRows(db database.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	profile := e.testProfile()
	for _, id := range []types.AccountID{"id_alice", "id_bob"} {
		if err := tx.AddAccount(database.NewAccount{
			ID:      id,
			Role:    types.RoleUser,
			Profile: profile,
		}); err != nil {
			return err
		}
	}
	for _, pkg := range []database.Package{
		{ID: "pkg1", AppID: "app1", Manifest: e.testManifest()},
		{ID: "pkg2", AppID: "app2", Manifest: e.testManifest()},
	} {
		if err := tx.AddPackage(pkg); err != nil {
			return err
		}
	}
	for _, g := range []database.NewGrain{
		{GrainID: "grainA", PkgID: "pkg1", OwnerID: "id_alice", Title: "A"},
		{GrainID: "grainB", PkgID: "pkg2", OwnerID: "id_bob", Title: "B"},
	} {
		if err := tx.AddGrain(g); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (e *testEnv) testProfile() identity.Profile {
	e.t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	profile, err := identity.NewRootProfile(seg)
	require.NoError(e.t, err)
	return profile
}

func (e *testEnv) testManifest() spk.Manifest {
	e.t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spk.NewRootManifest(seg)
	require.NoError(e.t, err)
	manifest.SetAppVersion(1)
	return manifest
}

// entries reads an archive into a map of entry name -> bytes (directories
// carry no bytes) and returns the tar headers too.
func entries(t *testing.T, archive string) (map[string][]byte, map[string]*tar.Header) {
	t.Helper()
	f, err := os.Open(archive)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	zr, err := zstd.NewReader(f)
	require.NoError(t, err)
	defer zr.Close()

	data := map[string][]byte{}
	headers := map[string]*tar.Header{}
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		body, err := io.ReadAll(tr)
		require.NoError(t, err)
		data[hdr.Name] = body
		h := *hdr
		headers[hdr.Name] = &h
	}
	return data, headers
}

func names(data map[string][]byte) []string {
	list := make([]string, 0, len(data))
	for name := range data {
		list = append(list, name)
	}
	sort.Strings(list)
	return list
}

// TestBackupArchiveLayout asserts R1's layout: the manifest, the database, the
// session key, apps/<pkgID>/..., grains/<grainID>/sandbox/... and env, with no
// sandbox mount point and nothing but real data.
func TestBackupArchiveLayout(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	// A socket inside a grain's sandbox must be skipped (it cannot be
	// recreated and is not persistent data).
	sockPath := filepath.Join(e.opts.GrainsDir, "grainA", "sandbox", "sock")
	if l, err := net.Listen("unix", sockPath); err == nil {
		defer func() { _ = l.Close() }()
	}

	sum, err := backup.Backup(e.archive, e.opts)
	require.NoError(t, err)
	require.Equal(t, 2, sum.Grains)
	require.Equal(t, 2, sum.Packages)
	require.NotZero(t, sum.Bytes)

	data, headers := entries(t, e.archive)

	// Manifest
	var manifest backup.Manifest
	require.NoError(t, json.Unmarshal(data[backup.ManifestPath], &manifest))
	require.Equal(t, backup.FormatVersion, manifest.FormatVersion)
	require.Equal(t, "test-1.2.3", manifest.TempestVersion)
	require.Equal(t, "testhost", manifest.Hostname)
	require.Equal(t, "2026-12-14T12:00:00Z", manifest.Created)

	// names() sorts, so the manifest (which goes first in the archive) is
	// last here.
	expected := []string{
		"acme/",
		"acme/account.key",
		"apps/pkg1/",
		"apps/pkg1/sandstorm-manifest",
		"apps/pkg2/",
		"apps/pkg2/sandstorm-manifest",
		"certs/",
		"certs/example.com/",
		"certs/example.com/cert.pem",
		"certs/example.com/key.pem",
		"env",
		"grains/grainA/sandbox/",
		"grains/grainA/sandbox/data.txt",
		"grains/grainA/sandbox/link",
		"grains/grainA/sandbox/sub/",
		"grains/grainA/sandbox/sub/nested.txt",
		"grains/grainB/sandbox/",
		"grains/grainB/sandbox/data.txt",
		"grains/grainB/sandbox/link",
		"grains/grainB/sandbox/sub/",
		"grains/grainB/sandbox/sub/nested.txt",
		"sandstorm.sqlite3",
		"session-key",
		backup.ManifestPath,
	}
	require.Equal(t, expected, names(data))

	// Contents survive.
	require.Equal(t, "pkg1-manifest", string(data["apps/pkg1/sandstorm-manifest"]))
	require.Equal(t, "grainA-data", string(data["grains/grainA/sandbox/data.txt"]))
	require.Equal(t, "nested", string(data["grains/grainA/sandbox/sub/nested.txt"]))
	require.Equal(t, "data.txt", headers["grains/grainA/sandbox/link"].Linkname)
	require.Equal(t, "PORT=8080\n", string(data["env"]))
	require.Len(t, data["session-key"], 64)

	// The symlink is stored as a link, not a copy.
	require.Equal(t, byte(tar.TypeSymlink), headers["grains/grainA/sandbox/link"].Typeflag)
	// Directory entries end in a slash so empty directories survive.
	require.Equal(t, byte(tar.TypeDir), headers["grains/grainA/sandbox/sub/"].Typeflag)
	// Sockets never make it into the archive (R9), and neither does mnt/.
	require.NotContains(t, data, "grains/grainA/sandbox/sock")
	for name := range data {
		require.False(t, strings.HasPrefix(name, "mnt"), "entry %q must not be archived", name)
	}

	// The archive is a secret: mode 0600.
	info, err := os.Stat(e.archive)
	require.NoError(t, err)
	require.Equal(t, fs.FileMode(0600), info.Mode().Perm())
}

// TestBackupDbIsConsistent writes rows while the backup runs and then opens the
// archived database: VACUUM INTO must produce a file SQLite can check and read
// (R2).
func TestBackupDbIsConsistent(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		// Keep committing writes to the live database for as long as the
		// backup runs. VACUUM INTO must snapshot through them.
		db, err := database.OpenPath(e.opts.DBPath)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = db.Close() }()
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			tx, err := db.Begin()
			if err != nil {
				done <- err
				return
			}
			// A write big enough to span many pages: a naive file copy is
			// then very likely to catch the database mid-write, while
			// VACUUM INTO must still produce a valid file.
			err = tx.SetSetting(database.Setting{
				Name:  "churn" + time.Now().Format("150405.000000000"),
				Value: strings.Repeat("x", 1<<20),
			})
			if err == nil {
				err = tx.Commit()
			} else {
				tx.Rollback()
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()

	// Several backups while the writer keeps committing: one copy that
	// catches a commit in progress is enough to make this fail, which is the
	// point of using VACUUM INTO instead of a file copy.
	for i := 0; i < 5; i++ {
		_, err := backup.Backup(e.archive, e.opts)
		require.NoError(t, err)

		data, _ := entries(t, e.archive)
		snapPath := filepath.Join(t.TempDir(), "snapshot.sqlite3")
		require.NoError(t, os.WriteFile(snapPath, data["sandstorm.sqlite3"], 0600))

		sqlDB, err := database.OpenSQL(snapPath)
		require.NoError(t, err)
		require.NoError(t, database.IntegrityCheck(sqlDB), "snapshot %d is corrupt", i)

		tx, err := database.OpenExistingSQL(sqlDB).Begin()
		require.NoError(t, err)
		grains, err := tx.AllGrainIDs()
		require.NoError(t, err)
		tx.Rollback()
		require.NoError(t, sqlDB.Close())
		require.Len(t, grains, 2)
	}

	close(stop)
	require.NoError(t, <-done)
}

// recordingStopper records the grains it was asked to stop and drops a marker
// file into each sandbox, which proves the stop happened *before* the copy.
type recordingStopper struct {
	grainsDir string
	stopped   []types.GrainID
}

func (r *recordingStopper) StopGrain(id types.GrainID) error {
	r.stopped = append(r.stopped, id)
	return os.WriteFile(
		filepath.Join(r.grainsDir, string(id), "sandbox", "stopped-marker"),
		[]byte("stopped"), 0644)
}

// TestBackupStopsGrainsWhenAsked covers R3: with --stop-grains the stopper runs
// for every grain before its data is copied, and with it disabled nothing is
// stopped.
func TestBackupStopsGrainsWhenAsked(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	stopper := &recordingStopper{grainsDir: e.opts.GrainsDir}
	opts := e.opts
	opts.StopGrains = true
	opts.Stopper = stopper
	_, err := backup.Backup(e.archive, opts)
	require.NoError(t, err)
	require.Equal(t, []types.GrainID{"grainA", "grainB"}, stopper.stopped)

	data, _ := entries(t, e.archive)
	require.Equal(t, "stopped", string(data["grains/grainA/sandbox/stopped-marker"]))

	// Without stopping, the marker files would still be there from the
	// previous run, so use a fresh environment to prove the stopper is not
	// called at all.
	plain := newTestEnv(t)
	plain.seed()
	stopper2 := &recordingStopper{grainsDir: plain.opts.GrainsDir}
	opts2 := plain.opts
	opts2.StopGrains = false
	opts2.Stopper = stopper2
	_, err = backup.Backup(plain.archive, opts2)
	require.NoError(t, err)
	require.Empty(t, stopper2.stopped)
	data, _ = entries(t, plain.archive)
	require.NotContains(t, data, "grains/grainA/sandbox/stopped-marker")
}

// TestBackupStopperErrorFailsTheBackup: a grain that cannot be stopped leaves
// the archive inconsistent, so the backup must fail rather than write it.
func TestBackupStopperErrorFailsTheBackup(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	opts := e.opts
	opts.StopGrains = true
	opts.Stopper = failingStopper{}
	_, err := backup.Backup(e.archive, opts)
	require.Error(t, err)
	require.NoFileExists(t, e.archive)
}

type failingStopper struct{}

func (failingStopper) StopGrain(types.GrainID) error { return errors.New("boom") }

// TestBackupExcludesGrains covers R8.
func TestBackupExcludesGrains(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	opts := e.opts
	opts.ExcludeGrains = true
	sum, err := backup.Backup(e.archive, opts)
	require.NoError(t, err)
	require.Zero(t, sum.Grains)
	require.Equal(t, 2, sum.Packages)

	data, _ := entries(t, e.archive)
	require.Contains(t, data, "apps/pkg1/sandstorm-manifest")
	require.Contains(t, data, backup.ManifestPath)
	for name := range data {
		require.False(t, strings.HasPrefix(name, "grains/"), "entry %q must be skipped", name)
	}
}

// TestBackupPrunesOrphans: a directory under apps/ with no packages row is
// skipped when asked (Pitfalls), and copied otherwise.
func TestBackupPrunesOrphans(t *testing.T) {
	e := newTestEnv(t)
	e.seed()
	orphan := filepath.Join(e.opts.PackagesDir, "pkg-orphan")
	require.NoError(t, os.MkdirAll(orphan, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(orphan, "image"), []byte("x"), 0644))

	_, err := backup.Backup(e.archive, e.opts)
	require.NoError(t, err)
	data, _ := entries(t, e.archive)
	require.Contains(t, data, "apps/pkg-orphan/image")

	opts := e.opts
	opts.PruneOrphans = true
	sum, err := backup.Backup(e.archive, opts)
	require.NoError(t, err)
	require.Equal(t, 1, sum.SkippedOrphans)
	data, _ = entries(t, e.archive)
	require.NotContains(t, data, "apps/pkg-orphan/image")
}

// TestRestoreRoundTrip backs up a server, wipes it and restores: the grain rows
// and the grain data come back and the mount point is recreated.
func TestRestoreRoundTrip(t *testing.T) {
	e := newTestEnv(t)
	e.seed()
	_, err := backup.Backup(e.archive, e.opts)
	require.NoError(t, err)

	require.NoError(t, os.RemoveAll(e.opts.SandstormDir))

	sum, err := backup.Restore(e.archive, e.opts)
	require.NoError(t, err)
	require.Equal(t, 2, sum.Grains)
	require.Equal(t, 2, sum.Packages)

	db, err := database.OpenPath(e.opts.DBPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	grains, err := tx.AllGrainIDs()
	require.NoError(t, err)
	require.Equal(t, []types.GrainID{"grainA", "grainB"}, grains)
	tx.Rollback()

	body, err := os.ReadFile(filepath.Join(e.opts.GrainsDir, "grainA", "sandbox", "data.txt"))
	require.NoError(t, err)
	require.Equal(t, "grainA-data", string(body))

	// The sandbox mount point is not in the archive (R9) but must exist for
	// the launcher.
	info, err := os.Stat(filepath.Join(e.opts.SandstormDir, "mnt"))
	require.NoError(t, err)
	require.True(t, info.IsDir())

	// The session key came back, so cookies minted before the backup stay
	// valid.
	key, err := os.ReadFile(filepath.Join(e.opts.SandstormDir, "session-key"))
	require.NoError(t, err)
	require.Len(t, key, 64)

	// The ACME account key and certificate store came back too (M5-06).
	acmeKey, err := os.ReadFile(filepath.Join(e.opts.SandstormDir, "acme", "account.key"))
	require.NoError(t, err)
	require.Equal(t, "acme-account-key", string(acmeKey))
	restoredCert, err := os.ReadFile(filepath.Join(e.opts.SandstormDir, "certs", "example.com", "cert.pem"))
	require.NoError(t, err)
	require.Equal(t, "cert-pem", string(restoredCert))
	restoredKey, err := os.ReadFile(filepath.Join(e.opts.SandstormDir, "certs", "example.com", "key.pem"))
	require.NoError(t, err)
	require.Equal(t, "key-pem", string(restoredKey))
	certKeyInfo, err := os.Stat(filepath.Join(e.opts.SandstormDir, "certs", "example.com", "key.pem"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), certKeyInfo.Mode().Perm())
}

// TestRestoreRefusesExistingWithoutForce covers R5's first rule.
func TestRestoreRefusesExistingWithoutForce(t *testing.T) {
	e := newTestEnv(t)
	e.seed()
	_, err := backup.Backup(e.archive, e.opts)
	require.NoError(t, err)

	_, err = backup.Restore(e.archive, e.opts)
	require.ErrorIs(t, err, backup.ErrDatabaseExists)
	require.Contains(t, err.Error(), "--force")

	// Nothing was touched: the live database is still there.
	require.FileExists(t, e.opts.DBPath)
}

// TestRestoreMovesOldDataAside: the replaced tree is renamed, never deleted.
func TestRestoreMovesOldDataAside(t *testing.T) {
	e := newTestEnv(t)
	e.seed()
	_, err := backup.Backup(e.archive, e.opts)
	require.NoError(t, err)

	// Change the live data so the restored copy is distinguishable.
	require.NoError(t, os.WriteFile(filepath.Join(e.opts.GrainsDir, "grainA", "sandbox", "data.txt"),
		[]byte("changed-live"), 0644))

	opts := e.opts
	opts.Force = true
	sum, err := backup.Restore(e.archive, opts)
	require.NoError(t, err)
	require.NotEmpty(t, sum.MovedAside)

	body, err := os.ReadFile(filepath.Join(sum.MovedAside, "grains", "grainA", "sandbox", "data.txt"))
	require.NoError(t, err)
	require.Equal(t, "changed-live", string(body), "the previous tree must be preserved")

	body, err = os.ReadFile(filepath.Join(e.opts.GrainsDir, "grainA", "sandbox", "data.txt"))
	require.NoError(t, err)
	require.Equal(t, "grainA-data", string(body))
}

// TestRestoreRejectsCorruptArchive: garbage, an archive without a manifest, an
// archive whose database is not a database, and an archive from a newer format
// are all refused before anything moves.
func TestRestoreRejectsCorruptArchive(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	type testCase struct {
		name    string
		raw     []byte     // written verbatim, for "not even compressed"
		entries []tarEntry // a crafted tar.zst, otherwise
	}
	cases := []testCase{
		{name: "garbage", raw: []byte("this is not a zstd archive")},
		{name: "empty"},
		{name: "no-manifest", entries: []tarEntry{
			{name: "sandstorm.sqlite3", body: "x"},
		}},
		{name: "not-a-database", entries: []tarEntry{
			{name: backup.ManifestPath, body: `{"formatVersion":1}`},
			{name: "sandstorm.sqlite3", body: "not sqlite"},
		}},
		{name: "newer-format", entries: []tarEntry{
			{name: backup.ManifestPath, body: `{"formatVersion":99}`},
			{name: "sandstorm.sqlite3", body: "x"},
		}},
		{name: "manifest-broken", entries: []tarEntry{
			{name: backup.ManifestPath, body: `{`},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "archive.tar.zst")
			if c.entries != nil {
				writeTarZstAt(t, path, c.entries)
			} else {
				require.NoError(t, os.WriteFile(path, c.raw, 0600))
			}
			before := filepath.Join(e.opts.GrainsDir, "grainA", "sandbox", "data.txt")
			// Force gets past the "database exists" refusal; the archive
			// itself must then be rejected before anything is moved.
			opts := e.opts
			opts.Force = true
			_, err := backup.Restore(path, opts)
			require.Error(t, err)
			require.True(t,
				errors.Is(err, backup.ErrCorruptArchive) || errors.Is(err, backup.ErrUnsafeArchive),
				"unexpected error: %v", err)
			require.FileExists(t, before, "a refused archive must not touch the live tree")
			require.FileExists(t, e.opts.DBPath)
		})
	}
}

// TestRestoreRejectsUnsafePaths: a "tar slip" entry and a symlink pointing
// outside the restore root are refused (Pitfalls).
func TestRestoreRejectsUnsafePaths(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	opts := e.opts
	opts.Force = true

	t.Run("dotdot", func(t *testing.T) {
		path := writeTarZstEntries(t, []tarEntry{
			{name: "../evil", body: "x"},
		})
		_, err := backup.Restore(path, opts)
		require.ErrorIs(t, err, backup.ErrUnsafeArchive)
		require.NoFileExists(t, filepath.Join(e.root, "evil"))
	})

	t.Run("absolute-symlink", func(t *testing.T) {
		path := writeTarZstEntries(t, []tarEntry{
			{name: backup.ManifestPath, body: `{"formatVersion":1}`},
			{name: "grains/x/escape", link: "/etc/passwd", typeflag: tar.TypeSymlink},
		})
		_, err := backup.Restore(path, opts)
		require.ErrorIs(t, err, backup.ErrUnsafeArchive)
	})
}

// TestRestoreRunsMigrations covers R6: a backup from an older schema is
// upgraded before the server can use it.
func TestRestoreRunsMigrations(t *testing.T) {
	e := newTestEnv(t)
	e.seed()

	// Make the backup look like it came from an older release by dropping the
	// newest version row (the migration itself is guarded, so re-running it
	// is safe).
	latest := database.LatestVersion()
	sqlDB, err := database.OpenSQL(e.opts.DBPath)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`DELETE FROM schemaVersion WHERE version = ?`, latest)
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	_, err = backup.Backup(e.archive, e.opts)
	require.NoError(t, err)

	opts := e.opts
	opts.Force = true
	sum, err := backup.Restore(e.archive, opts)
	require.NoError(t, err)
	require.True(t, sum.Migrated)

	sqlDB, err = database.OpenSQL(e.opts.DBPath)
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	current, pending, err := database.PendingMigrations(sqlDB)
	require.NoError(t, err)
	require.Empty(t, pending)
	require.Equal(t, latest, current)
}

// TestRestoreLeavesEnvWhenTargetHasNone: the env file is not installed into a
// server that has no env file; it is left in the restored tree and reported.
func TestRestoreLeavesEnvWhenTargetHasNone(t *testing.T) {
	e := newTestEnv(t)
	e.seed()
	_, err := backup.Backup(e.archive, e.opts)
	require.NoError(t, err)

	// The target env file disappears with the restore's target layout.
	require.NoError(t, os.Remove(e.opts.EnvFile))
	require.NoError(t, os.RemoveAll(e.opts.SandstormDir))

	sum, err := backup.Restore(e.archive, e.opts)
	require.NoError(t, err)
	require.False(t, sum.EnvInstalled)
	require.Equal(t, filepath.Join(e.opts.SandstormDir, "env"), sum.StagedEnvPath)
	require.FileExists(t, sum.StagedEnvPath)
	require.NoFileExists(t, e.opts.EnvFile)

	// When a target env file exists, it is replaced.
	require.NoError(t, os.WriteFile(e.opts.EnvFile, []byte("OLD=1\n"), 0644))
	opts := e.opts
	opts.Force = true
	sum, err = backup.Restore(e.archive, opts)
	require.NoError(t, err)
	require.True(t, sum.EnvInstalled)
	body, err := os.ReadFile(e.opts.EnvFile)
	require.NoError(t, err)
	require.Equal(t, "PORT=8080\n", string(body))
}

type tarEntry struct {
	name     string
	body     string
	link     string
	typeflag byte
}

// writeTarZstEntries writes a tar.zst archive into a fresh temporary
// directory and returns its path.
func writeTarZstEntries(t *testing.T, list []tarEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.tar.zst")
	writeTarZstAt(t, path, list)
	return path
}

// writeTarZstAt writes a tar.zst archive at path with the given entries.
func writeTarZstAt(t *testing.T, path string, list []tarEntry) {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	zw, err := zstd.NewWriter(f)
	require.NoError(t, err)
	tw := tar.NewWriter(zw)
	for _, entry := range list {
		hdr := &tar.Header{
			Name: entry.name,
			Mode: 0644,
			Size: int64(len(entry.body)),
		}
		if entry.typeflag == tar.TypeSymlink {
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = entry.link
			hdr.Size = 0
		}
		require.NoError(t, tw.WriteHeader(hdr))
		if entry.typeflag != tar.TypeSymlink {
			_, err := tw.Write([]byte(entry.body))
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, zw.Close())
	require.NoError(t, f.Close())
}
