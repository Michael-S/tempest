// Package backup creates and restores whole-server backups: the database, the
// package images, every grain's data, the session key and the env file, in one
// streaming archive (M5-04).
//
// The archive is Tempest's own format (a manifest at the root, then the trees
// named after the directories they came from). It is not Sandstorm's backup
// format, so a Sandstorm backup is not restorable here; the data inside it is
// imported with `sandstorm-import-tool` instead.
package backup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// TreeEntry is one filesystem entry below a directory being archived.
type TreeEntry struct {
	// Rel is the slash-separated path relative to the walked root.
	Rel string
	// Path is the entry's path on disk.
	Path string
	// Info is the Lstat result for the entry.
	Info fs.FileInfo
	// Link is the symlink's target; empty for every other entry kind.
	Link string
}

// WalkTree calls fn for every entry below root, in lexical order, never for
// root itself. A root that does not exist yields no entries and no error: a
// grain that has never started (or a package directory that was never created)
// has nothing to archive, which is not a failure.
//
// Symlinks are reported with their target, never followed. Sockets, FIFOs and
// device nodes are skipped: they are not persistent data and cannot be
// recreated usefully.
//
// The per-grain backup download (M1-03a) and the whole-server backup share this
// walk, so both archives agree on what a grain's data is.
func WalkTree(root string, fn func(TreeEntry) error) error {
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	return filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}

		entry := TreeEntry{
			Rel:  filepath.ToSlash(rel),
			Path: path,
			Info: info,
		}
		switch mode := info.Mode(); {
		case mode.IsDir(), mode.IsRegular():
		case mode&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			entry.Link = target
		default:
			return nil
		}
		return fn(entry)
	})
}
