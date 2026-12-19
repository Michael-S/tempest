package database

// This file contains SQL query wrappers for queries_packages.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/appids"
	"zenhack.net/go/tempest/internal/common/types"
)

// AddPackage adds a package to the database, initially marked as not ready.
// The caller must then move the extracted package to the right location,
// and then call ReadyPackage to complete installation.
//
// It is idempotent: installing a package that is already present updates its
// metadata in place (so reinstalling a pre-M1-06 package fills in its appId)
// and keeps the original install time, rather than failing on the primary
// key.
//
// AppID and Owner come from the caller (only the install path knows them);
// the version columns are always derived from the manifest, which is the
// single source of truth for them. A zero InstallTime is stored as NULL,
// meaning unknown (legacy imports with no timestamp).
func (tx Tx) AddPackage(pkg Package) error {
	manifestBlob, err := encodeCapnp(pkg.Manifest)
	if err != nil {
		return err
	}
	var (
		owner       any
		installTime any
	)
	if pkg.Owner != "" {
		owner = string(pkg.Owner)
	}
	if !pkg.InstallTime.IsZero() {
		installTime = pkg.InstallTime.Unix()
	}
	_, err = tx.sqlTx.Exec(
		`INSERT INTO
			packages(id, appId, appVersion, minUpgradableAppVersion,
				ownerAccountId, installTime, manifest, ready)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				appId = CASE WHEN excluded.appId != '' THEN excluded.appId
					ELSE packages.appId END,
				appVersion = excluded.appVersion,
				minUpgradableAppVersion = excluded.minUpgradableAppVersion,
				-- A global row (NULL owner) stays global: reinstalling it as a
				-- private package must not take it away from other users.
				ownerAccountId = CASE
					WHEN packages.ownerAccountId IS NULL THEN NULL
					ELSE COALESCE(excluded.ownerAccountId,
						packages.ownerAccountId)
				END,
				installTime = COALESCE(packages.installTime,
					excluded.installTime)
		`,
		pkg.ID,
		pkg.AppID,
		int64(pkg.Manifest.AppVersion()),
		int64(pkg.Manifest.MinUpgradableAppVersion()),
		owner,
		installTime,
		manifestBlob,
		false,
	)
	return exc.WrapError("AddPackage", err)
}

func (tx Tx) ReadyPackage(id types.ID[Package]) error {
	_, err := tx.sqlTx.Exec(`UPDATE packages SET ready = true WHERE id = ?`, id)
	return exc.WrapError("ReadyPackage", err)
}

// packageColumns is the column list every package query selects, in the order
// scanPackage expects. Keeping it explicit (no SELECT *) means a future
// column does not silently shift a scan.
const packageColumns = `id, appId, appVersion, minUpgradableAppVersion,
	ownerAccountId, installTime, manifest`

// rowScanner is the subset of sql.Row/sql.Rows that scanPackage needs.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanPackage reads one row of packageColumns into a Package, appending any
// extra destinations the caller needs (e.g. ready).
//
// The new columns are nullable in databases created before M1-06, so they are
// scanned through sql.Null*; an absent value becomes the zero value documented
// on Package.
func scanPackage(row rowScanner, extra ...any) (Package, error) {
	var (
		pkg           Package
		appID         sql.NullString
		appVersion    sql.NullInt64
		minUpgradable sql.NullInt64
		owner         sql.NullString
		installTime   sql.NullInt64
		manifestBlob  []byte
	)
	dest := []any{
		&pkg.ID,
		&appID,
		&appVersion,
		&minUpgradable,
		&owner,
		&installTime,
		&manifestBlob,
	}
	dest = append(dest, extra...)
	if err := row.Scan(dest...); err != nil {
		return Package{}, err
	}
	pkg.AppID = appID.String
	pkg.AppVersion = uint32(appVersion.Int64)
	pkg.MinUpgradableAppVersion = uint32(minUpgradable.Int64)
	pkg.Owner = types.AccountID(owner.String)
	// 0 and NULL both mean "unknown"; an epoch timestamp would be a lie.
	if installTime.Valid && installTime.Int64 != 0 {
		pkg.InstallTime = time.Unix(installTime.Int64, 0)
	}
	var err error
	pkg.Manifest, err = decodeCapnp[spk.Manifest](manifestBlob)
	if err != nil {
		return Package{}, err
	}
	return pkg, nil
}

// PackageByID returns the stored manifest for id, and whether the package is
// ready for use. It returns sql.ErrNoRows if there is no such package.
func (tx Tx) PackageByID(id types.ID[Package]) (pkg Package, ready bool, err error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+packageColumns+`, ready FROM packages WHERE id = ?`,
		id,
	)
	pkg, err = scanPackage(row, &ready)
	if err != nil {
		return Package{}, false, exc.WrapError("PackageByID", err)
	}
	return pkg, ready, nil
}

// ErrNoSuchPackage is returned when a query names an app id that no installed
// package has. Callers should treat it as a not-found outcome, not a database
// failure.
var ErrNoSuchPackage = errors.New("no such package")

// ErrPackageInUse is returned when a package cannot be deleted because at
// least one grain still references it. Both live and trashed grains count:
// a trashed grain can be restored, so its package must stay installed.
var ErrPackageInUse = errors.New("package is still in use by grains")

// PackagesByAppId returns every installed package whose appId matches, newest
// appVersion first. An unknown appId yields an empty list and no error.
func (tx Tx) PackagesByAppId(appID string) ([]Package, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+packageColumns+` FROM packages
		WHERE appId = ?
		ORDER BY appVersion DESC, id`,
		appID,
	)
	if err != nil {
		return nil, exc.WrapError("PackagesByAppId", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Package
	for rows.Next() {
		pkg, err := scanPackage(rows)
		if err != nil {
			return nil, exc.WrapError("PackagesByAppId", err)
		}
		ret = append(ret, pkg)
	}
	return ret, exc.WrapError("PackagesByAppId", rows.Err())
}

// PackagesByAppIDs returns every installed package whose appId is one of
// appIDs, newest appVersion first. It is the alias-aware counterpart of
// PackagesByAppId: callers pass appids.Aliases(appID) so packages signed with
// a replacement app ID are considered alongside the original. An empty list
// yields an empty result and no error.
func (tx Tx) PackagesByAppIDs(appIDs []string) ([]Package, error) {
	if len(appIDs) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(appIDs)), ",")
	args := make([]any, 0, len(appIDs))
	for _, appID := range appIDs {
		args = append(args, appID)
	}
	rows, err := tx.sqlTx.Query(
		`SELECT `+packageColumns+` FROM packages
		WHERE appId IN (`+placeholders+`)
		ORDER BY appVersion DESC, id`,
		args...,
	)
	if err != nil {
		return nil, exc.WrapError("PackagesByAppIDs", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Package
	for rows.Next() {
		pkg, err := scanPackage(rows)
		if err != nil {
			return nil, exc.WrapError("PackagesByAppIDs", err)
		}
		ret = append(ret, pkg)
	}
	return ret, exc.WrapError("PackagesByAppIDs", rows.Err())
}

// NewestPackageForApp returns the installed package with the highest
// appVersion for the app. It returns ErrNoSuchPackage if the app has no
// installed package.
func (tx Tx) NewestPackageForApp(appID string) (Package, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+packageColumns+` FROM packages
		WHERE appId = ?
		ORDER BY appVersion DESC, id
		LIMIT 1`,
		appID,
	)
	pkg, err := scanPackage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Package{}, ErrNoSuchPackage
	}
	if err != nil {
		return Package{}, exc.WrapError("NewestPackageForApp", err)
	}
	return pkg, nil
}

// PackagesWithoutAppId returns the packages whose appId is unknown: rows that
// predate M1-06, or imported rows whose snapshot had no appId. The startup
// backfill uses it to fill versions from the manifest on disk.
func (tx Tx) PackagesWithoutAppId() ([]Package, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT ` + packageColumns + ` FROM packages
		WHERE appId IS NULL OR appId = ''`,
	)
	if err != nil {
		return nil, exc.WrapError("PackagesWithoutAppId", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Package
	for rows.Next() {
		pkg, err := scanPackage(rows)
		if err != nil {
			return nil, exc.WrapError("PackagesWithoutAppId", err)
		}
		ret = append(ret, pkg)
	}
	return ret, exc.WrapError("PackagesWithoutAppId", rows.Err())
}

// SetPackageVersions updates the version columns denormalised from the
// package manifest. The startup backfill uses it for rows whose appId cannot
// be recovered (cf. PackagesWithoutAppId).
func (tx Tx) SetPackageVersions(id types.ID[Package], appVersion, minUpgradableAppVersion uint32) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE packages
		SET appVersion = ?, minUpgradableAppVersion = ?
		WHERE id = ?`,
		int64(appVersion),
		int64(minUpgradableAppVersion),
		id,
	)
	return exc.WrapError("SetPackageVersions", err)
}

// CredentialPackages returns the packages visible to the user associated with
// the credential: packages they installed plus global packages.
//
// A NULL ownerAccountId means "installed globally" (by an admin, or imported
// from Sandstorm, where apps are server-wide) and is visible to everyone.
// This is the backward-compatibility rule for rows created before per-user
// ownership existed.
func (tx Tx) CredentialPackages(cred types.Credential) ([]Package, error) {
	accountID, err := tx.CredentialAccount(cred)
	if err != nil {
		return nil, err
	}
	return tx.AccountPackages(accountID)
}

// AccountPackages returns the packages visible to accountID: packages the
// account installed plus global packages (NULL ownerAccountId). Unlike
// CredentialPackages it never creates an account; read paths that already
// resolved the caller's session use it.
func (tx Tx) AccountPackages(accountID types.AccountID) ([]Package, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+packageColumns+` FROM packages
		WHERE ownerAccountId IS NULL OR ownerAccountId = ?
		ORDER BY appId, appVersion DESC`,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("AccountPackages", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Package
	for rows.Next() {
		pkg, err := scanPackage(rows)
		if err != nil {
			return nil, exc.WrapError("AccountPackages", err)
		}
		ret = append(ret, pkg)
	}
	return ret, exc.WrapError("AccountPackages", rows.Err())
}

// GlobalPackages returns only the globally installed packages
// (ownerAccountId IS NULL). It is the explicit global-install visibility
// scope (M11-02b); unlike AccountPackages it never includes per-user rows.
func (tx Tx) GlobalPackages() ([]Package, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT ` + packageColumns + ` FROM packages
		WHERE ownerAccountId IS NULL
		ORDER BY appId, appVersion DESC`,
	)
	if err != nil {
		return nil, exc.WrapError("GlobalPackages", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Package
	for rows.Next() {
		pkg, err := scanPackage(rows)
		if err != nil {
			return nil, exc.WrapError("GlobalPackages", err)
		}
		ret = append(ret, pkg)
	}
	return ret, exc.WrapError("GlobalPackages", rows.Err())
}

// PackageWithUsage is one installed package plus how many grains reference it.
// It is what the admin apps page lists (M3-07c).
type PackageWithUsage struct {
	Package
	GrainCount int
}

// AllPackages returns every installed package, with its grain count, ordered
// by app id then newest version. Unlike CredentialPackages it is not filtered
// by owner: the admin apps page lists global and per-user installs alike.
// Counts include trashed grains, matching CountGrainsForPackage, so a row with
// a non-zero count cannot be uninstalled.
func (tx Tx) AllPackages() ([]PackageWithUsage, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT ` + packageColumns + `,
			(SELECT count(*) FROM grains WHERE grains.packageId = packages.id)
		FROM packages
		ORDER BY appId, appVersion DESC, id`,
	)
	if err != nil {
		return nil, exc.WrapError("AllPackages", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []PackageWithUsage
	for rows.Next() {
		var row PackageWithUsage
		var count int64
		pkg, err := scanPackage(rows, &count)
		if err != nil {
			return nil, exc.WrapError("AllPackages", err)
		}
		row.Package = pkg
		row.GrainCount = int(count)
		ret = append(ret, row)
	}
	return ret, exc.WrapError("AllPackages", rows.Err())
}

// CountGrainsForPackage returns how many grains reference pkgID. It counts
// both live and trashed grains: a trashed grain can still be restored, so it
// keeps the package installed just as a live one does. It is the check that
// makes Package deletion safe; see DeletePackage.
func (tx Tx) CountGrainsForPackage(pkgID types.ID[Package]) (int, error) {
	var n int
	err := tx.sqlTx.QueryRow(
		`SELECT count(*) FROM grains WHERE packageId = ?`, pkgID,
	).Scan(&n)
	return n, exc.WrapError("CountGrainsForPackage", err)
}

// DeletePackage removes the package row. It returns ErrPackageInUse if any
// grain (live or trashed) still references it; the check runs inside the same
// transaction as the delete, so a grain cannot be created in between.
//
// The explicit check is still required even though every connection enforces
// foreign keys: grains.packageId REFERENCES packages(id) has no ON DELETE
// clause, so a plain DELETE would fail with SQLite's raw "FOREIGN KEY
// constraint failed", while this API promises the friendly ErrPackageInUse.
// Nothing cascades to grains; the caller must trash and permanently delete
// them first.
//
// It returns ErrNoSuchPackage if no row has the given id.
func (tx Tx) DeletePackage(pkgID types.ID[Package]) error {
	n, err := tx.CountGrainsForPackage(pkgID)
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: %d grain(s)", ErrPackageInUse, n)
	}
	result, err := tx.sqlTx.Exec(`DELETE FROM packages WHERE id = ?`, pkgID)
	if err != nil {
		return exc.WrapError("DeletePackage", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return exc.WrapError("DeletePackage", err)
	}
	if affected == 0 {
		return ErrNoSuchPackage
	}
	return nil
}

// GrainUpdate describes an available app update for one grain. It is what the
// shell turns into an "Update available" badge.
type GrainUpdate struct {
	GrainID     types.GrainID
	Title       string
	AppID       string
	FromVersion uint32
	ToVersion   uint32
	ToPackageID types.ID[Package]
	// Upgradable is false when the target package requires a newer starting
	// version than the grain currently runs (minUpgradableAppVersion >
	// FromVersion). The grain is then listed only so the UI can explain why
	// the update is impossible.
	Upgradable bool
}

// UpdatableGrains returns one GrainUpdate for each live grain in the account's
// keyring that has a newer installed version of its app, newest target first.
//
// "Visible" follows M1-07: an admin sees every package, everyone else sees
// their own packages plus global (NULL owner) packages. Grains whose package
// has no appId are skipped: an empty appId means "unknown" (legacy import),
// and matching all unknown ids to each other would invent updates between
// unrelated apps.
//
// The query is scoped to the account's keyring, so shared grains appear too,
// and trashed grains are skipped (an update would leave them unrunnable).
func (tx Tx) UpdatableGrains(accountID types.AccountID) ([]GrainUpdate, error) {
	// Determine visibility. An unknown account sees only global packages,
	// like a newly created visitor account; it owns nothing yet.
	role := types.RoleVisitor
	err := tx.sqlTx.QueryRow(
		`SELECT role FROM accounts WHERE id = ?`, accountID,
	).Scan(&role)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, exc.WrapError("UpdatableGrains: role", err)
	}

	// newestVisible maps canonical appId to the newest ready package the
	// account may use. Only the columns the comparison needs are read: this
	// runs on every keyring sync, and decoding every package's manifest here
	// would be wasted work. Keys are resolved through the Sandstorm app-ID
	// replacement table so an old package and its replacement compete by
	// appVersion under one app.
	type target struct {
		id            types.ID[Package]
		appVersion    uint32
		minUpgradable uint32
	}
	newestVisible := make(map[string]target)
	query := `SELECT id, appId, appVersion, minUpgradableAppVersion
		FROM packages WHERE ready = true`
	args := []any{}
	if !role.Encompasses(types.RoleAdmin) {
		query += ` AND (ownerAccountId IS NULL OR ownerAccountId = ?)`
		args = append(args, accountID)
	}
	query += ` ORDER BY appVersion DESC, id`
	rows, err := tx.sqlTx.Query(query, args...)
	if err != nil {
		return nil, exc.WrapError("UpdatableGrains: packages", err)
	}
	for rows.Next() {
		var (
			id            types.ID[Package]
			appID         sql.NullString
			appVersion    sql.NullInt64
			minUpgradable sql.NullInt64
		)
		if err := rows.Scan(&id, &appID, &appVersion, &minUpgradable); err != nil {
			_ = rows.Close()
			return nil, exc.WrapError("UpdatableGrains: packages", err)
		}
		if appID.String == "" {
			continue
		}
		canonical := appids.Resolve(appID.String)
		// Ordered newest first, so the first row per canonical appId wins.
		if _, ok := newestVisible[canonical]; !ok {
			newestVisible[canonical] = target{
				id:            id,
				appVersion:    uint32(appVersion.Int64),
				minUpgradable: uint32(minUpgradable.Int64),
			}
		}
	}
	if err := rows.Close(); err != nil {
		return nil, exc.WrapError("UpdatableGrains: packages", err)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("UpdatableGrains: packages", err)
	}

	// Grains in the account's keyring, with the app identity of the package
	// they currently run. One keyring entry per (grain, account), so no
	// duplicates; shared grains are included.
	rows, err = tx.sqlTx.Query(
		`SELECT grains.id, grains.title, grains.packageId,
			packages.appId, packages.appVersion
		FROM grains
		JOIN packages ON packages.id = grains.packageId
		JOIN keyringEntries ON keyringEntries.id = grains.id
		JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
		WHERE keyringEntries.accountId = ?
			AND sturdyRefs.objectId IS NULL
			AND sturdyRefs.ownerType = 'userkeyring'
			AND (sturdyRefs.expires IS NULL OR sturdyRefs.expires > ?)
			AND grains.deletedAt IS NULL
		ORDER BY grains.title`,
		accountID,
		time.Now().Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("UpdatableGrains: grains", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []GrainUpdate
	for rows.Next() {
		var (
			update  GrainUpdate
			pkgID   types.ID[Package]
			appID   sql.NullString
			fromVer sql.NullInt64
		)
		if err := rows.Scan(
			&update.GrainID,
			&update.Title,
			&pkgID,
			&appID,
			&fromVer,
		); err != nil {
			return nil, exc.WrapError("UpdatableGrains: grains", err)
		}
		update.AppID = appID.String
		update.FromVersion = uint32(fromVer.Int64)
		if update.AppID == "" {
			// Unknown app identity: never match it to another package.
			continue
		}
		target, ok := newestVisible[appids.Resolve(update.AppID)]
		if !ok || target.id == pkgID || target.appVersion <= update.FromVersion {
			continue
		}
		update.ToVersion = target.appVersion
		update.ToPackageID = target.id
		update.Upgradable = target.minUpgradable <= update.FromVersion
		ret = append(ret, update)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("UpdatableGrains: grains", err)
	}

	// Newest target first, then title, so the shell shows the most
	// interesting updates at the top regardless of map iteration.
	sort.SliceStable(ret, func(i, j int) bool {
		if ret[i].ToVersion != ret[j].ToVersion {
			return ret[i].ToVersion > ret[j].ToVersion
		}
		return ret[i].Title < ret[j].Title
	})
	return ret, nil
}
