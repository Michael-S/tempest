package servermain

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// renameDir is os.Rename, separated so tests can simulate a cross-device
// rename (EXDEV) between the unpack scratch directory and the packages
// directory without needing two real filesystems.
var renameDir = os.Rename

// moveDir moves the directory src to dest. A plain rename is attempted first;
// when rename fails with EXDEV (tempDir and packagesDir on different
// filesystems), the tree is copied recursively and then the source is removed.
func moveDir(src, dest string) error {
	err := renameDir(src, dest)
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.EXDEV) {
		return err
	}
	if err := copyTree(dest, src); err != nil {
		_ = os.RemoveAll(dest)
		return fmt.Errorf("copying %s to %s after cross-device rename: %w", src, dest, err)
	}
	if err := os.RemoveAll(src); err != nil {
		return fmt.Errorf("removing %s after cross-device copy: %w", src, err)
	}
	return nil
}

// copyTree recursively copies the directory src to dest, preserving file
// modes, modification times and symlinks (without following them).
func copyTree(dest, src string) error {
	type dirTime struct {
		path string
		info fs.FileInfo
	}
	var dirs []dirTime

	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.Mkdir(target, info.Mode().Perm()); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			dirs = append(dirs, dirTime{path: target, info: info})
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			// #nosec G122 -- target is derived from the WalkDir entry under the caller's root; WalkTree copies the tree for backup/restore of the owner's own grain directories.
			if err := os.Symlink(link, target); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := copyRegularFile(path, target, info); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported file type %s at %s", info.Mode().Type(), path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Restore directory times after their contents were written (deepest
	// directories first, since writing children updates parent mtimes).
	for i := len(dirs) - 1; i >= 0; i-- {
		mod := dirs[i].info.ModTime()
		if err := os.Chtimes(dirs[i].path, mod, mod); err != nil {
			return err
		}
	}
	return nil
}

func copyRegularFile(src, dest string, info fs.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	mod := info.ModTime()
	return os.Chtimes(dest, mod, mod)
}
