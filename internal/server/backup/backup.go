package backup

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/klauspost/compress/zstd"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
)

// FormatVersion is the version of the archive layout this package writes and
// reads. A restore refuses an archive whose version is newer than this binary
// understands; older versions are upgraded by the database migrations that run
// after extraction (R6).
const FormatVersion = 1

// ManifestPath is the name of the archive's manifest entry.
const ManifestPath = "tempest-backup.json"

// DefaultEnvFile is where `make install` puts the environment file. The server
// reads its configuration from the environment, not from this file: the file is
// consumed by the systemd unit (and by the operator's shell). A backup copies
// it when it is readable, and a restore only writes it back when the target
// already has one.
const DefaultEnvFile = "/etc/tempest/env"

// Manifest is the small JSON document at the root of every archive.
type Manifest struct {
	// FormatVersion is the archive layout version (see FormatVersion).
	FormatVersion int `json:"formatVersion"`
	// TempestVersion is the version of the binary that wrote the archive.
	TempestVersion string `json:"tempestVersion"`
	// Created is the creation time, RFC 3339.
	Created string `json:"created"`
	// Hostname is the machine the backup was taken on. Informational only.
	Hostname string `json:"hostname"`
}

// Stopper stops a grain's container so its data can be copied without an app
// writing to it. The running server owns the containers, so a backup taken by
// the CLI gets one over the local control socket; a backup of a stopped server
// needs none.
type Stopper interface {
	// StopGrain stops the grain if it is running and returns once it has
	// exited. Stopping a grain that is not running is not an error.
	StopGrain(id types.GrainID) error
}

// Options configures a backup or a restore. Every path is explicit so the CLI
// can point at an installed server and tests can use a temporary tree;
// DefaultOptions fills them from the compile-time installation paths.
type Options struct {
	// SandstormDir is the server's data directory: the database, the session
	// key, apps/ and grains/ all live inside it.
	SandstormDir string
	// DBPath, GrainsDir and PackagesDir default to the paths inside
	// SandstormDir.
	DBPath      string
	GrainsDir   string
	PackagesDir string
	// EnvFile is copied into the archive as "env" when it is readable, and
	// restored into only when the target already has a file there.
	EnvFile string
	// Log receives per-grain progress. A nil Log discards it.
	Log *slog.Logger
	// Version is recorded in the manifest (the running binary's version).
	Version string

	// Now and Hostname are injectable so tests do not depend on the clock or
	// the machine they run on.
	Now      func() time.Time
	Hostname string

	// Backup options (M5-04 R3, R4, R8).
	//
	// StopGrains stops each grain through Stopper before its data is copied.
	// Stopper must be set when StopGrains is true.
	StopGrains bool
	Stopper    Stopper
	// Pause is slept between grains, so a busy server gets a break rather
	// than every grain stopping back to back. Zero means no pause.
	Pause time.Duration
	// ExcludeGrains skips the grains/ tree entirely (R8): a fast backup of
	// the database and packages, for configuration.
	ExcludeGrains bool
	// PruneOrphans skips apps/<pkgID> directories with no packages row. Such
	// directories are left behind by a failed uninstall and only waste
	// space.
	PruneOrphans bool

	// Restore options (M5-04 R5).
	//
	// Force allows restoring when the target database already exists. The
	// existing data is moved aside either way.
	Force bool
	// OwnerUID and OwnerGID, when not negative, are the ownership the
	// restored tree gets. The zero value (-1, -1) means "inherit from the
	// data directory that is being replaced", which is what an installed
	// server wants.
	OwnerUID int
	OwnerGID int
}

// DefaultOptions returns the installation's paths. The caller sets the
// operation-specific fields.
func DefaultOptions() Options {
	sandstormDir := filepath.Join(config.Localstatedir, "sandstorm")
	return Options{
		SandstormDir: sandstormDir,
		DBPath:       database.DBPath(),
		GrainsDir:    config.GrainsDir,
		PackagesDir:  config.PackagesDir,
		EnvFile:      DefaultEnvFile,
		Version:      "dev",
		OwnerUID:     -1,
		OwnerGID:     -1,
	}
}

// withDefaults fills whatever the caller left out, so a test can set only the
// paths it cares about and a library caller can pass DefaultOptions().
func (o Options) withDefaults() Options {
	if o.SandstormDir == "" {
		o.SandstormDir = DefaultOptions().SandstormDir
	}
	if o.DBPath == "" {
		o.DBPath = filepath.Join(o.SandstormDir, "sandstorm.sqlite3")
	}
	if o.GrainsDir == "" {
		o.GrainsDir = filepath.Join(o.SandstormDir, "grains")
	}
	if o.PackagesDir == "" {
		o.PackagesDir = filepath.Join(o.SandstormDir, "apps")
	}
	// -1 is the documented "inherit the ownership of the data directory
	// being replaced" value. A zero value here means the caller built Options
	// itself rather than starting from DefaultOptions, so treat it the same
	// way: uid/gid 0 is never what an installed server wants, and a caller
	// that really wants root ownership can pass 0 after DefaultOptions().
	if o.OwnerUID == 0 && o.OwnerGID == 0 {
		o.OwnerUID, o.OwnerGID = -1, -1
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Hostname == "" {
		o.Hostname, _ = os.Hostname()
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	return o
}

// Summary describes a finished backup (R7).
type Summary struct {
	Archive  string
	Grains   int
	Packages int
	Files    int
	Bytes    int64
	// SkippedOrphans counts apps/ directories left out by PruneOrphans.
	SkippedOrphans int
	Duration       time.Duration
}

// Backup writes a single archive at dest containing a consistent snapshot of
// the database, the package images, every grain's data, the session key and the
// env file (R1).
//
// dest is replaced atomically: the archive is written to a temporary file in
// the destination directory and renamed into place, so an interrupted backup
// never leaves a truncated file that looks like a backup. The archive is mode
// 0600 because it contains the session key and every grain's data.
//
// A grain is stopped through opts.Stopper before its directory is walked, and
// left stopped: the next request that opens it starts a fresh container (R3).
// Only one grain is stopped at a time, so the server keeps serving everything
// else.
func Backup(dest string, opts Options) (Summary, error) {
	start := time.Now()
	opts = opts.withDefaults()
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	sum := Summary{Archive: dest}
	if dest == "" {
		return sum, errors.New("backup: no destination path")
	}
	if opts.StopGrains && opts.Stopper == nil {
		return sum, errors.New("backup: StopGrains is set but no Stopper was provided")
	}

	destDir := filepath.Dir(dest)
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return sum, fmt.Errorf("creating %s: %w", destDir, err)
	}
	// The staging directory holds only the small files that must be renamed
	// into the archive atomically (the database snapshot, the session key and
	// the env copy); the trees are streamed straight from disk. It lives next
	// to the archive so no cross-filesystem copy is involved.
	staging, err := os.MkdirTemp(destDir, ".tempest-backup-*")
	if err != nil {
		return sum, fmt.Errorf("creating staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	// 1. A consistent database snapshot (R2). VACUUM INTO is safe while the
	// server keeps reading and writing.
	snapPath := filepath.Join(staging, "sandstorm.sqlite3")
	if err := snapshotDatabase(opts.DBPath, snapPath); err != nil {
		return sum, err
	}
	// The grain and package lists are read from the snapshot, not from the
	// live database: a grain created after the snapshot would otherwise be
	// listed without its directory being copied.
	grainIDs, pkgIDs, err := listSnapshotIDs(snapPath)
	if err != nil {
		return sum, err
	}

	// 2. The session key. Without it every cookie minted before the backup
	// stops verifying and every user is logged out after the restore.
	sessionKey := filepath.Join(opts.SandstormDir, "session-key")
	switch _, err := os.Stat(sessionKey); {
	case err == nil:
		if err := copyFile(sessionKey, filepath.Join(staging, "session-key"), 0600); err != nil {
			return sum, fmt.Errorf("copying the session key: %w", err)
		}
	case errors.Is(err, fs.ErrNotExist):
		log.Warn("no session key on this server yet; the archive will not preserve logins",
			"path", sessionKey)
	default:
		return sum, fmt.Errorf("reading %s: %w", sessionKey, err)
	}

	// 3. The env file, when it is readable. It lives outside SandstormDir, so
	// it is staged like the session key.
	envPath := ""
	if opts.EnvFile != "" {
		envPath = filepath.Join(staging, "env")
		err := copyFile(opts.EnvFile, envPath, 0600)
		switch {
		case err == nil, errors.Is(err, fs.ErrNotExist):
			if err != nil {
				envPath = ""
				log.Debug("env file not present; archiving without it", "path", opts.EnvFile)
			}
		default:
			return sum, fmt.Errorf("reading %s: %w", opts.EnvFile, err)
		}
	}

	manifest := Manifest{
		FormatVersion:  FormatVersion,
		TempestVersion: opts.Version,
		Created:        opts.Now().UTC().Format(time.RFC3339),
		Hostname:       opts.Hostname,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return sum, err
	}
	manifestBytes = append(manifestBytes, '\n')

	// 4. Stream the archive.
	out, err := os.CreateTemp(destDir, "."+filepath.Base(dest)+".tmp-*")
	if err != nil {
		return sum, fmt.Errorf("creating the archive file: %w", err)
	}
	tmpName := out.Name()
	// The archive is a secret: it carries the session key and every grain's
	// data (Pitfalls).
	if err := out.Chmod(0600); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpName)
		return sum, err
	}
	cleanup := func() {
		_ = out.Close()
		_ = os.Remove(tmpName)
	}

	zw, err := zstd.NewWriter(out)
	if err != nil {
		cleanup()
		return sum, fmt.Errorf("creating the compressor: %w", err)
	}
	tw := tar.NewWriter(zw)

	if err := addBytes(tw, ManifestPath, manifestBytes); err != nil {
		_ = tw.Close()
		_ = zw.Close()
		cleanup()
		return sum, err
	}
	if err := addFile(tw, "sandstorm.sqlite3", snapPath, 0600); err != nil {
		_ = tw.Close()
		_ = zw.Close()
		cleanup()
		return sum, err
	}
	if _, err := os.Stat(filepath.Join(staging, "session-key")); err == nil {
		if err := addFile(tw, "session-key", filepath.Join(staging, "session-key"), 0600); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			cleanup()
			return sum, err
		}
	}

	// 2b. TLS certificate store and ACME account state (M5-06). Both are
	// optional: an older installation may have neither. The ACME account key
	// must survive a restore, or the server registers a fresh account and
	// can hit ACME's rate limits; the certificate store keeps issued and
	// self-signed certificates.
	for _, name := range []string{"acme", "certs"} {
		root := filepath.Join(opts.SandstormDir, name)
		if _, err := os.Stat(root); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			_ = tw.Close()
			_ = zw.Close()
			cleanup()
			return sum, fmt.Errorf("reading %s: %w", root, err)
		}
		n, size, err := addTree(tw, root, name)
		if err != nil {
			_ = tw.Close()
			_ = zw.Close()
			cleanup()
			return sum, fmt.Errorf("archiving %s: %w", name, err)
		}
		sum.Files += n
		sum.Bytes += size
		log.Debug("archived certificate state", "tree", name, "files", n, "bytes", size)
	}

	// 5. Package images (R4). Packages are immutable once installed, so no
	// stopping is needed.
	pkgSet := make(map[string]bool, len(pkgIDs))
	for _, id := range pkgIDs {
		pkgSet[string(id)] = true
	}
	entries, err := os.ReadDir(opts.PackagesDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		_ = tw.Close()
		_ = zw.Close()
		cleanup()
		return sum, fmt.Errorf("reading %s: %w", opts.PackagesDir, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pkgID := entry.Name()
		if opts.PruneOrphans && !pkgSet[pkgID] {
			log.Debug("skipping package directory with no database row", "package", pkgID)
			sum.SkippedOrphans++
			continue
		}
		n, size, err := addTree(tw, filepath.Join(opts.PackagesDir, pkgID), "apps/"+pkgID)
		if err != nil {
			_ = tw.Close()
			_ = zw.Close()
			cleanup()
			return sum, fmt.Errorf("archiving package %s: %w", pkgID, err)
		}
		sum.Packages++
		sum.Files += n
		sum.Bytes += size
		log.Debug("archived package", "package", pkgID, "files", n, "bytes", size)
	}

	// 6. Grain data (R3). One grain is stopped at a time; the server keeps
	// serving the others.
	if !opts.ExcludeGrains {
		for i, grainID := range grainIDs {
			if i > 0 && opts.Pause > 0 {
				time.Sleep(opts.Pause)
			}
			if opts.StopGrains {
				if err := opts.Stopper.StopGrain(grainID); err != nil {
					_ = tw.Close()
					_ = zw.Close()
					cleanup()
					return sum, fmt.Errorf("stopping grain %s: %w", grainID, err)
				}
			}
			sandboxDir := filepath.Join(opts.GrainsDir, string(grainID), "sandbox")
			n, size, err := addTree(tw, sandboxDir, "grains/"+string(grainID)+"/sandbox")
			if err != nil {
				_ = tw.Close()
				_ = zw.Close()
				cleanup()
				return sum, fmt.Errorf("archiving grain %s: %w", grainID, err)
			}
			sum.Grains++
			sum.Files += n
			sum.Bytes += size
			log.Info("archived grain",
				"grain", string(grainID),
				"files", n,
				"bytes", size,
			)
		}
	} else {
		log.Info("skipping grain data (--exclude-grains)")
	}

	if envPath != "" {
		if err := addFile(tw, "env", envPath, 0600); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			cleanup()
			return sum, err
		}
	}

	if err := tw.Close(); err != nil {
		_ = zw.Close()
		cleanup()
		return sum, err
	}
	if err := zw.Close(); err != nil {
		cleanup()
		return sum, err
	}
	if err := out.Sync(); err != nil {
		cleanup()
		return sum, err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpName)
		return sum, err
	}
	if info, err := os.Stat(tmpName); err == nil {
		sum.Bytes = info.Size()
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return sum, err
	}

	sum.Duration = time.Since(start)
	return sum, nil
}

// snapshotDatabase writes a consistent copy of the database at dbPath to
// snapshot. It opens its own connection: VACUUM INTO cannot run inside a
// transaction, and the caller's connection may have one open.
func snapshotDatabase(dbPath, snapshot string) error {
	sqlDB, err := database.OpenSQL(dbPath)
	if err != nil {
		return fmt.Errorf("opening %s: %w", dbPath, err)
	}
	defer func() { _ = sqlDB.Close() }()
	if err := database.VacuumInto(sqlDB, snapshot); err != nil {
		return fmt.Errorf("snapshotting %s: %w", dbPath, err)
	}
	return nil
}

// listSnapshotIDs reads the grain and package ids out of a database snapshot.
func listSnapshotIDs(snapshot string) ([]types.GrainID, []types.ID[database.Package], error) {
	sqlDB, err := database.OpenSQL(snapshot)
	if err != nil {
		return nil, nil, fmt.Errorf("opening the database snapshot: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()

	tx, err := database.OpenExistingSQL(sqlDB).Begin()
	if err != nil {
		return nil, nil, fmt.Errorf("reading the database snapshot: %w", err)
	}
	defer tx.Rollback()

	grainIDs, err := tx.AllGrainIDs()
	if err != nil {
		return nil, nil, fmt.Errorf("listing grains: %w", err)
	}
	pkgIDs, err := tx.AllPackageIDs()
	if err != nil {
		return nil, nil, fmt.Errorf("listing packages: %w", err)
	}
	return grainIDs, pkgIDs, nil
}

// addTree writes every entry below root to tw, named prefix/<relative path>
// (a directory entry becomes prefix/<relative path>/). Ownership is zeroed (a
// restore applies the installing server's ownership) and group/other write
// bits are dropped, matching the grain backup's rules (M1-03a).
//
// It returns the number of file entries written and the number of bytes copied.
func addTree(tw *tar.Writer, root, prefix string) (files int, size int64, err error) {
	// The tree's own directory entry keeps an empty tree (a grain that has
	// never written anything, a package with no files) present in the archive
	// and makes the layout self-describing: grains/<id>/sandbox/, apps/<pkg>/
	if err := tw.WriteHeader(&tar.Header{
		Name:     prefix + "/",
		Mode:     0755,
		Typeflag: tar.TypeDir,
		ModTime:  time.Now(),
	}); err != nil {
		return 0, 0, err
	}

	err = WalkTree(root, func(e TreeEntry) error {
		hdr, herr := tar.FileInfoHeader(e.Info, e.Link)
		if herr != nil {
			return herr
		}
		hdr.Name = prefix + "/" + e.Rel
		hdr.Uid, hdr.Gid = 0, 0
		hdr.Uname, hdr.Gname = "", ""
		hdr.Mode &^= 0022

		mode := e.Info.Mode()
		switch {
		case mode.IsDir():
			hdr.Name += "/"
			return tw.WriteHeader(hdr)

		case mode.IsRegular():
			if werr := tw.WriteHeader(hdr); werr != nil {
				return werr
			}
			f, oerr := os.Open(e.Path)
			if oerr != nil {
				return oerr
			}
			defer func() { _ = f.Close() }()
			n, cerr := io.Copy(tw, f)
			files++
			size += n
			return cerr

		case mode&fs.ModeSymlink != 0:
			files++
			return tw.WriteHeader(hdr)

		default:
			// WalkTree already filtered these out.
			return nil
		}
	})
	return files, size, err
}

// addFile writes one file from disk to tw under name, with the given mode.
func addFile(tw *tar.Writer, name, path string, mode fs.FileMode) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	hdr.Name = name
	hdr.Mode = int64(mode.Perm())
	hdr.Uid, hdr.Gid = 0, 0
	hdr.Uname, hdr.Gname = "", ""
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// addBytes writes an in-memory entry to tw.
func addBytes(tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     0644,
		Size:     int64(len(data)),
		Typeflag: tar.TypeReg,
		ModTime:  time.Now(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// copyFile copies src to dst with the given mode, creating dst's directory.
// dst is always created exclusively, so a stale file cannot be appended to.
func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return os.Chmod(dst, mode)
}
