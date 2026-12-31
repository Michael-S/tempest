package servermain

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/pkg/exp/spk"
)

// InstallPackageFile unpacks and installs an .spk file, using the same steps
// as UserSession.installPackage: verify the package signature with spk.Unpack,
// check the API version, insert the package row, move the extracted tree into
// packagesDir and mark the row ready. owner is empty for a global install; a
// non-empty owner installs privately for that account.
//
// It is exported for the offline `tempest install-package` CLI (M5-07): the
// server's own upload path streams through install-app.go, but an air-gapped
// operator can install a package from a local file with this helper.
func InstallPackageFile(
	db database.DB,
	filePath, tempDir, packagesDir string,
	owner types.AccountID,
) (types.ID[database.Package], error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("opening %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	if err := os.MkdirAll(tempDir, 0700); err != nil {
		return "", fmt.Errorf("creating temp directory %s: %w", tempDir, err)
	}
	meta, err := spk.Unpack(tempDir, f)
	if err != nil {
		return "", fmt.Errorf("unpacking package: %w", err)
	}
	var unpackedDir = meta.Dir
	defer func() {
		if unpackedDir != "" {
			_ = os.RemoveAll(unpackedDir)
			_ = os.RemoveAll(filepath.Dir(unpackedDir))
		}
	}()
	if err := checkApiVersion(meta.Manifest); err != nil {
		return "", err
	}

	id := types.ID[database.Package](meta.Hash.ID())

	tx, err := db.BeginWrite()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if owner != "" {
		if _, err := tx.AccountRole(owner); err != nil {
			return "", fmt.Errorf("owner account %s: %w", owner, err)
		}
	}
	if err := tx.AddPackage(database.Package{
		ID:          id,
		AppID:       meta.AppID.String(),
		Owner:       owner,
		InstallTime: time.Now(),
		Manifest:    meta.Manifest,
	}); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}

	dest := filepath.Join(packagesDir, string(id))
	if _, err := os.Stat(dest); os.IsNotExist(err) {
		if err := os.MkdirAll(packagesDir, 0700); err != nil {
			return "", fmt.Errorf("creating packages directory: %w", err)
		}
		if err := moveDir(meta.Dir, dest); err != nil {
			return "", fmt.Errorf("installing package files: %w", err)
		}
		unpackedDir = ""
		_ = os.RemoveAll(filepath.Dir(meta.Dir))
	} else if err != nil {
		return "", fmt.Errorf("checking package directory: %w", err)
	}
	// Otherwise it is already installed on disk; keep the existing copy and
	// let the deferred cleanup remove the fresh one.

	tx, err = db.BeginWrite()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := tx.ReadyPackage(id); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}
