package servermain

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// uninstallNoSuchPackage is the refusal reason for a package id that no row
// has. Callers map it to 404 (the admin page) rather than 409.
const uninstallNoSuchPackage = "no such app is installed"

// uninstallPackage applies M1-09's access and usage rules and, when they pass,
// deletes pkgID inside tx.
//
// A non-empty reason is a normal refusal (the package is missing, the caller
// may not see it, it is global and the caller is not an admin, or grains still
// use it); err is reserved for database failures. Callers commit the
// transaction themselves, so the check and the delete are atomic.
//
// It is shared by UserSession.uninstallPackage (capnp) and the admin apps page
// (M3-07c). The HTML page cannot call the capnp method, and duplicating the
// rule in two places is how the two would drift apart.
func (s *server) uninstallPackage(
	tx database.Tx,
	role types.Role,
	accountID types.AccountID,
	pkgID types.ID[database.Package],
) (pkg database.Package, reason string, err error) {
	pkg, _, err = tx.PackageByID(pkgID)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, database.ErrNoSuchPackage) {
		return database.Package{}, uninstallNoSuchPackage, nil
	}
	if err != nil {
		return database.Package{}, "", err
	}

	// The capability that named the package may outlive the list that
	// produced it, so list filtering is not an access check. A global
	// package (NULL owner, including every legacy-imported app) is
	// admin-only; a private package belongs to its owner.
	if !packageAccessibleTo(role, accountID, pkg) {
		return pkg, ErrInsufficientRole.Error(), nil
	}
	if pkg.Owner == "" && !role.Encompasses(types.RoleAdmin) {
		return pkg, "only an admin can uninstall an app installed for everyone", nil
	}

	n, err := tx.CountGrainsForPackage(pkg.ID)
	if err != nil {
		return pkg, "", err
	}
	if n > 0 {
		return pkg, fmt.Sprintf(
			"%d grain(s) still use this app; move them to the trash and delete them first",
			n,
		), nil
	}

	if err := tx.DeletePackage(pkg.ID); err != nil {
		if errors.Is(err, database.ErrPackageInUse) {
			return pkg, err.Error(), nil
		}
		return pkg, "", err
	}
	return pkg, "", nil
}

// removePackageDir deletes an uninstalled package's directory. The row is
// already gone, so the package is no longer visible even if the removal fails;
// the directory is inert without a row, so it is logged and left rather than
// resurrecting the row.
func (s *server) removePackageDir(pkgID types.ID[database.Package]) {
	dir := filepath.Join(s.packagesDir(), string(pkgID))
	if err := os.RemoveAll(dir); err != nil {
		s.log.Error(
			"uninstall: removing package directory failed",
			"pkg", string(pkgID),
			"path", dir,
			"error", err,
		)
	}
}
