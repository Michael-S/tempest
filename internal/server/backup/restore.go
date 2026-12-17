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
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"

	"zenhack.net/go/tempest/internal/server/database"
)

var (
	// ErrDatabaseExists is returned by Restore when the target already has a
	// database and Force was not set.
	ErrDatabaseExists = errors.New("a database already exists at the restore target")
	// ErrCorruptArchive is returned when the archive is not a Tempest backup,
	// is truncated, or contains a database that fails SQLite's integrity
	// check. Nothing is moved into place when it is returned.
	ErrCorruptArchive = errors.New("not a usable Tempest backup archive")
	// ErrUnsafeArchive is returned when an archive entry would be written
	// outside the extraction directory (a "tar slip"), or a symlink would
	// point outside it.
	ErrUnsafeArchive = errors.New("backup archive entry escapes the restore directory")
)

// RestoreSummary describes a finished restore.
type RestoreSummary struct {
	Archive    string
	Grains     int
	Packages   int
	Bytes      int64
	MovedAside string
	// EnvInstalled is true when the archive's env file was written to
	// Options.EnvFile.
	EnvInstalled bool
	// StagedEnvPath is where the env file was left when the target had no
	// env file to write: the operator decides whether to install it.
	StagedEnvPath string
	// Migrated reports whether the restored database needed migrations.
	Migrated bool
	Duration time.Duration
}

// Restore replaces the server's data directory with the contents of archive
// (M5-04 R5, R6).
//
// It never deletes data: the current sandstorm/ directory is renamed to
// sandstorm.restore-<timestamp> (printed in the summary), and only then does the
// extracted tree take its place. The archive is validated (manifest version,
// database integrity) before anything is touched, so a corrupt or foreign
// archive leaves the server exactly as it was.
//
// The restore must not run while the server is up: the server holds the
// database open and its containers are writing to the tree being replaced. The
// CLI enforces that check; this function assumes it has already happened.
func Restore(archive string, opts Options) (RestoreSummary, error) {
	start := time.Now()
	opts = opts.withDefaults()
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	sum := RestoreSummary{Archive: archive}
	if archive == "" {
		return sum, errors.New("restore: no archive path")
	}
	if _, err := os.Stat(opts.DBPath); err == nil {
		if !opts.Force {
			return sum, fmt.Errorf("%w: %s (pass --force to replace it)", ErrDatabaseExists, opts.DBPath)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return sum, fmt.Errorf("checking %s: %w", opts.DBPath, err)
	}

	// Staging lives next to the data directory so the final rename stays on
	// one filesystem.
	parent := filepath.Dir(opts.SandstormDir)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return sum, fmt.Errorf("creating %s: %w", parent, err)
	}
	staging, err := os.MkdirTemp(parent, ".tempest-restore-*")
	if err != nil {
		return sum, fmt.Errorf("creating the staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	manifest, err := extractArchive(archive, staging)
	if err != nil {
		return sum, err
	}
	if manifest.FormatVersion > FormatVersion {
		return sum, fmt.Errorf("%w: format version %d, this tempest understands %d; upgrade tempest to restore it",
			ErrCorruptArchive, manifest.FormatVersion, FormatVersion)
	}

	// Validate the database before touching the live tree: PRAGMA
	// integrity_check is the only cheap proof that the snapshot survived the
	// trip (R5).
	stagedDB := filepath.Join(staging, "sandstorm.sqlite3")
	if _, err := os.Stat(stagedDB); err != nil {
		return sum, fmt.Errorf("%w: no database inside the archive", ErrCorruptArchive)
	}
	if err := integrityCheck(stagedDB); err != nil {
		return sum, fmt.Errorf("%w: %w", ErrCorruptArchive, err)
	}

	// The ownership the restored tree gets: the replaced directory's, which is
	// the account the server runs as.
	uid, gid := opts.OwnerUID, opts.OwnerGID
	if uid < 0 || gid < 0 {
		if info, err := os.Stat(opts.SandstormDir); err == nil {
			uid, gid = ownerOf(info)
		}
	}

	// Move the current data aside rather than deleting it (R5). A failure
	// here leaves everything in place.
	if _, err := os.Stat(opts.SandstormDir); err == nil {
		movedAside, err := moveAside(opts.SandstormDir, parent)
		if err != nil {
			return sum, err
		}
		sum.MovedAside = movedAside
	} else if !errors.Is(err, fs.ErrNotExist) {
		return sum, fmt.Errorf("checking %s: %w", opts.SandstormDir, err)
	}

	if err := os.Rename(staging, opts.SandstormDir); err != nil {
		// Put the old tree back: half a restore is worse than none.
		if sum.MovedAside != "" {
			if rerr := os.Rename(sum.MovedAside, opts.SandstormDir); rerr != nil {
				log.Error("could not move the previous data back after a failed restore",
					"moved-aside", sum.MovedAside,
					"error", rerr,
				)
			}
		}
		return sum, fmt.Errorf("moving the restored data into place: %w", err)
	}

	// The sandbox mount point is not part of a backup (R9); it must exist or
	// the launcher cannot mount anything.
	if err := os.MkdirAll(filepath.Join(opts.SandstormDir, "mnt"), 0755); err != nil {
		return sum, fmt.Errorf("creating the sandbox mount point: %w", err)
	}

	if uid >= 0 && gid >= 0 {
		if err := chownTree(opts.SandstormDir, uid, gid); err != nil {
			return sum, err
		}
	} else if os.Geteuid() == 0 {
		// Restoring into an empty localstatedir as root: the files would end
		// up root-owned and the server could not write to them. Say so
		// instead of guessing an account.
		log.Warn("restored tree is owned by root; pass --owner user:group to give it to the server's account")
	}

	// R6: a backup from an older release must be upgraded before it is used.
	sqlDB, err := database.OpenSQL(opts.DBPath)
	if err != nil {
		return sum, fmt.Errorf("opening the restored database: %w", err)
	}
	before, _, err := database.PendingMigrations(sqlDB)
	if err != nil {
		_ = sqlDB.Close()
		return sum, fmt.Errorf("reading the restored database version: %w", err)
	}
	if err := database.Migrate(sqlDB, log); err != nil {
		_ = sqlDB.Close()
		return sum, fmt.Errorf("migrating the restored database: %w", err)
	}
	sum.Migrated = true
	after, pending, err := database.PendingMigrations(sqlDB)
	if err != nil {
		_ = sqlDB.Close()
		return sum, fmt.Errorf("reading the migrated database version: %w", err)
	}
	if len(pending) != 0 {
		_ = sqlDB.Close()
		return sum, fmt.Errorf("restored database is at version %d with %d migration(s) still pending",
			after, len(pending))
	}
	if before == after {
		sum.Migrated = false
	}

	tx, err := database.OpenExistingSQL(sqlDB).Begin()
	if err != nil {
		_ = sqlDB.Close()
		return sum, fmt.Errorf("reading the restored database: %w", err)
	}
	grainIDs, err := tx.AllGrainIDs()
	if err == nil {
		pkgIDs, lerr := tx.AllPackageIDs()
		err = lerr
		sum.Packages = len(pkgIDs)
	}
	sum.Grains = len(grainIDs)
	tx.Rollback()
	closeErr := sqlDB.Close()
	if err != nil {
		return sum, fmt.Errorf("reading the restored database: %w", err)
	}
	if closeErr != nil {
		return sum, closeErr
	}

	// The env file stays outside the data directory. Only replace an existing
	// one: creating /etc configuration the operator never had is not this
	// command's business.
	stagedEnv := filepath.Join(opts.SandstormDir, "env")
	if _, err := os.Stat(stagedEnv); err == nil {
		writeEnv := opts.EnvFile != ""
		if writeEnv {
			if _, err := os.Stat(opts.EnvFile); err != nil {
				writeEnv = false
			}
		}
		if writeEnv {
			if err := copyFile(stagedEnv, opts.EnvFile, 0600); err != nil {
				return sum, fmt.Errorf("restoring the env file: %w", err)
			}
			if err := os.Remove(stagedEnv); err != nil {
				return sum, err
			}
			sum.EnvInstalled = true
		} else {
			sum.StagedEnvPath = stagedEnv
		}
	}

	if info, err := os.Stat(archive); err == nil {
		sum.Bytes = info.Size()
	}
	sum.Duration = time.Since(start)
	return sum, nil
}

// extractArchive unpacks the archive into dest and returns its manifest. Every
// entry is checked after cleaning: absolute names, ".." components and symlinks
// that resolve outside dest are refused (ErrUnsafeArchive). Symlinks are
// created after every other entry, so a link can never redirect the write of a
// file that follows it.
//
// Directory modes are not trusted (0755 is used), and group/other write bits
// are dropped from files, matching what the backup path stored.
func extractArchive(archive, dest string) (Manifest, error) {
	var manifest Manifest

	f, err := os.Open(archive)
	if err != nil {
		return manifest, fmt.Errorf("opening %s: %w", archive, err)
	}
	defer func() { _ = f.Close() }()

	zr, err := zstd.NewReader(f)
	if err != nil {
		return manifest, fmt.Errorf("%w: %s is not a zstd-compressed archive: %w", ErrCorruptArchive, archive, err)
	}
	defer zr.Close()

	type symlink struct {
		path   string
		target string
	}
	var symlinks []symlink

	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return manifest, fmt.Errorf("%w: %w", ErrCorruptArchive, err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}

		name := path.Clean(hdr.Name)
		if name == "." || name == "" {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return manifest, fmt.Errorf("%w: entry %q", ErrUnsafeArchive, hdr.Name)
		}
		dst := filepath.Join(dest, filepath.FromSlash(name))
		if !pathWithin(dest, dst) {
			return manifest, fmt.Errorf("%w: entry %q", ErrUnsafeArchive, hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0755); err != nil {
				return manifest, fmt.Errorf("%w: entry %q: %w", ErrCorruptArchive, hdr.Name, err)
			}

		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return manifest, fmt.Errorf("%w: entry %q: %w", ErrCorruptArchive, hdr.Name, err)
			}
			perm := fs.FileMode(hdr.Mode).Perm() &^ 0022
			out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
			if err != nil {
				return manifest, fmt.Errorf("%w: entry %q: %w", ErrCorruptArchive, hdr.Name, err)
			}
			var reader io.Reader = tr
			if name == ManifestPath {
				// The manifest is tiny; keep a copy to parse and write it
				// back so the restored tree records what it came from.
				data, err := io.ReadAll(io.LimitReader(tr, 1<<20))
				if err != nil {
					_ = out.Close()
					return manifest, fmt.Errorf("%w: reading the manifest: %w", ErrCorruptArchive, err)
				}
				if err := json.Unmarshal(data, &manifest); err != nil {
					_ = out.Close()
					return manifest, fmt.Errorf("%w: the manifest is not valid JSON: %w", ErrCorruptArchive, err)
				}
				reader = strings.NewReader(string(data))
			}
			_, copyErr := io.Copy(out, reader)
			closeErr := out.Close()
			if copyErr != nil {
				return manifest, fmt.Errorf("%w: entry %q: %w", ErrCorruptArchive, hdr.Name, copyErr)
			}
			if closeErr != nil {
				return manifest, closeErr
			}

		case tar.TypeSymlink:
			if err := checkSymlinkTarget(dest, dst, hdr.Linkname); err != nil {
				return manifest, err
			}
			symlinks = append(symlinks, symlink{path: dst, target: hdr.Linkname})

		default:
			// Hard links, devices, FIFOs: not part of a Tempest backup.
			continue
		}
	}

	for _, link := range symlinks {
		if err := os.MkdirAll(filepath.Dir(link.path), 0755); err != nil {
			return manifest, fmt.Errorf("%w: symlink %q: %w", ErrCorruptArchive, link.path, err)
		}
		if err := os.Symlink(link.target, link.path); err != nil {
			return manifest, fmt.Errorf("%w: symlink %q: %w", ErrCorruptArchive, link.path, err)
		}
	}

	if manifest.FormatVersion == 0 {
		return manifest, fmt.Errorf("%w: no %s at the archive root", ErrCorruptArchive, ManifestPath)
	}
	return manifest, nil
}

// integrityCheck opens the database at path and runs SQLite's integrity check.
func integrityCheck(path string) error {
	sqlDB, err := database.OpenSQL(path)
	if err != nil {
		return fmt.Errorf("opening the archived database: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	return database.IntegrityCheck(sqlDB)
}

// moveAside renames dir to <parent>/sandstorm.restore-<timestamp>, adding a
// counter if that name is taken, and returns the new path.
func moveAside(dir, parent string) (string, error) {
	base := filepath.Base(dir)
	stamp := time.Now().Format("20060102-150405")
	for i := 0; i < 100; i++ {
		name := base + ".restore-" + stamp
		if i > 0 {
			name = fmt.Sprintf("%s-%d", name, i)
		}
		target := filepath.Join(parent, name)
		if _, err := os.Stat(target); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err := os.Rename(dir, target); err != nil {
			return "", fmt.Errorf("moving %s aside: %w", dir, err)
		}
		return target, nil
	}
	return "", fmt.Errorf("moving %s aside: too many existing backups", dir)
}

// chownTree gives everything below root to uid:gid. Symlinks are changed with
// Lchown so their targets are never touched.
func chownTree(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := os.Lchown(path, uid, gid); err != nil { //nolint:gosec // path is inside the staged restore tree, just validated
			return fmt.Errorf("changing ownership of %s: %w", path, err)
		}
		return nil
	})
}

// ownerOf returns the uid and gid that own info, or -1, -1 when the platform
// does not expose them.
func ownerOf(info fs.FileInfo) (int, int) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), int(st.Gid)
	}
	return -1, -1
}

// pathWithin reports whether child is inside parent (after cleaning).
func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkSymlinkTarget rejects a symlink whose target is absolute or resolves
// outside dest.
func checkSymlinkTarget(dest, linkPath, target string) error {
	if target == "" {
		return fmt.Errorf("%w: symlink %q is empty", ErrUnsafeArchive, linkPath)
	}
	if filepath.IsAbs(target) {
		return fmt.Errorf("%w: symlink %q points at %q", ErrUnsafeArchive, linkPath, target)
	}
	resolved := filepath.Join(filepath.Dir(linkPath), target)
	if !pathWithin(dest, resolved) {
		return fmt.Errorf("%w: symlink %q points at %q", ErrUnsafeArchive, linkPath, target)
	}
	return nil
}
