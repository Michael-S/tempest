package servermain

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"capnproto.org/go/capnp/v3"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// backfillPackageMetadata fills the package metadata columns for rows that
// predate M1-06.
//
// appVersion and minUpgradableAppVersion are recovered from the package
// manifest on disk (the same file Sandstorm writes into every installed
// package). appId cannot be recovered: it is the package's signing key, which
// only exists in the spk's signature, not in the manifest. Such packages keep
// an empty appId, which means "unknown": they cannot be updated in place and
// must be removed and reinstalled. A warning naming the package id is logged.
//
// A row whose manifest cannot be read is warned about and skipped rather than
// failing startup: one broken package directory must not keep the server down.
func backfillPackageMetadata(db database.DB, log *slog.Logger) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("backfill: beginning transaction: %w", err)
	}
	defer tx.Rollback()

	pkgs, err := tx.PackagesWithoutAppId()
	if err != nil {
		return err
	}
	for _, pkg := range pkgs {
		path := filepath.Join(packagesDir, string(pkg.ID), "sandstorm-manifest")
		buf, err := os.ReadFile(path)
		if err != nil {
			log.Warn("cannot backfill package metadata: manifest unreadable",
				"package", pkg.ID,
				"error", err,
			)
			continue
		}
		msg, err := capnp.Unmarshal(buf)
		if err != nil {
			log.Warn("cannot backfill package metadata: manifest does not parse",
				"package", pkg.ID,
				"error", err,
			)
			continue
		}
		manifest, err := spk.ReadRootManifest(msg)
		if err != nil {
			log.Warn("cannot backfill package metadata: manifest does not parse",
				"package", pkg.ID,
				"error", err,
			)
			continue
		}
		if err := tx.SetPackageVersions(
			types.ID[database.Package](pkg.ID),
			manifest.AppVersion(),
			manifest.MinUpgradableAppVersion(),
		); err != nil {
			return err
		}
		log.Warn("package has no app id; it cannot be updated in place and must be removed and reinstalled",
			"package", pkg.ID,
			"appVersion", manifest.AppVersion(),
		)
	}
	return tx.Commit()
}
