package database

// This file contains wrappers for SQL queries

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"capnproto.org/go/capnp/v3/packed"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/appids"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
	"zenhack.net/go/util/exn"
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
	defer rows.Close()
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
	defer rows.Close()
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
	defer rows.Close()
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
	defer rows.Close()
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
	defer rows.Close()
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
			rows.Close()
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
	defer rows.Close()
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

type NewGrain struct {
	GrainID types.GrainID
	PkgID   types.ID[Package]
	OwnerID types.AccountID
	Title   string
}

type NewAccount struct {
	ID      types.AccountID
	Role    types.Role
	Profile identity.Profile
}

type NewCredential struct {
	AccountID  types.AccountID
	Login      bool
	Credential types.Credential
}

func (tx Tx) AddAccount(a NewAccount) error {
	profile, err := encodeCapnp(a.Profile)
	if err != nil {
		return err
	}
	_, err = tx.sqlTx.Exec(
		`INSERT INTO accounts
			( id
			, role
			, profile
			)
			VALUES (?, ?, ?)`,
		a.ID,
		a.Role,
		profile,
	)
	return err
}

func (tx Tx) AddCredential(c NewCredential) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO credentials
			( accountId
			, login
			, type
			, scopedId
			)
			VALUES (?, ?, ?, ?)`,
		c.AccountID,
		c.Login,
		c.Credential.Type,
		c.Credential.ScopedID,
	)
	return err
}

// AddAnonymousAccount creates a visitor account for a guest identity (M2-05)
// with the given profile, plus its anonymous credential marked login = false.
// The credential exists so the session and any redeemed grants have an account
// to hang off; it must never authenticate a login. The caller supplies the id
// because the display name ("Anonymous <suffix>") is derived from it.
func (tx Tx) AddAnonymousAccount(
	id types.AccountID,
	profile identity.Profile,
	cred types.Credential,
) error {
	if err := tx.AddAccount(NewAccount{
		ID:      id,
		Role:    types.RoleVisitor,
		Profile: profile,
	}); err != nil {
		return err
	}
	return tx.AddCredential(NewCredential{
		AccountID:  id,
		Login:      false,
		Credential: cred,
	})
}

func (tx Tx) AddGrain(g NewGrain) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO grains(id, packageId, title, ownerId) VALUES (?, ?, ?, ?)`,
		g.GrainID, g.PkgID, g.Title, g.OwnerID,
	)
	if err != nil {
		return err
	}
	return tx.AccountKeyring(g.OwnerID).AttachGrain(g.GrainID, nil)
}

// GrainPackageID returns the package id for the specified grain
func (tx Tx) GrainPackageID(grainID types.GrainID) (string, error) {
	row := tx.sqlTx.QueryRow("SELECT packageId FROM grains WHERE id = ?", grainID)
	var result string
	err := row.Scan(&result)
	return result, exc.WrapError("GrainPackageID", err)
}

// GrainAppInfo returns the app identity and version of the package the grain
// currently runs, plus the package id. It joins grains to packages; a grain
// whose package row is missing (only possible after manual database surgery,
// since grains.packageId references packages) is reported as ErrNoSuchGrain.
func (tx Tx) GrainAppInfo(grainID types.GrainID) (appID string, appVersion uint32, packageID types.ID[Package], err error) {
	var (
		appIDCol      sql.NullString
		appVersionCol sql.NullInt64
	)
	err = tx.sqlTx.QueryRow(
		`SELECT packages.appId, packages.appVersion, grains.packageId
		FROM grains
		JOIN packages ON packages.id = grains.packageId
		WHERE grains.id = ?`,
		grainID,
	).Scan(&appIDCol, &appVersionCol, &packageID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, "", ErrNoSuchGrain
	}
	if err != nil {
		return "", 0, "", exc.WrapError("GrainAppInfo", err)
	}
	return appIDCol.String, uint32(appVersionCol.Int64), packageID, nil
}

// SetGrainPackage points the grain at a different package: the update path.
// The grain's directory, keyring grants and sessions are untouched; callers
// are responsible for stopping the running container first and for having
// written a backup.
//
// ErrNoSuchGrain is returned when no grain has the given id. ErrNoSuchPackage
// is returned when the target package has no row. Foreign keys are enforced,
// so the UPDATE would fail anyway, but with SQLite's raw "FOREIGN KEY
// constraint failed" instead of the documented ErrNoSuchPackage; the explicit
// check keeps the error type part of the API.
func (tx Tx) SetGrainPackage(grainID types.GrainID, packageID types.ID[Package]) error {
	var exists int
	err := tx.sqlTx.QueryRow(
		`SELECT 1 FROM packages WHERE id = ?`, packageID,
	).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoSuchPackage
	}
	if err != nil {
		return exc.WrapError("SetGrainPackage: target package", err)
	}

	result, err := tx.sqlTx.Exec(
		`UPDATE grains SET packageId = ? WHERE id = ?`,
		packageID,
		grainID,
	)
	if err != nil {
		return exc.WrapError("SetGrainPackage", err)
	}
	// SQLite reports matched rows, so a grain already on packageID still
	// reports 1. Zero means the grain id does not exist.
	n, err := result.RowsAffected()
	if err != nil {
		return exc.WrapError("SetGrainPackage", err)
	}
	if n == 0 {
		return ErrNoSuchGrain
	}
	return nil
}

func (tx Tx) GrainInfo(grainID types.GrainID) (GrainInfo, error) {
	var result GrainInfo
	result.ID = grainID
	row := tx.sqlTx.QueryRow("SELECT title, ownerId FROM grains WHERE id = ?", grainID)
	err := row.Scan(&result.Title, &result.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return result, ErrNoSuchGrain
	}
	return result, exc.WrapError("GrainInfo", err)
}

// AccountGrainTitleExists reports whether the account's keyring holds a grain
// with the given title. Restore uses it to avoid creating a second grain with
// the same name as one the caller already has.
//
// The check is scoped to the account's keyring, not the whole table: titles
// are only unique-looking within the list the shell shows a user, and two
// accounts may legitimately have grains with the same name.
func (tx Tx) AccountGrainTitleExists(accountID types.AccountID, title string) (bool, error) {
	var exists int
	err := tx.sqlTx.QueryRow(
		`SELECT 1 FROM grains
		JOIN keyringEntries ON keyringEntries.id = grains.id
		WHERE keyringEntries.accountId = ? AND grains.title = ?
		LIMIT 1`,
		accountID, title,
	).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, exc.WrapError("AccountGrainTitleExists", err)
	}
	return true, nil
}

// RenameGrain sets the title of the grain. The caller is responsible for
// validating the title; this method only stores it. ErrNoSuchGrain is
// returned if no grain has the given id.
func (tx Tx) RenameGrain(grainID types.GrainID, title string) error {
	result, err := tx.sqlTx.Exec(
		`UPDATE grains SET title = ? WHERE id = ?`,
		title,
		grainID,
	)
	if err != nil {
		return exc.WrapError("RenameGrain", err)
	}
	// A reported count of 0 means the WHERE clause matched nothing (SQLite
	// counts matched rows, so re-setting the current title still reports
	// 1). Distinguish "unknown id" from a driver that reports changed
	// rows only, so the caller gets ErrNoSuchGrain or a plain success.
	n, err := result.RowsAffected()
	if err != nil {
		return exc.WrapError("RenameGrain", err)
	}
	if n == 0 {
		var exists int
		err := tx.sqlTx.QueryRow(
			`SELECT 1 FROM grains WHERE id = ?`, grainID,
		).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoSuchGrain
		}
		return exc.WrapError("RenameGrain", err)
	}
	return nil
}

// TrashGrain marks the grain as deleted at now, which hides it from AllUiViews
// and exposes it through AllTrashedViews. It is idempotent: trashing a grain
// that is already in the trash keeps the first timestamp. ErrNoSuchGrain is
// returned if no grain has the given id.
func (tx Tx) TrashGrain(grainID types.GrainID, now time.Time) error {
	result, err := tx.sqlTx.Exec(
		`UPDATE grains SET deletedAt = ? WHERE id = ? AND deletedAt IS NULL`,
		now.Unix(),
		grainID,
	)
	if err != nil {
		return exc.WrapError("TrashGrain", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return exc.WrapError("TrashGrain", err)
	}
	if n == 0 {
		// Either the grain is already trashed (idempotent success) or the
		// id is unknown. Only the latter is an error.
		var exists int
		err := tx.sqlTx.QueryRow(
			`SELECT 1 FROM grains WHERE id = ?`, grainID,
		).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoSuchGrain
		}
		return exc.WrapError("TrashGrain", err)
	}
	return nil
}

// RestoreGrain clears the grain's deletedAt, returning it to AllUiViews. It is
// idempotent: restoring a live grain does nothing. ErrNoSuchGrain is returned
// if no grain has the given id.
func (tx Tx) RestoreGrain(grainID types.GrainID) error {
	result, err := tx.sqlTx.Exec(
		`UPDATE grains SET deletedAt = NULL WHERE id = ?`,
		grainID,
	)
	if err != nil {
		return exc.WrapError("RestoreGrain", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return exc.WrapError("RestoreGrain", err)
	}
	if n == 0 {
		// SQLite reports matched rows, so a live grain still reports 1.
		// Zero means the id does not exist.
		return ErrNoSuchGrain
	}
	return nil
}

// GrainTrashed reports whether the grain is in the trash. ErrNoSuchGrain is
// returned if no grain has the given id.
func (tx Tx) GrainTrashed(grainID types.GrainID) (bool, error) {
	var deletedAt sql.NullInt64
	err := tx.sqlTx.QueryRow(
		`SELECT deletedAt FROM grains WHERE id = ?`, grainID,
	).Scan(&deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNoSuchGrain
	}
	if err != nil {
		return false, exc.WrapError("GrainTrashed", err)
	}
	return deletedAt.Valid, nil
}

// PermanentlyDeleteGrain removes the grain and every row that exists only
// because of it: the keyringEntries that point at its sturdyRefs, then the
// sturdyRefs themselves, then the grains row.
//
// The deletes are explicit and ordered rather than left to the schema's
// ON DELETE CASCADE, even though every connection enforces foreign keys:
//   - keyringEntries.sha256 REFERENCES sturdyRefs(sha256) has no ON DELETE
//     clause, so a sturdyRef that an entry still references cannot be
//     deleted; keyringEntries must go first.
//   - grants.grainId and publishedSites.grainId also reference grains(id)
//     without an ON DELETE clause, so they must be deleted before the grains
//     row or it fails with a FOREIGN KEY constraint error.
//   - only sturdyRefs.grainId declares ON DELETE CASCADE. The remaining
//     per-grain tables (activity, ongoingNotifications, scheduledJobs,
//     apiTokens) have no foreign key on grainId at all, so deleting them
//     here keeps the purge complete regardless of the schema's cascade
//     clauses.
//
// It is idempotent: deleting a grain that is already gone is a no-op. The
// caller is responsible for the grain's directory and container; this method
// only touches the database.
func (tx Tx) PermanentlyDeleteGrain(grainID types.GrainID) error {
	// A sturdyRef belongs to the grain if it was created inside it (grainId),
	// or if it is a capability the grain itself owns (ownerType 'grain' with
	// the grain as owner) and is therefore restorable only from it. Both
	// shapes must go, or a stale row keeps a deleted grain's id alive.
	const grainRefs = `
		SELECT sha256 FROM sturdyRefs
		WHERE grainId = ? OR (ownerType = 'grain' AND owner = ?)`

	if _, err := tx.sqlTx.Exec(
		`DELETE FROM keyringEntries WHERE sha256 IN (`+grainRefs+`)`,
		grainID, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: keyringEntries", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM grants WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: grants", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs WHERE grainId = ? OR (ownerType = 'grain' AND owner = ?)`,
		grainID, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: sturdyRefs", err)
	}
	// The feed is not reference-counted; its rows exist only to be read by
	// recipients, and the grain is gone. Dropping them here keeps a purged
	// grain's titles out of the database (M4-06a).
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM activity WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: activity", err)
	}
	// Ongoing notifications name the grain and an app capability that died
	// with it; the shell must not list a notification it can no longer
	// dismiss (M4-06b).
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM ongoingNotifications WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: ongoingNotifications", err)
	}
	// Scheduled jobs point at app objects that die with the grain's data
	// directory; a row left behind would restore into a dead object id
	// (M4-05).
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM scheduledJobs WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: scheduledJobs", err)
	}
	// M6-02: a published site belongs to one grain; a public URL must not
	// outlive the grain whose sandbox it served.
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM publishedSites WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: publishedSites", err)
	}
	// M6-03a: a grain-scoped API token names the grain; it must not outlive
	// it. Account-wide tokens (grainId NULL) belong to the account and are
	// removed by DeleteAccount instead.
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM apiTokens WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: apiTokens", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM grains WHERE id = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: grains", err)
	}
	return nil
}

// GrainsTrashedBefore returns the ids of grains trashed strictly before t, in
// no particular order. The 30-day purge uses it to find candidates; the caller
// deletes each one.
func (tx Tx) GrainsTrashedBefore(t time.Time) ([]types.GrainID, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id FROM grains WHERE deletedAt IS NOT NULL AND deletedAt < ?`,
		t.Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("GrainsTrashedBefore", err)
	}
	defer rows.Close()
	var ret []types.GrainID
	for rows.Next() {
		var id types.GrainID
		if err := rows.Scan(&id); err != nil {
			return nil, exc.WrapError("GrainsTrashedBefore", err)
		}
		ret = append(ret, id)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("GrainsTrashedBefore", err)
	}
	return ret, nil
}

// AccountProfile returns the stored profile of an account, or
// ErrNoSuchAccount if the id is unknown.
func (tx Tx) AccountProfile(accountID types.AccountID) (identity.Profile, error) {
	var (
		buf []byte
	)
	row := tx.sqlTx.QueryRow("SELECT profile FROM accounts WHERE id = ?", accountID)
	err := row.Scan(&buf)
	if errors.Is(err, sql.ErrNoRows) {
		return identity.Profile{}, ErrNoSuchAccount
	}
	if err != nil {
		return identity.Profile{}, err
	}
	return decodeCapnp[identity.Profile](buf)
}

// SetAccountProfile replaces the stored profile of an account. It returns
// ErrNoSuchAccount if the account does not exist, so a caller cannot create
// half an account by writing a profile.
func (tx Tx) SetAccountProfile(accountID types.AccountID, profile identity.Profile) error {
	buf, err := encodeCapnp(profile)
	if err != nil {
		return err
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE accounts SET profile = ? WHERE id = ?`,
		buf,
		accountID,
	)
	if err != nil {
		return exc.WrapError("SetAccountProfile", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetAccountProfile", err)
	}
	if n == 0 {
		return ErrNoSuchAccount
	}
	return nil
}

// AccountExists reports whether an account with the given id exists. It is
// used by read paths that must not create an account as a side effect (e.g.
// serving a public avatar URL).
func (tx Tx) AccountExists(accountID types.AccountID) (bool, error) {
	var one int
	err := tx.sqlTx.QueryRow(
		`SELECT 1 FROM accounts WHERE id = ?`, accountID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, exc.WrapError("AccountExists", err)
}

type GrainInfo struct {
	ID    types.GrainID
	Title string
	Owner string
}

// GrainLimits returns the per-grain cgroup overrides (M6-05a). An empty string
// means the column is NULL: use the server default from settings.
func (tx Tx) GrainLimits(grainID types.GrainID) (memoryMax, cpuMax string, err error) {
	var mem, cpu sql.NullString
	err = tx.sqlTx.QueryRow(
		`SELECT memoryMax, cpuMax FROM grains WHERE id = ?`, grainID,
	).Scan(&mem, &cpu)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNoSuchGrain
	}
	if err != nil {
		return "", "", exc.WrapError("GrainLimits", err)
	}
	return mem.String, cpu.String, nil
}

// SetGrainLimits stores per-grain cgroup overrides (M6-05a). An empty string
// stores NULL (clears the override, reverting to the server default).
func (tx Tx) SetGrainLimits(grainID types.GrainID, memoryMax, cpuMax string) error {
	var mem, cpu any
	if memoryMax != "" {
		mem = memoryMax
	}
	if cpuMax != "" {
		cpu = cpuMax
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE grains SET memoryMax = ?, cpuMax = ? WHERE id = ?`,
		mem, cpu, grainID,
	)
	if err != nil {
		return exc.WrapError("SetGrainLimits", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetGrainLimits", err)
	}
	if n == 0 {
		return ErrNoSuchGrain
	}
	return nil
}

// AdminGrainRow is one row of the admin grains page (M6-05a, M6-05b).
type AdminGrainRow struct {
	ID        types.GrainID
	Title     string
	Owner     types.AccountID
	MemoryMax string
	CPUMax    string
	DiskQuota string
	DiskUsed  uint64
	ProjectID int64
	// PackageID and AppID identify the grain's package/app (M9-04). AppID is
	// empty when the package row is missing or predates M1-06.
	PackageID string
	AppID     string
}

// ListGrainsWithLimits returns every grain with its owner, package identity
// and stored cgroup and disk overrides, in title order, for the admin grains
// and resources pages.
func (tx Tx) ListGrainsWithLimits() ([]AdminGrainRow, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT grains.id, grains.title, grains.ownerId, grains.memoryMax,
		        grains.cpuMax, grains.diskQuota, grains.diskUsed, grains.projectId,
		        grains.packageId, COALESCE(packages.appId, '')
		 FROM grains LEFT JOIN packages ON packages.id = grains.packageId
		 ORDER BY grains.title, grains.id`)
	if err != nil {
		return nil, exc.WrapError("ListGrainsWithLimits", err)
	}
	defer rows.Close()
	var ret []AdminGrainRow
	for rows.Next() {
		var (
			row      AdminGrainRow
			mem, cpu sql.NullString
			disk     sql.NullString
			proj     sql.NullInt64
		)
		if err := rows.Scan(&row.ID, &row.Title, &row.Owner, &mem, &cpu,
			&disk, &row.DiskUsed, &proj, &row.PackageID, &row.AppID); err != nil {
			return nil, exc.WrapError("ListGrainsWithLimits", err)
		}
		row.MemoryMax = mem.String
		row.CPUMax = cpu.String
		row.DiskQuota = disk.String
		row.ProjectID = proj.Int64
		ret = append(ret, row)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("ListGrainsWithLimits", err)
	}
	return ret, nil
}

type UiViewInfo struct {
	Grain       GrainInfo
	Permissions []bool
}

// Represent's an account's keyring.
type Keyring struct {
	tx Tx
	id types.AccountID
}

func (tx Tx) AccountKeyring(id types.AccountID) Keyring {
	return Keyring{
		tx: tx,
		id: id,
	}
}

func (kr Keyring) AttachGrain(grainID types.GrainID, permissions []bool) error {
	// Attaching the same grain to the same account twice is not an error: it
	// is what happens when a share link is opened twice, or when attach()
	// follows a sync(). The keyring keeps one row per (id, accountId)
	// (schema.go), so on a second attach we union the permission sets into
	// the existing row instead of inserting a duplicate.
	var (
		hash     [sha256.Size]byte
		existing string
	)
	var hashBytes []byte
	err := kr.tx.sqlTx.QueryRow(
		`SELECT sha256, appPermissions
		FROM keyringEntries
		WHERE id = ? AND accountId = ?`,
		grainID, kr.id,
	).Scan(&hashBytes, &existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// First attach: mint the sturdyRef that makes the grant live. We
		// reuse it for the lifetime of the row (see below), so a second
		// attach never leaks a ref.
		hash, err = kr.tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     tokenutil.GenToken(),
				OwnerType: "userkeyring",
				Owner:     kr.id,
			},
			SturdyRefValue{
				Expires: time.Unix(math.MaxInt64, 0), // never
				GrainID: grainID,
			},
		)
		if err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		// Reuse the existing grant's sturdyRef: minting a new one would
		// leave the old ref orphaned in sturdyRefs.
		if len(hashBytes) != len(hash) {
			return fmt.Errorf("AttachGrain: bad sha256 length %d", len(hashBytes))
		}
		copy(hash[:], hashBytes)
		old, perr := parsePermissions(existing)
		if perr != nil {
			return perr
		}
		permissions = unionPermissions(old, permissions)
	}
	_, err = kr.tx.sqlTx.Exec(
		`INSERT INTO keyringEntries
			(id, accountId, sha256, appPermissions)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(id, accountId) DO UPDATE SET
			appPermissions = excluded.appPermissions
	`, grainID, kr.id, hash[:], fmtPermissions(permissions))
	return err
}

// ErrCannotRemoveRootView is returned by Keyring.RemoveView when the entry
// names the grain's root view. Removing that entry would detach the whole
// grain from the account's list; that is what the trash is for (M1-02a), and
// SessionContext.close must not be a back door to it.
var ErrCannotRemoveRootView = errors.New("cannot remove a grain's root view from the keyring")

// viewEntryID derives the keyring entry id for a non-root view. It is a
// function of (account, grain, object id) so that opening the same view twice
// lands on the same row instead of growing the keyring. 22 base64url
// characters is the width the schema uses for keyring ids.
func viewEntryID(accountID types.AccountID, grainID types.GrainID, objectID []byte) types.ViewID {
	sum := sha256.Sum256(viewEntryToken(accountID, grainID, objectID))
	return types.ViewID(base64.RawURLEncoding.EncodeToString(sum[:])[:22])
}

// viewEntryToken derives the sturdyRef token for a non-root view. Like the
// entry id it is stable for a given (account, grain, object); unlike a grain
// grant it is never presented by anyone, because userkeyring refs are reached
// through keyringEntries and not by token. So a derived value is enough, and
// SaveSturdyRef still stores only its sha256.
func viewEntryToken(accountID types.AccountID, grainID types.GrainID, objectID []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("tempest:openView\x00")
	buf.WriteString(string(accountID))
	buf.WriteByte(0)
	buf.WriteString(string(grainID))
	buf.WriteByte(0)
	buf.Write(objectID)
	return buf.Bytes()
}

// AddView attaches a non-root view to the account's keyring: a capability the
// grain saved with AppPersistent.save (M4-03a), named by its canonical object
// id. This is the "open this document in a new tab" entry behind
// SessionContext.openView (M4-02b); the returned id is what
// Keyring.RemoveView deletes.
//
// It is idempotent. The entry id and the sturdyRef token are derived from
// (account, grain, objectId), so a second open of the same view reuses the
// existing row (and ref) and unions the permission bits, exactly as
// AttachGrain does for a grain.
func (kr Keyring) AddView(
	grainID types.GrainID,
	objectID capnp.Struct,
	permissions []bool,
) (types.ViewID, error) {
	if !objectID.IsValid() {
		return "", errors.New("AddView: invalid object id")
	}
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return "", exc.WrapError("AddView", err)
	}
	token := viewEntryToken(kr.id, grainID, oid)
	id := viewEntryID(kr.id, grainID, oid)
	sum := sha256.Sum256(token)

	// Does the ref already exist? A repeated openView must not mint a second
	// sturdyRef, and SaveSturdyRef would fail on the primary key anyway.
	var (
		hash     [sha256.Size]byte
		existing []byte
	)
	err = kr.tx.sqlTx.QueryRow(
		`SELECT sha256 FROM sturdyRefs WHERE sha256 = ?`, sum[:],
	).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var saved [sha256.Size]byte
		saved, err = kr.tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     token,
				OwnerType: "userkeyring",
				Owner:     kr.id,
			},
			SturdyRefValue{
				Expires:  time.Unix(math.MaxInt64, 0), // never
				GrainID:  grainID,
				ObjectID: objectID,
			},
		)
		if err != nil {
			return "", err
		}
		hash = saved
	case err != nil:
		return "", exc.WrapError("AddView: finding sturdyRef", err)
	default:
		if len(existing) != len(hash) {
			return "", fmt.Errorf("AddView: bad sha256 length %d", len(existing))
		}
		copy(hash[:], existing)
	}

	// Union with any permission set a previous open of the same view stored,
	// so re-opening after the app gained permissions never narrows the row.
	var oldPerm string
	err = kr.tx.sqlTx.QueryRow(
		`SELECT appPermissions FROM keyringEntries WHERE id = ? AND accountId = ?`,
		id, kr.id,
	).Scan(&oldPerm)
	switch {
	case err == nil:
		old, perr := parsePermissions(oldPerm)
		if perr != nil {
			return "", perr
		}
		permissions = unionPermissions(old, permissions)
	case !errors.Is(err, sql.ErrNoRows):
		return "", exc.WrapError("AddView: reading existing entry", err)
	}

	_, err = kr.tx.sqlTx.Exec(
		`INSERT INTO keyringEntries
			(id, accountId, sha256, appPermissions)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(id, accountId) DO UPDATE SET
			sha256 = excluded.sha256,
			appPermissions = excluded.appPermissions
	`, id, kr.id, hash[:], fmtPermissions(permissions))
	if err != nil {
		return "", exc.WrapError("AddView: inserting entry", err)
	}
	return id, nil
}

// RemoveView deletes a non-root view from the account's keyring and the
// sturdyRef that existed only for it. It is idempotent: removing a view that
// is already gone is not an error.
//
// The grain's root view cannot be removed this way (ErrCannotRemoveRootView):
// it is the grain's presence in the list, and trashing is how it goes away.
func (kr Keyring) RemoveView(id types.ViewID) error {
	var (
		hash []byte
		oid  []byte
	)
	err := kr.tx.sqlTx.QueryRow(
		`SELECT keyringEntries.sha256, sturdyRefs.objectId
		FROM keyringEntries
			JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
		WHERE keyringEntries.id = ? AND keyringEntries.accountId = ?`,
		id, kr.id,
	).Scan(&hash, &oid)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return exc.WrapError("RemoveView", err)
	}
	if len(oid) == 0 {
		return ErrCannotRemoveRootView
	}
	if _, err := kr.tx.sqlTx.Exec(
		`DELETE FROM keyringEntries WHERE id = ? AND accountId = ?`,
		id, kr.id,
	); err != nil {
		return exc.WrapError("RemoveView: keyringEntries", err)
	}
	if _, err := kr.tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE sha256 = ? AND ownerType = 'userkeyring' AND owner = ?`,
		hash, kr.id,
	); err != nil {
		return exc.WrapError("RemoveView: sturdyRefs", err)
	}
	return nil
}

// KeyringView is one non-root view in an account's keyring: a saved object the
// account opened, as opposed to the grain's root view (which is keyed by the
// grain id and listed by AllUiViews).
type KeyringView struct {
	ID          types.ViewID
	GrainID     types.GrainID
	ObjectID    capnp.Struct
	Permissions []bool
}

// Views returns the account's non-root keyring entries, in no particular
// order. It is the listing counterpart of AddView, used by tests today and by
// the shell once it can render per-view rows; a grain's root view is not
// included (AllUiViews reports those).
func (kr Keyring) Views() ([]KeyringView, error) {
	rows, err := kr.tx.sqlTx.Query(
		`SELECT keyringEntries.id, sturdyRefs.grainId, sturdyRefs.objectId,
			keyringEntries.appPermissions
		FROM keyringEntries
			JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
		WHERE keyringEntries.accountId = ?
			AND sturdyRefs.ownerType = 'userkeyring'
			AND sturdyRefs.grainId IS NOT NULL
			AND sturdyRefs.objectId IS NOT NULL`,
		kr.id,
	)
	if err != nil {
		return nil, exc.WrapError("Views", err)
	}
	defer rows.Close()
	var ret []KeyringView
	for rows.Next() {
		var (
			id, grainID string
			oid         []byte
			perm        string
		)
		if err := rows.Scan(&id, &grainID, &oid, &perm); err != nil {
			return nil, exc.WrapError("Views", err)
		}
		bits, err := parsePermissions(perm)
		if err != nil {
			return nil, err
		}
		view := KeyringView{
			ID:          types.ViewID(id),
			GrainID:     types.GrainID(grainID),
			Permissions: bits,
		}
		if len(oid) > 0 {
			view.ObjectID, err = decodeCapnp[capnp.Struct](oid)
			if err != nil {
				return nil, exc.WrapError("Views", err)
			}
		}
		ret = append(ret, view)
	}
	return ret, exc.WrapError("Views", rows.Err())
}

// ErrNoGrant is returned when an account holds no (live) grant on a grain.
// Callers should treat it as an authorization outcome, not a database
// failure.
var ErrNoGrant = errors.New("account has no grant on grain")

// ErrNoSuchGrain is returned when an operation names a grain id that has no
// row in the grains table. Callers should treat it as a not-found outcome,
// not a database failure.
var ErrNoSuchGrain = errors.New("no such grain")

// AccountGrainPermissions returns the union (bitwise OR) of every live grant
// the account holds on the grain's root view.
//
// An account may hold more than one grant on the same grain (e.g. a share
// link was redeemed twice, or the owner added a named grant as well); the
// resulting access is the union of all of them. It unions both grant sources
// (M2-04): link-derived keyringEntries and named `grants` rows.
// If the account holds no grant, ErrNoGrant is returned.
func (tx Tx) AccountGrainPermissions(accountID types.AccountID, grainID types.GrainID) (permissions []bool, err error) {
	rows, err := tx.sqlTx.Query(
		`SELECT
			keyringEntries.appPermissions
		FROM
			sturdyRefs
			JOIN keyringEntries ON keyringEntries.sha256 = sturdyRefs.sha256
		WHERE
			sturdyRefs.grainId = ?
			AND sturdyRefs.objectId is null
			AND sturdyRefs.ownerType = 'userkeyring'
			AND sturdyRefs.owner = ?
			-- expires is nullable in the schema; a NULL means "never
			-- expires":
			AND (sturdyRefs.expires is null OR sturdyRefs.expires > ?)
		UNION ALL
		SELECT
			grants.appPermissions
		FROM
			grants
		WHERE
			grants.grainId = ?
			AND grants.granteeId = ?
		`,
		grainID,
		accountID,
		time.Now().Unix(),
		grainID,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("AccountGrainPermissions", err)
	}
	defer rows.Close()

	var union []bool
	for rows.Next() {
		var perm string
		if err := rows.Scan(&perm); err != nil {
			return nil, err
		}
		bits, err := parsePermissions(perm)
		if err != nil {
			return nil, err
		}
		if len(bits) > len(union) {
			union = append(union, make([]bool, len(bits)-len(union))...)
		}
		for i, b := range bits {
			union[i] = union[i] || b
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if union == nil {
		return nil, ErrNoGrant
	}
	return union, nil
}

// Grant is one named share of a grain to an account (M2-04): the storage
// shape of one `grants` row. A grant carries provenance (grantor, note,
// creation time) that a keyring entry does not, and is stored separately so
// two grantors can each grant and revoke their own.
type Grant struct {
	GrainID     types.GrainID
	GranteeID   types.AccountID
	GrantorID   types.AccountID
	Permissions []bool
	Note        string
	CreatedAt   time.Time
}

// AddGrant inserts (or updates) the named grant from grantorID to granteeID
// on grainID. Re-adding the same (grain, grantee, grantor) replaces the
// permission set and note; the original creation time is kept.
func (tx Tx) AddGrant(g Grant) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO grants
			(grainId, granteeId, grantorId, appPermissions, note, createdAt)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(grainId, granteeId, grantorId) DO UPDATE SET
			appPermissions = excluded.appPermissions,
			note = excluded.note
		`,
		g.GrainID,
		g.GranteeID,
		g.GrantorID,
		fmtPermissions(g.Permissions),
		g.Note,
		g.CreatedAt.Unix(),
	)
	return exc.WrapError("AddGrant", err)
}

// GrantsForGrain returns every named grant on the grain, oldest first. The
// caller is responsible for the owner/admin authorization check; this method
// does not filter by grantor.
func (tx Tx) GrantsForGrain(grainID types.GrainID) ([]Grant, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT grainId, granteeId, grantorId, appPermissions, note, createdAt
		FROM grants
		WHERE grainId = ?
		ORDER BY createdAt, granteeId, grantorId`,
		grainID,
	)
	if err != nil {
		return nil, exc.WrapError("GrantsForGrain", err)
	}
	defer rows.Close()
	var ret []Grant
	for rows.Next() {
		var (
			perm    string
			created int64
			g       Grant
		)
		if err := rows.Scan(
			&g.GrainID, &g.GranteeID, &g.GrantorID, &perm, &g.Note, &created,
		); err != nil {
			return nil, exc.WrapError("GrantsForGrain", err)
		}
		bits, err := parsePermissions(perm)
		if err != nil {
			return nil, err
		}
		g.Permissions = bits
		if created != 0 {
			g.CreatedAt = time.Unix(created, 0)
		}
		ret = append(ret, g)
	}
	return ret, exc.WrapError("GrantsForGrain", rows.Err())
}

// RemoveGrant deletes the grantorID's grant to granteeID on grainID. Grants
// from other grantors are untouched, so two grantors can revoke
// independently. It is idempotent.
func (tx Tx) RemoveGrant(
	grainID types.GrainID,
	granteeID types.AccountID,
	grantorID types.AccountID,
) error {
	_, err := tx.sqlTx.Exec(
		`DELETE FROM grants
		WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
		grainID, granteeID, grantorID,
	)
	return exc.WrapError("RemoveGrant", err)
}

func (tx Tx) NewSharingToken(
	grainID types.GrainID,
	perms []bool,
	note string,
	expires time.Time,
) (string, error) {
	if expires.IsZero() {
		expires = time.Unix(math.MaxInt64, 0) // never
	}
	return exn.Try(func(throw exn.Thrower) string {
		token := tokenutil.Gen128Base64()

		_, seg := capnp.NewMultiSegmentMessage(nil)
		oid, err := system.NewRootSystemObjectId(seg)
		throw(err)
		oid.SetSharingToken()
		st := oid.SharingToken()
		throw(st.SetGrainId(string(grainID)))
		throw(st.SetNote(note))
		dstPerms, err := st.NewPermissions(int32(len(perms)))
		throw(err)
		for i, p := range perms {
			dstPerms.Set(i, p)
		}

		_, err = tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     []byte(token),
				OwnerType: "external-api",
			},
			SturdyRefValue{
				Expires:  expires,
				ObjectID: capnp.Struct(oid),
			},
		)
		err = exc.WrapError("saving sturdyRef", err)
		throw(err)
		return token
	})
}

// SharingTokenInfo describes an outstanding sharing token for a grain.
//
// The token itself is not stored (only its sha256, by design -- see
// schema.go), so ID is the sha256 hash of the token. It identifies the entry
// for listing and revocation, but the sharing URL itself can never be
// reconstructed: it is shown once, when the token is created.
type SharingTokenInfo struct {
	ID          []byte
	Note        string
	Permissions []bool
	CreatedAt   time.Time
}

// SharingTokensForGrain returns the live ('external-api') sharing tokens that
// point at the given grain. Expired tokens are excluded, matching the filter
// in RestoreSturdyRef, so a listed token is one a recipient can still redeem.
func (tx Tx) SharingTokensForGrain(grainID types.GrainID) ([]SharingTokenInfo, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT sha256, objectId, createdAt
		FROM sturdyRefs
		WHERE
			ownerType = 'external-api'
			AND expires > ?
		`,
		time.Now().Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("SharingTokensForGrain", err)
	}
	defer rows.Close()

	var ret []SharingTokenInfo
	for rows.Next() {
		var (
			id        []byte
			objectID  []byte
			createdAt sql.NullInt64
		)
		if err := rows.Scan(&id, &objectID, &createdAt); err != nil {
			return nil, err
		}
		if len(objectID) == 0 {
			continue
		}
		oid, err := decodeCapnp[system.SystemObjectId](objectID)
		if err != nil {
			// A malformed or future object type must not make the listing
			// fail; skip it.
			continue
		}
		if oid.Which() != system.SystemObjectId_Which_sharingToken {
			continue
		}
		st := oid.SharingToken()
		idText, err := st.GrainId()
		if err != nil || types.GrainID(idText) != grainID {
			continue
		}
		note, err := st.Note()
		if err != nil {
			return nil, err
		}
		permList, err := st.Permissions()
		if err != nil {
			return nil, err
		}
		perms := make([]bool, permList.Len())
		for i := range perms {
			perms[i] = permList.At(i)
		}
		info := SharingTokenInfo{
			ID:          append([]byte(nil), id...),
			Note:        note,
			Permissions: perms,
		}
		if createdAt.Valid {
			info.CreatedAt = time.Unix(createdAt.Int64, 0)
		}
		ret = append(ret, info)
	}
	// Newest first; entries with an unknown creation time sort last.
	sort.SliceStable(ret, func(i, j int) bool {
		return ret[i].CreatedAt.After(ret[j].CreatedAt)
	})
	return ret, rows.Err()
}

// RevokeSharingToken deletes the sharing token with the given sha256 handle
// (see SharingTokenInfo.ID). It is idempotent: revoking an unknown or
// already-revoked token is not an error.
//
// Only 'external-api' refs are removed; a recipient's keyring entry (which
// has its own 'userkeyring' ref) is unaffected. Removing an existing grant is
// a separate action (M2-04).
func (tx Tx) RevokeSharingToken(id []byte) error {
	_, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE sha256 = ? AND ownerType = 'external-api'`,
		id,
	)
	return exc.WrapError("RevokeSharingToken", err)
}

// CredentialAccount returns the account ID associated with the credential.
// If there is no existing account, one is created with the visitor role.
func (tx Tx) CredentialAccount(cred types.Credential) (types.AccountID, error) {
	accountID, err := exn.Try(func(throw exn.Thrower) types.AccountID {
		row := tx.sqlTx.QueryRow(
			`SELECT accountId FROM credentials WHERE type = ? AND scopedId = ?`,
			cred.Type, cred.ScopedID,
		)
		var accountID types.AccountID
		err := row.Scan(&accountID)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
			// No account; create one and link it to the credential:
			accountID = types.AccountID(tokenutil.Gen128Base64())
			throw(tx.AddAccount(NewAccount{
				ID:   accountID,
				Role: types.RoleVisitor,
			}))
			throw(tx.AddCredential(NewCredential{
				AccountID:  accountID,
				Login:      true,
				Credential: cred,
			}))
		}
		throw(err)
		return accountID
	})
	err = exc.WrapError("CredentialAccount", err)
	return accountID, err
}

// AllUiViews returns all the live UiViews in the keyring.
func (kr Keyring) AllUiViews() ([]UiViewInfo, error) {
	return kr.allUiViews(false)
}

// AllTrashedViews returns the UiViews in the keyring whose grain has been
// moved to the trash. It is the counterpart of AllUiViews for the trash view;
// a grain appears in exactly one of the two.
func (kr Keyring) AllTrashedViews() ([]UiViewInfo, error) {
	return kr.allUiViews(true)
}

func (kr Keyring) allUiViews(trashed bool) ([]UiViewInfo, error) {
	deletedAtPredicate := "grains.deletedAt IS NULL"
	if trashed {
		deletedAtPredicate = "grains.deletedAt IS NOT NULL"
	}
	// A grain can be reachable both through a keyring entry (a redeemed link)
	// and through a named grant (M2-04), so the two sources are merged by
	// grain id with their permission sets unioned. Presenting it twice would
	// duplicate the row in the grain list.
	var ret []UiViewInfo
	index := make(map[types.GrainID]int)

	add := func(id types.GrainID, title, owner, perm string) error {
		bits, err := parsePermissions(perm)
		if err != nil {
			return err
		}
		if i, ok := index[id]; ok {
			ret[i].Permissions = unionPermissions(ret[i].Permissions, bits)
			return nil
		}
		index[id] = len(ret)
		ret = append(ret, UiViewInfo{
			Grain: GrainInfo{
				ID:    id,
				Title: title,
				Owner: owner,
			},
			Permissions: bits,
		})
		return nil
	}

	// deletedAtPredicate is one of two constants above, never user input.
	rows, err := kr.tx.sqlTx.Query(
		`SELECT
			grains.id,
			grains.title,
			grains.ownerId,
			keyringEntries.appPermissions
		FROM
			grains, sturdyRefs, keyringEntries
		WHERE
			keyringEntries.sha256 = sturdyRefs.sha256
			AND sturdyRefs.grainId = grains.id
			AND sturdyRefs.ownerType = 'userkeyring'
			AND sturdyRefs.owner = ?
			AND sturdyRefs.expires > ?
			AND `+deletedAtPredicate+`
		`,

		kr.id,
		time.Now().Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("AccountUIViews", err)
	}
	for rows.Next() {
		var (
			id, title, owner, perm string
		)
		if err := rows.Scan(&id, &title, &owner, &perm); err != nil {
			rows.Close()
			return nil, err
		}
		if err := add(types.GrainID(id), title, owner, perm); err != nil {
			rows.Close()
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, exc.WrapError("AccountUIViews", err)
	}
	rows.Close()

	// Named grants: no sturdyRef and no expiry. deletedAtPredicate is reused
	// verbatim; grants have no expiry of their own.
	grantRows, err := kr.tx.sqlTx.Query(
		`SELECT
			grains.id,
			grains.title,
			grains.ownerId,
			grants.appPermissions
		FROM
			grains, grants
		WHERE
			grants.grainId = grains.id
			AND grants.granteeId = ?
			AND `+deletedAtPredicate+`
		`,
		kr.id,
	)
	if err != nil {
		return nil, exc.WrapError("AccountUIViews", err)
	}
	defer grantRows.Close()
	for grantRows.Next() {
		var (
			id, title, owner, perm string
		)
		if err := grantRows.Scan(&id, &title, &owner, &perm); err != nil {
			return nil, err
		}
		if err := add(types.GrainID(id), title, owner, perm); err != nil {
			return nil, err
		}
	}
	if err := grantRows.Err(); err != nil {
		return nil, exc.WrapError("AccountUIViews", err)
	}
	return ret, nil
}

// GrainOwner returns the account id of the owner of the given grain.
func (tx Tx) GrainOwner(grainID types.GrainID) (accountID types.AccountID, err error) {
	err = tx.sqlTx.QueryRow(
		`SELECT ownerId FROM grains WHERE id = ?`,
		grainID,
	).Scan(&accountID)
	err = exc.WrapError("GrainOwner", err)
	return
}

// CredentialAccountID returns the account linked to cred, or "" if no account
// has that credential. Unlike CredentialAccount it never creates an account;
// it is for read-only authorization checks such as downloading a grain
// backup.
func (tx Tx) CredentialAccountID(cred types.Credential) (types.AccountID, error) {
	var accountID types.AccountID
	err := tx.sqlTx.QueryRow(
		`SELECT accountId FROM credentials WHERE type = ? AND scopedId = ?`,
		cred.Type,
		cred.ScopedID,
	).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return accountID, exc.WrapError("CredentialAccountID", err)
}

// AccountIDsForEmail returns the accounts that can log in with addr. A
// credential row of type "email" with login = TRUE exists only after control
// of the address was proven (the magic-link handler) or for imported legacy
// accounts whose email identity Sandstorm had verified.
//
// credentials is keyed by (type, scopedId), so today at most one account can
// hold an email credential for a given address. The slice keeps the callers'
// "refuse to pick one" rule explicit: a later step that also matches emails
// from profile data must not silently choose an account.
func (tx Tx) AccountIDsForEmail(addr string) ([]types.AccountID, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT accountId FROM credentials
		WHERE type = ? AND scopedId = ? AND login = TRUE
		ORDER BY accountId`,
		types.EmailCredential,
		addr,
	)
	if err != nil {
		return nil, exc.WrapError("AccountIDsForEmail", err)
	}
	defer rows.Close()
	var ret []types.AccountID
	for rows.Next() {
		var accountID types.AccountID
		if err := rows.Scan(&accountID); err != nil {
			return nil, exc.WrapError("AccountIDsForEmail", err)
		}
		ret = append(ret, accountID)
	}
	return ret, exc.WrapError("AccountIDsForEmail", rows.Err())
}

// GrainKeyringAccountIDs returns the accounts that hold a live keyring entry
// for the grain's root view, ordered by account id. The owner's entry is
// created together with the grain (AddGrain), so the owner is always included.
//
// This is the account list a backup records: accounts that were shared the
// grain, not just its owner.
func (tx Tx) GrainKeyringAccountIDs(grainID types.GrainID) ([]types.AccountID, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT DISTINCT keyringEntries.accountId
		FROM keyringEntries
		JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
		WHERE sturdyRefs.grainId = ?
			AND sturdyRefs.objectId IS NULL
			AND sturdyRefs.ownerType = 'userkeyring'
			AND sturdyRefs.expires > ?
		ORDER BY keyringEntries.accountId`,
		grainID,
		time.Now().Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("GrainKeyringAccountIDs", err)
	}
	defer rows.Close()
	var ret []types.AccountID
	for rows.Next() {
		var id types.AccountID
		if err := rows.Scan(&id); err != nil {
			return nil, exc.WrapError("GrainKeyringAccountIDs", err)
		}
		ret = append(ret, id)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("GrainKeyringAccountIDs", err)
	}
	return ret, nil
}

// LoginCredentials returns the account's login credentials, ordered by type
// and scoped id. Non-login credentials are excluded: a backup records the
// credentials that identify a person, not capabilities shared by several
// users.
func (tx Tx) LoginCredentials(accountID types.AccountID) ([]types.Credential, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT type, scopedId
		FROM credentials
		WHERE accountId = ? AND login
		ORDER BY type, scopedId`,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("LoginCredentials", err)
	}
	defer rows.Close()
	var ret []types.Credential
	for rows.Next() {
		var cred types.Credential
		if err := rows.Scan(&cred.Type, &cred.ScopedID); err != nil {
			return nil, exc.WrapError("LoginCredentials", err)
		}
		ret = append(ret, cred)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("LoginCredentials", err)
	}
	return ret, nil
}

// parsePermissions parses a string like "ttfftf" from the database into a
// slice of booleans. Returns an error if any characters other than 't'
// and 'f' are in the string.
func parsePermissions(s string) ([]bool, error) {
	ret := make([]bool, len(s))
	for i := range s {
		switch s[i] {
		case 't':
			ret[i] = true
		case 'f':
			ret[i] = false
		default:
			return nil, fmt.Errorf(
				"error: invalid permissions string in database: %q",
				s,
			)
		}
	}
	return ret, nil
}

// Inverse of parse permissions
func fmtPermissions(perm []bool) string {
	buf := make([]byte, len(perm))
	for i := range perm {
		if perm[i] {
			buf[i] = 't'
		} else {
			buf[i] = 'f'
		}
	}
	return string(buf)
}

// unionPermissions returns the element-wise OR of a and b, with the length of
// the longer slice. Permissions are bitfields indexed by the app's permission
// list, so the result must keep every index either side defines. An empty
// slice contributes nothing.
func unionPermissions(a, b []bool) []bool {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	ret := make([]bool, n)
	for i := range ret {
		ret[i] = (i < len(a) && a[i]) || (i < len(b) && b[i])
	}
	return ret
}

// encodeCapnp encodes a capnp struct in the format we store in the database,
// i.e. a single packed segment.
func encodeCapnp[T ~capnp.StructKind](v T) ([]byte, error) {
	// We don't strictly need to canonicalize, but it's expedient.
	buf, err := capnp.Canonicalize(capnp.Struct(v))
	if err != nil {
		return nil, err
	}
	return packed.Pack(nil, buf), nil
}

// Inverse of encodeCapnp
func decodeCapnp[T ~capnp.StructKind](buf []byte) (T, error) {
	buf, err := packed.Unpack(nil, buf)
	if err != nil {
		return T{}, err
	}
	msg := &capnp.Message{Arena: capnp.SingleSegment(buf)}
	ptr, err := msg.Root()
	return T(ptr.Struct()), err
}

func (tx Tx) SetGrainViewInfo(grainID string, viewInfo grain.UiView_ViewInfo) error {
	buf, err := encodeCapnp(viewInfo)
	if err != nil {
		return err
	}
	_, err = tx.sqlTx.Exec(
		`UPDATE grains
		SET cachedViewInfo = ?
		WHERE id = ?`,
		buf,
		grainID,
	)
	return err
}

// GrainViewInfo returns the cached ViewInfo for a grain. The cache is written
// when a UI session for the grain boots (see main.getWebSession), so ok is
// false if the grain has never been opened. Callers must not start a
// container as a side effect of a lookup.
func (tx Tx) GrainViewInfo(grainID types.GrainID) (viewInfo grain.UiView_ViewInfo, ok bool, err error) {
	var buf []byte
	err = tx.sqlTx.QueryRow(
		`SELECT cachedViewInfo FROM grains WHERE id = ?`,
		grainID,
	).Scan(&buf)
	if errors.Is(err, sql.ErrNoRows) {
		return grain.UiView_ViewInfo{}, false, nil
	}
	if err != nil {
		return grain.UiView_ViewInfo{}, false, exc.WrapError("GrainViewInfo", err)
	}
	if len(buf) == 0 {
		return grain.UiView_ViewInfo{}, false, nil
	}
	viewInfo, err = decodeCapnp[grain.UiView_ViewInfo](buf)
	if err != nil {
		return grain.UiView_ViewInfo{}, false, exc.WrapError("GrainViewInfo", err)
	}
	return viewInfo, true, nil
}

// A SturdyRefKey is the data by which a sturdyRef may be fetched from the database (using
// RestoreSturdyRef).
type SturdyRefKey struct {
	Token     []byte
	OwnerType string
	Owner     types.AccountID
}

// A SturdyRefValue is a persistent value stored in the database, which may be fetched
// via RestoreSturdyRef.
type SturdyRefValue struct {
	Expires  time.Time
	GrainID  types.GrainID
	ObjectID capnp.Struct

	// Label is the human-readable description a grain supplied when it saved
	// the capability. Only ownerType='grain' rows use it.
	Label string

	// SealedToken is the bearer token encrypted with the session key. Only
	// ownerType='grain' rows use it; FindGrainObjectRef returns it so a
	// second save of the same object can hand back the original token.
	SealedToken []byte
}

// Save a SturdyRef in the database. k's token must not be nil. Returns the sha256
// hash of the token, which serves as a key in the database.
func (tx Tx) SaveSturdyRef(k SturdyRefKey, v SturdyRefValue) ([sha256.Size]byte, error) {
	if k.Token == nil {
		panic("Called SaveSturdyRef with nil token")
	}
	hash := sha256.Sum256(k.Token)
	var grainID *types.GrainID
	if v.GrainID != "" {
		grainID = &v.GrainID
	}
	var (
		objectID []byte
		err      error
	)
	if v.ObjectID.IsValid() {
		objectID, err = encodeCapnp(v.ObjectID)
	}
	if err != nil {
		return hash, err
	}
	_, err = tx.sqlTx.Exec(
		`INSERT INTO sturdyRefs
			( sha256
			, ownerType
			, owner
			, expires
			, grainId
			, objectId
			, createdAt
			, label
			, token
			)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
		hash[:],
		k.OwnerType,
		k.Owner,
		v.Expires.Unix(),
		grainID,
		objectID,
		time.Now().Unix(),
		nullString(v.Label),
		v.SealedToken,
	)
	return hash, err
}

// FindGrainObjectRef looks up a grain's saved capability by the canonical
// object id the app returned from AppPersistent.save. The boolean reports
// whether a row exists. Callers use it to reuse an existing token instead of
// creating a second row for the same object.
func (tx Tx) FindGrainObjectRef(grainID types.GrainID, objectID capnp.Struct) (SturdyRefValue, bool, error) {
	objectIDBytes, err := encodeCapnp(objectID)
	if err != nil {
		return SturdyRefValue{}, false, err
	}
	var (
		expires int64
		oid     []byte
		gid     *types.GrainID
		label   sql.NullString
		token   []byte
		ret     SturdyRefValue
	)
	err = tx.sqlTx.QueryRow(
		`SELECT expires, grainId, objectId, label, token
		FROM sturdyRefs
		WHERE ownerType = 'grain' AND grainId = ? AND objectId = ?
		LIMIT 1`,
		grainID,
		objectIDBytes,
	).Scan(&expires, &gid, &oid, &label, &token)
	if errors.Is(err, sql.ErrNoRows) {
		return ret, false, nil
	}
	if err != nil {
		return ret, false, err
	}
	ret.Expires = time.Unix(expires, 0)
	if gid != nil {
		ret.GrainID = *gid
	}
	if len(oid) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](oid)
		if err != nil {
			return SturdyRefValue{}, false, err
		}
	}
	if label.Valid {
		ret.Label = label.String
	}
	ret.SealedToken = token
	return ret, true, nil
}

// Restore a SturdyRef from the database.
func (tx Tx) RestoreSturdyRef(k SturdyRefKey) (SturdyRefValue, error) {
	hash := sha256.Sum256(k.Token)
	row := tx.sqlTx.QueryRow(
		`SELECT expires, grainId, objectId
		FROM sturdyRefs
		WHERE
			ownerType = ?
			AND owner = ?
			AND sha256 = ?
			AND expires > ?
		`,
		k.OwnerType,
		k.Owner,
		hash[:],
		time.Now().Unix(),
	)
	var (
		expires  int64
		objectID []byte
		grainID  *types.GrainID

		ret SturdyRefValue
	)
	err := row.Scan(&expires, &grainID, &objectID)
	err = exc.WrapError("RestoreSturdyRef", err)
	if err != nil {
		return ret, err
	}
	ret.Expires = time.Unix(expires, 0)
	if len(objectID) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](objectID)
	}
	if grainID != nil {
		ret.GrainID = *grainID
	}
	return ret, err
}

// Delete a sturdyref from the database.
func (tx Tx) DeleteSturdyRef(k SturdyRefKey) error {
	hash := sha256.Sum256(k.Token)
	_, err := tx.sqlTx.Exec(`DELETE FROM sturdyRefs WHERE sha256 = ?`, hash[:])
	return err
}

// DeleteGrainRefByToken deletes one sturdyRef a grain saved, named by its
// token, and returns the deleted row so the caller can decide whether that was
// the last reference to its object (M4-03b).
//
// The delete is scoped to ownerType='grain' and this grain: a token saved by
// another grain, or held by an account's keyring, can never be dropped through
// this path even if it leaked. A token that names no row is not an error --
// SandstormApi.drop is idempotent by contract (grain.capnp) -- so the caller
// distinguishes "nothing was there" (found == false) from a failure.
func (tx Tx) DeleteGrainRefByToken(grainID types.GrainID, token []byte) (SturdyRefValue, bool, error) {
	hash := sha256.Sum256(token)
	var (
		oid   []byte
		label sql.NullString
		ret   SturdyRefValue
	)
	err := tx.sqlTx.QueryRow(
		`SELECT objectId, label FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?`,
		grainID,
		hash[:],
	).Scan(&oid, &label)
	if errors.Is(err, sql.ErrNoRows) {
		return ret, false, nil
	}
	if err != nil {
		return ret, false, exc.WrapError("DeleteGrainRefByToken", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?`,
		grainID,
		hash[:],
	); err != nil {
		return ret, false, exc.WrapError("DeleteGrainRefByToken", err)
	}
	ret.GrainID = grainID
	if label.Valid {
		ret.Label = label.String
	}
	if len(oid) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](oid)
		if err != nil {
			return SturdyRefValue{}, false, err
		}
	}
	return ret, true, nil
}

// ErrAmbiguousCapabilityPrefix is returned by DeleteGrainRefByHashPrefix when
// the prefix matches more than one saved capability of the grain. Revoking is
// destructive, so an ambiguous id is refused rather than picking one row.
var ErrAmbiguousCapabilityPrefix = errors.New(
	"capability hash prefix matches more than one saved capability")

// DeleteGrainRefByHashPrefix deletes one sturdyRef the grain saved, named by a
// prefix of the row's sha256 (the 8-byte TokenHashPrefix the listing returns),
// and returns the deleted row so the caller can decide whether that was the
// last reference to its object (M8-02).
//
// Like DeleteGrainRefByToken it is scoped to ownerType='grain' and this grain:
// a token saved by another grain or a row held by an account's keyring can
// never be dropped through this path. A prefix matching no row is not an
// error (found == false, idempotent success); a prefix matching more than one
// row returns ErrAmbiguousCapabilityPrefix and deletes nothing.
func (tx Tx) DeleteGrainRefByHashPrefix(grainID types.GrainID, hashPrefix []byte) (SturdyRefValue, bool, error) {
	if len(hashPrefix) == 0 || len(hashPrefix) > sha256.Size {
		return SturdyRefValue{}, false, errors.New("invalid capability hash prefix length")
	}
	rows, err := tx.sqlTx.Query(
		`SELECT sha256, objectId, label FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ?
			AND substr(sha256, 1, ?) = ?
		LIMIT 2`,
		grainID, len(hashPrefix), hashPrefix,
	)
	if err != nil {
		return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
	}
	type match struct {
		hash  []byte
		oid   []byte
		label sql.NullString
	}
	var matches []match
	for rows.Next() {
		var m match
		if err := rows.Scan(&m.hash, &m.oid, &m.label); err != nil {
			rows.Close()
			return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
		}
		matches = append(matches, m)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
	}
	rows.Close()
	if len(matches) == 0 {
		return SturdyRefValue{}, false, nil
	}
	if len(matches) > 1 {
		return SturdyRefValue{}, false, ErrAmbiguousCapabilityPrefix
	}
	m := matches[0]
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?`,
		grainID, m.hash,
	); err != nil {
		return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
	}
	ret := SturdyRefValue{GrainID: grainID}
	if m.label.Valid {
		ret.Label = m.label.String
	}
	if len(m.oid) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](m.oid)
		if err != nil {
			return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
		}
	}
	return ret, true, nil
}

// CountRefsToObject counts every persistent reference to one of a grain's
// objects: the tokens the grain saved (ownerType='grain') and the open views in
// users' keyrings (ownerType='userkeyring' rows carry the same grainId and
// objectId, see Keyring.AddView). MainView.drop may only fire once this reaches
// zero -- an object a user still has open somewhere is in use, and telling the
// app to free it would delete data under that view.
func (tx Tx) CountRefsToObject(grainID types.GrainID, objectID capnp.Struct) (int, error) {
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return 0, err
	}
	var n int
	err = tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM sturdyRefs WHERE grainId = ? AND objectId = ?`,
		grainID,
		oid,
	).Scan(&n)
	return n, exc.WrapError("CountRefsToObject", err)
}

// DeleteRefsToObject removes the grain-saved references to one object and
// reports how many rows went away. Keyring views are deliberately left alone:
// a user's keyring entry is theirs, not the grain's to delete, and the shell's
// grain list does not show per-view rows. Callers that need to know whether
// anything still refers to the object use CountRefsToObject.
func (tx Tx) DeleteRefsToObject(grainID types.GrainID, objectID capnp.Struct) (int, error) {
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return 0, err
	}
	res, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND grainId = ? AND objectId = ?`,
		grainID,
		oid,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteRefsToObject", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteRefsToObject", err)
	}
	return int(n), nil
}

// SavedCapability is one entry in the grain owner's list of the capabilities
// the grain has saved (SandstormApi.save). It carries no token: the token is a
// bearer secret, and the listing exists so the owner can recognize and revoke a
// saved capability, not restore it.
type SavedCapability struct {
	// TokenHashPrefix is the first 8 bytes of the token's sha256. It
	// identifies the row (and can be echoed back by a revoke request)
	// without being usable as a token.
	TokenHashPrefix []byte
	Label           string
	ObjectID        capnp.Struct
	// GrainID is the grain the saved reference points at, as stored in
	// sturdyRefs.grainId. For an object saved through SandstormApi.save it
	// is the saving grain itself. Empty when the column is NULL.
	GrainID types.GrainID
	// CreatedAt is zero for rows that predate the column (imported data and
	// databases from before M4-03a).
	CreatedAt time.Time
}

// GrainSavedCapabilities lists the capabilities the grain has saved, newest
// first. This is the query behind the owner's revocation UI (R6 of M4-03b);
// there is no UI yet.
func (tx Tx) GrainSavedCapabilities(grainID types.GrainID) ([]SavedCapability, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT sha256, label, objectId, createdAt, grainId
		FROM sturdyRefs
		WHERE ownerType = 'grain' AND grainId = ?
		ORDER BY createdAt DESC, sha256`,
		grainID,
	)
	if err != nil {
		return nil, exc.WrapError("GrainSavedCapabilities", err)
	}
	defer rows.Close()
	var ret []SavedCapability
	for rows.Next() {
		var (
			hash      []byte
			label     sql.NullString
			oid       []byte
			createdAt sql.NullInt64
			grainCol  sql.NullString
			entry     SavedCapability
		)
		if err := rows.Scan(&hash, &label, &oid, &createdAt, &grainCol); err != nil {
			return nil, exc.WrapError("GrainSavedCapabilities", err)
		}
		const prefixLen = 8
		if len(hash) > prefixLen {
			hash = hash[:prefixLen]
		}
		entry.TokenHashPrefix = append([]byte(nil), hash...)
		if label.Valid {
			entry.Label = label.String
		}
		if grainCol.Valid {
			entry.GrainID = types.GrainID(grainCol.String)
		}
		if len(oid) > 0 {
			entry.ObjectID, err = decodeCapnp[capnp.Struct](oid)
			if err != nil {
				return nil, exc.WrapError("GrainSavedCapabilities", err)
			}
		}
		if createdAt.Valid {
			entry.CreatedAt = time.Unix(createdAt.Int64, 0)
		}
		ret = append(ret, entry)
	}
	return ret, exc.WrapError("GrainSavedCapabilities", rows.Err())
}

// CredentialRole gets the role corresponding to the credential. Returns RoleVisitor for unknown
// credentials.
func (tx Tx) CredentialRole(cred types.Credential) (role types.Role, err error) {
	row := tx.sqlTx.QueryRow(`
		SELECT role
		FROM accounts, credentials
		WHERE
			accounts.id = credentials.accountId
			AND credentials.type = ?
			AND credentials.scopedId = ?`,
		cred.Type,
		cred.ScopedID)
	err = row.Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return types.RoleVisitor, nil
	}
	return role, exc.WrapError("CredentialRole", err)
}

// ErrNoSuchInvite is returned when a token names no invite row, either
// because it never existed or because it was revoked.
var ErrNoSuchInvite = errors.New("no such invite")

// ErrInviteUsed is returned when a redemption loses the race for a
// single-use invite, or names an invite that was already redeemed.
var ErrInviteUsed = errors.New("invite has already been used")

// ErrInviteExpired is returned when an invite's expiresAt is in the past.
var ErrInviteExpired = errors.New("invite has expired")

// ErrNoSuchAccount is returned when a query names an account id that has no
// row.
var ErrNoSuchAccount = errors.New("no such account")

// Invite is a row in the invites table. Only the sha256 of the token is
// stored; the caller keeps the plaintext token for the URL it hands out.
//
// ExpiresAt and UsedAt are zero for "never expires" and "not used"
// respectively.
type Invite struct {
	TokenHash []byte
	Role      types.Role
	Note      string
	Email     string

	// CreatedBy is empty for headless invites (the CLI or the legacy
	// importer), which have no logged-in admin to attribute.
	CreatedBy types.AccountID
	CreatedAt time.Time
	ExpiresAt time.Time

	// UsedBy is empty when the redeem path could not identify the
	// account (legacy imports record only that the key was used).
	UsedBy types.AccountID
	UsedAt time.Time
}

// Used reports whether the invite has been redeemed.
func (i Invite) Used() bool { return !i.UsedAt.IsZero() }

// Expired reports whether the invite has passed its expiry at now. A zero
// ExpiresAt never expires.
func (i Invite) Expired(now time.Time) bool {
	return !i.ExpiresAt.IsZero() && now.After(i.ExpiresAt)
}

const inviteColumns = `tokenHash, role, note, email, createdBy, createdAt, expiresAt, usedBy, usedAt`

// scanInvite reads one row in inviteColumns order.
func scanInvite(row interface{ Scan(...any) error }) (Invite, error) {
	var (
		inv       Invite
		createdBy sql.NullString
		createdAt int64
		expiresAt sql.NullInt64
		usedBy    sql.NullString
		usedAt    sql.NullInt64
	)
	err := row.Scan(
		&inv.TokenHash, &inv.Role, &inv.Note, &inv.Email,
		&createdBy, &createdAt, &expiresAt, &usedBy, &usedAt,
	)
	if err != nil {
		return Invite{}, err
	}
	inv.CreatedBy = types.AccountID(createdBy.String)
	inv.CreatedAt = time.Unix(createdAt, 0)
	if expiresAt.Valid {
		inv.ExpiresAt = time.Unix(expiresAt.Int64, 0)
	}
	inv.UsedBy = types.AccountID(usedBy.String)
	if usedAt.Valid {
		inv.UsedAt = time.Unix(usedAt.Int64, 0)
	}
	return inv, nil
}

// CreateInvite inserts a new invite. The caller generates the token and
// passes tokenutil.HashToken(token).
func (tx Tx) CreateInvite(inv Invite) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO invites
			( tokenHash
			, role
			, note
			, email
			, createdBy
			, createdAt
			, expiresAt
			, usedBy
			, usedAt
			)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		inv.TokenHash,
		inv.Role,
		inv.Note,
		inv.Email,
		nullAccountID(inv.CreatedBy),
		inv.CreatedAt.Unix(),
		unixOrNull(inv.ExpiresAt),
		nullAccountID(inv.UsedBy),
		unixOrNull(inv.UsedAt),
	)
	return exc.WrapError("CreateInvite", err)
}

// InviteByToken returns the invite whose token hashes to tokenHash, or
// ErrNoSuchInvite.
func (tx Tx) InviteByToken(tokenHash []byte) (Invite, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+inviteColumns+` FROM invites WHERE tokenHash = ?`,
		tokenHash,
	)
	inv, err := scanInvite(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Invite{}, ErrNoSuchInvite
	}
	return inv, exc.WrapError("InviteByToken", err)
}

// ListInvites returns every invite, newest first. Revoked invites are
// deleted, so they are not listed.
func (tx Tx) ListInvites() ([]Invite, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT ` + inviteColumns + ` FROM invites
		ORDER BY createdAt DESC, tokenHash`)
	if err != nil {
		return nil, exc.WrapError("ListInvites", err)
	}
	defer rows.Close()
	var ret []Invite
	for rows.Next() {
		inv, err := scanInvite(rows)
		if err != nil {
			return nil, exc.WrapError("ListInvites", err)
		}
		ret = append(ret, inv)
	}
	return ret, exc.WrapError("ListInvites", rows.Err())
}

// RevokeInvite deletes the invite. It reports whether a row was deleted; a
// second revoke of the same invite is false, not an error.
func (tx Tx) RevokeInvite(tokenHash []byte) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM invites WHERE tokenHash = ?`, tokenHash)
	if err != nil {
		return false, exc.WrapError("RevokeInvite", err)
	}
	n, err := res.RowsAffected()
	return n > 0, exc.WrapError("RevokeInvite", err)
}

// RedeemInvite marks the invite used by accountID and returns its role. It
// must run in the same transaction as the account and credential inserts:
// a half-created account with a used invite is unrecoverable.
//
// The UPDATE is the concurrency guard: only one caller can flip usedBy from
// NULL, and RowsAffected reports whether this caller won. The account row
// must already exist in this transaction, since usedBy references accounts.
func (tx Tx) RedeemInvite(tokenHash []byte, accountID types.AccountID, now time.Time) (types.Role, error) {
	inv, err := tx.InviteByToken(tokenHash)
	if err != nil {
		return "", err
	}
	if inv.Used() {
		return "", ErrInviteUsed
	}
	if inv.Expired(now) {
		return "", ErrInviteExpired
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE invites SET usedBy = ?, usedAt = ?
		WHERE tokenHash = ? AND usedBy IS NULL AND usedAt IS NULL`,
		accountID, now.Unix(), tokenHash,
	)
	if err != nil {
		return "", exc.WrapError("RedeemInvite", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", exc.WrapError("RedeemInvite", err)
	}
	if n != 1 {
		// Another redemption committed between the read and the write.
		return "", ErrInviteUsed
	}
	return inv.Role, nil
}

// AccountRole returns the account's current role, or ErrNoSuchAccount.
func (tx Tx) AccountRole(accountID types.AccountID) (types.Role, error) {
	var role types.Role
	err := tx.sqlTx.QueryRow(
		`SELECT role FROM accounts WHERE id = ?`, accountID,
	).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoSuchAccount
	}
	return role, exc.WrapError("AccountRole", err)
}

// FirstAdminAccountID returns the id of one admin account, in id order. It is
// how a headless invite or a legacy import finds an account to attribute work
// to; ok is false when the server has no admin yet.
func (tx Tx) FirstAdminAccountID() (id types.AccountID, ok bool, err error) {
	err = tx.sqlTx.QueryRow(
		`SELECT id FROM accounts WHERE role = ? ORDER BY id LIMIT 1`,
		types.RoleAdmin,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, true, exc.WrapError("FirstAdminAccountID", err)
}

// nullAccountID converts the empty account id to SQL NULL, the "unknown"
// convention in columns like invites.createdBy.
func nullAccountID(id types.AccountID) any {
	if id == "" {
		return nil
	}
	return string(id)
}

// unixOrNull stores a zero time as SQL NULL.
func unixOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// ErrNoSuchSession is returned when a query names a session id that has no
// row. A deleted row behaves exactly like an unknown id: the session is gone.
var ErrNoSuchSession = errors.New("no such session")

// Session is a row in the sessions table: a server-side record of a login.
// The sealed cookie remains the authority on who the caller is; this row says
// whether that cookie is still allowed to act.
//
// RevokedAt is zero while the session is live. A revoked row is never valid
// again and exists only for the audit trail until the purge deletes it.
type Session struct {
	ID         string
	AccountID  types.AccountID
	CreatedAt  time.Time
	LastSeenAt time.Time
	UserAgent  string
	RemoteAddr string
	RevokedAt  time.Time

	// CSRFToken is the per-session token that state-changing HTML forms
	// must echo (M3-07b). Empty for rows written before the column existed;
	// the server generates one on first use (servermain.csrfToken).
	CSRFToken string
}

// Revoked reports whether the session has been logged out or revoked.
func (s Session) Revoked() bool { return !s.RevokedAt.IsZero() }

const sessionColumns = `id, accountId, createdAt, lastSeenAt, userAgent, remoteAddr, revokedAt, csrfToken`

// scanSession reads one row in sessionColumns order.
func scanSession(row interface{ Scan(...any) error }) (Session, error) {
	var (
		id, accountID         string
		createdAt, lastSeenAt int64
		userAgent, remoteAddr string
		revokedAt             sql.NullInt64
		csrfToken             string
	)
	err := row.Scan(&id, &accountID, &createdAt, &lastSeenAt, &userAgent, &remoteAddr, &revokedAt, &csrfToken)
	if err != nil {
		return Session{}, err
	}
	s := Session{
		ID:         id,
		AccountID:  types.AccountID(accountID),
		CreatedAt:  time.Unix(createdAt, 0),
		LastSeenAt: time.Unix(lastSeenAt, 0),
		UserAgent:  userAgent,
		RemoteAddr: remoteAddr,
		CSRFToken:  csrfToken,
	}
	if revokedAt.Valid {
		s.RevokedAt = time.Unix(revokedAt.Int64, 0)
	}
	return s, nil
}

// CreateSession records a new login. id is the base64url text form of the
// cookie's session id (session.IDKey); the caller has already resolved the
// account.
func (tx Tx) CreateSession(s Session) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO sessions (id, accountId, createdAt, lastSeenAt, userAgent, remoteAddr, csrfToken)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.ID,
		s.AccountID,
		s.CreatedAt.Unix(),
		s.LastSeenAt.Unix(),
		s.UserAgent,
		s.RemoteAddr,
		s.CSRFToken,
	)
	return exc.WrapError("CreateSession", err)
}

// SetSessionCSRFToken stores the token for an existing session. It is called
// for rows minted before the column existed; new sessions get theirs at
// creation.
func (tx Tx) SetSessionCSRFToken(id, token string) error {
	res, err := tx.sqlTx.Exec(
		`UPDATE sessions SET csrfToken = ? WHERE id = ?`, token, id)
	if err != nil {
		return exc.WrapError("SetSessionCSRFToken", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetSessionCSRFToken", err)
	}
	if n == 0 {
		return ErrNoSuchSession
	}
	return nil
}

// SessionByID returns the session row with the given id, or ErrNoSuchSession.
func (tx Tx) SessionByID(id string) (Session, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+sessionColumns+` FROM sessions WHERE id = ?`, id)
	s, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNoSuchSession
	}
	return s, exc.WrapError("SessionByID", err)
}

// TouchSession records that the session was used at at. It deliberately does
// not filter on revokedAt: a revoked session that is still being presented is
// not "active", but a broken timestamp is not worth failing the caller over,
// and the validity check decides whether the request proceeds.
func (tx Tx) TouchSession(id string, at time.Time) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE sessions SET lastSeenAt = ? WHERE id = ?`, at.Unix(), id)
	return exc.WrapError("TouchSession", err)
}

// RevokeSession marks one of accountID's live sessions revoked. It reports
// whether a row changed; an unknown id, another account's session, and an
// already-revoked session all report false.
func (tx Tx) RevokeSession(id string, accountID types.AccountID, at time.Time) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE sessions SET revokedAt = ?
		WHERE id = ? AND accountId = ? AND revokedAt IS NULL`,
		at.Unix(), id, accountID)
	if err != nil {
		return false, exc.WrapError("RevokeSession", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("RevokeSession", err)
	}
	return n > 0, nil
}

// RevokeAllSessions revokes every live session of accountID except keepID (the
// caller's own session, which it keeps). It returns the number revoked.
func (tx Tx) RevokeAllSessions(accountID types.AccountID, keepID string, at time.Time) (int64, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE sessions SET revokedAt = ?
		WHERE accountId = ? AND id != ? AND revokedAt IS NULL`,
		at.Unix(), accountID, keepID)
	if err != nil {
		return 0, exc.WrapError("RevokeAllSessions", err)
	}
	return res.RowsAffected()
}

// ListSessions returns accountID's live sessions, most recently used first.
// Revoked rows are not listed: the page shows the sessions that can still act.
func (tx Tx) ListSessions(accountID types.AccountID) ([]Session, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+sessionColumns+` FROM sessions
		WHERE accountId = ? AND revokedAt IS NULL
		ORDER BY lastSeenAt DESC, createdAt DESC, id`,
		accountID)
	if err != nil {
		return nil, exc.WrapError("ListSessions", err)
	}
	defer rows.Close()
	var ret []Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, exc.WrapError("ListSessions", err)
		}
		ret = append(ret, s)
	}
	return ret, exc.WrapError("ListSessions", rows.Err())
}

// DeleteSessionsRevokedBefore deletes rows revoked before cutoff and returns
// how many were removed. Live rows are never touched, however old.
func (tx Tx) DeleteSessionsRevokedBefore(cutoff time.Time) (int64, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM sessions WHERE revokedAt IS NOT NULL AND revokedAt < ?`,
		cutoff.Unix())
	if err != nil {
		return 0, exc.WrapError("DeleteSessionsRevokedBefore", err)
	}
	return res.RowsAffected()
}

// Setting is one row of the settings table: an admin override of a setting
// declared in capnp/settings.capnp. Its type and default live in the schema,
// not here.
type Setting struct {
	Name      string
	Value     string
	UpdatedAt time.Time
	// UpdatedBy is empty when the writer was not a logged-in account (CLI,
	// import, or a row written before attribution existed).
	UpdatedBy types.AccountID
}

const settingColumns = `name, value, updatedAt, updatedBy`

// scanSetting reads one row in settingColumns order.
func scanSetting(row interface{ Scan(...any) error }) (Setting, error) {
	var (
		s         Setting
		updatedAt int64
		updatedBy sql.NullString
	)
	if err := row.Scan(&s.Name, &s.Value, &updatedAt, &updatedBy); err != nil {
		return Setting{}, err
	}
	s.UpdatedAt = time.Unix(updatedAt, 0)
	if updatedBy.Valid {
		s.UpdatedBy = types.AccountID(updatedBy.String)
	}
	return s, nil
}

// Setting returns the stored row for name. The bool is false when the setting
// has no override, which is different from a stored empty string.
func (tx Tx) Setting(name string) (Setting, bool, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+settingColumns+` FROM settings WHERE name = ?`, name)
	s, err := scanSetting(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Setting{}, false, nil
	}
	return s, err == nil, exc.WrapError("Setting", err)
}

// Settings returns every stored override, ordered by name.
func (tx Tx) Settings() ([]Setting, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT ` + settingColumns + ` FROM settings ORDER BY name`)
	if err != nil {
		return nil, exc.WrapError("Settings", err)
	}
	defer rows.Close()
	var ret []Setting
	for rows.Next() {
		s, err := scanSetting(rows)
		if err != nil {
			return nil, exc.WrapError("Settings", err)
		}
		ret = append(ret, s)
	}
	return ret, exc.WrapError("Settings", rows.Err())
}

// SetSetting inserts or replaces a setting override. A zero UpdatedAt is
// replaced with the current time; callers that need a fixed timestamp (import
// or tests) set it explicitly.
func (tx Tx) SetSetting(s Setting) error {
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = time.Now()
	}
	var updatedBy any
	if s.UpdatedBy != "" {
		updatedBy = string(s.UpdatedBy)
	}
	_, err := tx.sqlTx.Exec(
		`INSERT INTO settings (name, value, updatedAt, updatedBy)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			value = excluded.value,
			updatedAt = excluded.updatedAt,
			updatedBy = excluded.updatedBy`,
		s.Name, s.Value, s.UpdatedAt.Unix(), updatedBy)
	return exc.WrapError("SetSetting", err)
}

// DeleteSetting removes an override, falling back to the env value or schema
// default. Deleting a setting that is not stored is not an error.
func (tx Tx) DeleteSetting(name string) error {
	_, err := tx.sqlTx.Exec(`DELETE FROM settings WHERE name = ?`, name)
	return exc.WrapError("DeleteSetting", err)
}

// The DB-level wrappers below exist for callers that do not already hold a
// transaction, notably the settings.Source read path (which runs once per
// request for live-editable settings).

func (db DB) SettingValue(name string) (string, bool, error) {
	tx, err := db.Begin()
	if err != nil {
		return "", false, exc.WrapError("SettingValue", err)
	}
	defer tx.Rollback()
	s, ok, err := tx.Setting(name)
	return s.Value, ok, err
}

func (db DB) SettingNames() ([]string, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, exc.WrapError("SettingNames", err)
	}
	defer tx.Rollback()
	rows, err := tx.Settings()
	if err != nil {
		return nil, err
	}
	names := make([]string, len(rows))
	for i, s := range rows {
		names[i] = s.Name
	}
	return names, nil
}

func (db DB) SetSettingValue(name, value, updatedBy string) error {
	tx, err := db.Begin()
	if err != nil {
		return exc.WrapError("SetSettingValue", err)
	}
	defer tx.Rollback()
	if err := tx.SetSetting(Setting{
		Name:      name,
		Value:     value,
		UpdatedBy: types.AccountID(updatedBy),
	}); err != nil {
		return err
	}
	return exc.WrapError("SetSettingValue", tx.Commit())
}

// ActivityEntry is one row of an account's activity feed (M4-06a), joined with
// the grain title so the shell can group events by grain without a keyring
// sync. Times are Unix seconds; a zero ReadAt means unread.
type ActivityEntry struct {
	ID         int64
	GrainID    types.GrainID
	GrainTitle string
	Path       string
	ThreadPath string
	TypeID     uint16
	Title      string
	Body       string
	CreatedAt  time.Time
	ReadAt     time.Time
}

// NewActivity is one fan-out row to insert: one account's copy of one event.
// ThreadPath is empty when the event is not part of a thread; the column is
// NULL then, so "no thread" is distinguishable from "thread at the grain
// root" only by the caller passing "".
//
// ActorID is the account whose SessionContext posted the event, or empty for
// backgroundActivity (no acting user). Mentioned is true when the app listed
// this recipient with ActivityEvent.User.mentioned; it is what allows the
// email digest to send (M4-06b).
type NewActivity struct {
	GrainID    types.GrainID
	AccountID  types.AccountID
	ActorID    types.AccountID
	Path       string
	ThreadPath string
	TypeID     uint16
	Title      string
	Body       string
	Mentioned  bool
	CreatedAt  time.Time
}

// InsertActivity writes one recipient's copy of an event. The caller decides
// the recipient set (and checks that each one can still see the grain); this
// method only stores a row.
func (tx Tx) InsertActivity(a NewActivity) error {
	var threadPath any
	if a.ThreadPath != "" {
		threadPath = a.ThreadPath
	}
	var actorID any
	if a.ActorID != "" {
		actorID = a.ActorID
	}
	_, err := tx.sqlTx.Exec(
		`INSERT INTO activity
			(grainId, accountId, actorId, path, threadPath, typeId, title, body,
			 mentioned, createdAt)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.GrainID,
		a.AccountID,
		actorID,
		a.Path,
		threadPath,
		a.TypeID,
		a.Title,
		a.Body,
		a.Mentioned,
		a.CreatedAt.Unix(),
	)
	if err != nil {
		return exc.WrapError("InsertActivity", err)
	}
	return nil
}

// activityVisibleTo is the read-side access predicate for the activity feed
// (M4-06a R7): a recipient who lost access to the grain - by revoking a link
// or a grant - must not see its title or path, and a trashed grain's feed is
// not linked to. It repeats the same three sources as AccountGrainPermissions:
// ownership, a live keyring entry, and a named grant. The outer query must
// alias the tables as `activity` and `grains`, and pass the current Unix time
// for the keyring expiry check.
const activityVisibleTo = `
	AND (
		grains.ownerId = activity.accountId
		OR EXISTS (
			SELECT 1 FROM sturdyRefs
			JOIN keyringEntries ON keyringEntries.sha256 = sturdyRefs.sha256
			WHERE sturdyRefs.grainId = activity.grainId
			  AND sturdyRefs.objectId IS NULL
			  AND sturdyRefs.ownerType = 'userkeyring'
			  AND sturdyRefs.owner = activity.accountId
			  AND (sturdyRefs.expires IS NULL OR sturdyRefs.expires > ?)
		)
		OR EXISTS (
			SELECT 1 FROM grants
			WHERE grants.grainId = activity.grainId
			  AND grants.granteeId = activity.accountId
		)
	)`

// ActivityForAccount lists one account's activity, newest first, with
// id > since. A `since` of 0 therefore returns the newest `limit` events,
// which is what the feed page loads; a later poll passes the `next` value the
// previous call returned and receives only what is new. Events whose grain
// was trashed or that the account can no longer access are filtered out
// (R7); a grain deleted for good has no `grains` row and cannot join.
func (tx Tx) ActivityForAccount(accountID types.AccountID, since int64, limit int) ([]ActivityEntry, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT
			activity.id, activity.grainId, grains.title, activity.path,
			activity.threadPath, activity.typeId, activity.title, activity.body,
			activity.createdAt, activity.readAt
		FROM activity
		JOIN grains ON grains.id = activity.grainId
		WHERE activity.accountId = ? AND activity.id > ? AND grains.deletedAt IS NULL`+
			activityVisibleTo+
			` ORDER BY activity.id DESC LIMIT ?`,
		accountID,
		since,
		time.Now().Unix(),
		limit,
	)
	if err != nil {
		return nil, exc.WrapError("ActivityForAccount", err)
	}
	defer rows.Close()

	var out []ActivityEntry
	for rows.Next() {
		var (
			a          ActivityEntry
			threadPath sql.NullString
			readAt     sql.NullInt64
			createdAt  int64
		)
		if err := rows.Scan(
			&a.ID, &a.GrainID, &a.GrainTitle, &a.Path, &threadPath,
			&a.TypeID, &a.Title, &a.Body, &createdAt, &readAt,
		); err != nil {
			return nil, exc.WrapError("ActivityForAccount: scan", err)
		}
		a.ThreadPath = threadPath.String
		a.CreatedAt = time.Unix(createdAt, 0)
		if readAt.Valid {
			a.ReadAt = time.Unix(readAt.Int64, 0)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("ActivityForAccount: rows", err)
	}
	return out, nil
}

// UnreadActivityCount counts the account's unread activity that it can still
// see. It is the badge's source of truth; it applies the same read-side filter
// as ActivityForAccount so a revoked recipient's badge drops with its rows.
func (tx Tx) UnreadActivityCount(accountID types.AccountID) (int, error) {
	var n int
	err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*)
		FROM activity
		JOIN grains ON grains.id = activity.grainId
		WHERE activity.accountId = ? AND activity.readAt IS NULL AND grains.deletedAt IS NULL`+
			activityVisibleTo,
		accountID,
		time.Now().Unix(),
	).Scan(&n)
	if err != nil {
		return 0, exc.WrapError("UnreadActivityCount", err)
	}
	return n, nil
}

// MarkActivityRead marks the given rows read for accountID, ignoring ids that
// belong to another account or are already read. It returns the number of rows
// it actually changed.
func (tx Tx) MarkActivityRead(accountID types.AccountID, ids []int64, now time.Time) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(ids)+2)
	args = append(args, now.Unix(), accountID)
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE activity SET readAt = ?
		WHERE accountId = ? AND readAt IS NULL AND id IN (`+
			strings.Join(placeholders, ",")+`)`,
		args...,
	)
	if err != nil {
		return 0, exc.WrapError("MarkActivityRead", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("MarkActivityRead: rows affected", err)
	}
	return int(n), nil
}

// DeleteActivityBefore deletes activity created strictly before cutoff and
// returns how many rows went. The 90-day retention purge (M4-06a R6) calls it
// from the same loop that expires trash and sessions.
func (tx Tx) DeleteActivityBefore(cutoff time.Time) (int, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM activity WHERE createdAt < ?`, cutoff.Unix(),
	)
	if err != nil {
		return 0, exc.WrapError("DeleteActivityBefore", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteActivityBefore: rows affected", err)
	}
	return int(n), nil
}

// ActivityDigestEntry is one row of the email digest (M4-06b): the feed fields
// plus the acting account, because R1 wants the actor's display name in the
// message and ActivityEntry does not carry it.
type ActivityDigestEntry struct {
	ActivityEntry
	ActorID types.AccountID
}

// UnreadMentionsForAccount lists the account's unread mentions, newest first,
// up to limit, for the email digest. It applies the same read-side visibility
// filter as ActivityForAccount: a mention whose grain was trashed or whose
// grant was revoked is not emailed, because the email must never carry
// something the recipient cannot currently view (M4-06b R7 / Pitfalls).
func (tx Tx) UnreadMentionsForAccount(accountID types.AccountID, limit int) ([]ActivityDigestEntry, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT
			activity.id, activity.grainId, grains.title, activity.path,
			activity.threadPath, activity.typeId, activity.title, activity.body,
			activity.actorId, activity.createdAt, activity.readAt
		FROM activity
		JOIN grains ON grains.id = activity.grainId
		WHERE activity.accountId = ? AND activity.mentioned = 1
		  AND activity.readAt IS NULL AND grains.deletedAt IS NULL`+
			activityVisibleTo+
			` ORDER BY activity.id ASC LIMIT ?`,
		accountID,
		time.Now().Unix(),
		limit,
	)
	if err != nil {
		return nil, exc.WrapError("UnreadMentionsForAccount", err)
	}
	defer rows.Close()

	var out []ActivityDigestEntry
	for rows.Next() {
		var (
			e          ActivityDigestEntry
			actorID    sql.NullString
			threadPath sql.NullString
			readAt     sql.NullInt64
			createdAt  int64
		)
		if err := rows.Scan(
			&e.ID, &e.GrainID, &e.GrainTitle, &e.Path, &threadPath,
			&e.TypeID, &e.Title, &e.Body, &actorID, &createdAt, &readAt,
		); err != nil {
			return nil, exc.WrapError("UnreadMentionsForAccount: scan", err)
		}
		e.ActorID = types.AccountID(actorID.String)
		e.ThreadPath = threadPath.String
		e.CreatedAt = time.Unix(createdAt, 0)
		if readAt.Valid {
			e.ReadAt = time.Unix(readAt.Int64, 0)
		}
		out = append(out, e)
	}
	return out, exc.WrapError("UnreadMentionsForAccount: rows", rows.Err())
}

// OngoingNotification is one row of the ongoingNotifications table (M4-06b):
// a notification an app registered through stayAwake, plus the grain title so
// the shell can label it without a keyring sync.
type OngoingNotification struct {
	ID string
	// AccountID is who may dismiss the notification (the grain owner; see
	// M4-06b's Implementation notes). It is filled on insert and left empty
	// by the listing, which is already scoped to one account.
	AccountID  types.AccountID
	GrainID    types.GrainID
	GrainTitle string
	Caption    string
	CreatedAt  time.Time
}

// InsertOngoingNotification records one registered stayAwake notification. The
// row is keyed by the stay-awake registry's handle id, which is what
// ExternalApi.dismissNotification takes.
func (tx Tx) InsertOngoingNotification(n OngoingNotification) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO ongoingNotifications (id, grainId, accountId, caption, createdAt)
		VALUES (?, ?, ?, ?, ?)`,
		n.ID,
		n.GrainID,
		n.AccountID,
		n.Caption,
		n.CreatedAt.Unix(),
	)
	if err != nil {
		return exc.WrapError("InsertOngoingNotification", err)
	}
	return nil
}

// OngoingNotificationsForAccount lists the account's live notifications,
// oldest first, with the grain title. A notification whose grain was deleted
// cannot join and is omitted, so the shell never offers a dead dismiss.
func (tx Tx) OngoingNotificationsForAccount(accountID types.AccountID) ([]OngoingNotification, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT n.id, n.grainId, grains.title, n.caption, n.createdAt
		FROM ongoingNotifications n
		JOIN grains ON grains.id = n.grainId
		WHERE n.accountId = ? AND grains.deletedAt IS NULL
		ORDER BY n.createdAt ASC, n.id ASC`,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("OngoingNotificationsForAccount", err)
	}
	defer rows.Close()
	var out []OngoingNotification
	for rows.Next() {
		var (
			n         OngoingNotification
			createdAt int64
		)
		if err := rows.Scan(&n.ID, &n.GrainID, &n.GrainTitle, &n.Caption, &createdAt); err != nil {
			return nil, exc.WrapError("OngoingNotificationsForAccount: scan", err)
		}
		n.CreatedAt = time.Unix(createdAt, 0)
		out = append(out, n)
	}
	return out, exc.WrapError("OngoingNotificationsForAccount: rows", rows.Err())
}

// DeleteOngoingNotification removes one notification owned by accountID and
// reports whether a row went. Scoping by account makes a guessed id another
// account's notification a no-op rather than a dismissal.
func (tx Tx) DeleteOngoingNotification(accountID types.AccountID, id string) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM ongoingNotifications WHERE id = ? AND accountId = ?`,
		id, accountID,
	)
	if err != nil {
		return false, exc.WrapError("DeleteOngoingNotification", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("DeleteOngoingNotification: rows affected", err)
	}
	return n > 0, nil
}

// DeleteOngoingNotificationByID removes a notification without an owner check.
// The stay-awake registry calls it when the app cancels, drops its handle, or
// the safety expiry fires: those paths already know the row is gone from the
// live registry, so there is nothing to authorize.
func (tx Tx) DeleteOngoingNotificationByID(id string) error {
	_, err := tx.sqlTx.Exec(`DELETE FROM ongoingNotifications WHERE id = ?`, id)
	return exc.WrapError("DeleteOngoingNotificationByID", err)
}

// DeleteAllOngoingNotifications clears the table. The server calls it at
// startup: the app capabilities these rows refer to died with the previous
// process, so a notification must not reappear until the app calls stayAwake
// again (M4-06b R6).
func (tx Tx) DeleteAllOngoingNotifications() error {
	_, err := tx.sqlTx.Exec(`DELETE FROM ongoingNotifications`)
	return exc.WrapError("DeleteAllOngoingNotifications", err)
}

// AccountWantsEmailNotifications reports the account's email opt-out flag. A
// NULL column means yes: imported accounts and rows written before the column
// existed have no stored preference.
func (tx Tx) AccountWantsEmailNotifications(accountID types.AccountID) (bool, error) {
	var v sql.NullInt64
	err := tx.sqlTx.QueryRow(
		`SELECT emailNotifications FROM accounts WHERE id = ?`, accountID,
	).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNoSuchAccount
	}
	if err != nil {
		return false, exc.WrapError("AccountWantsEmailNotifications", err)
	}
	return !v.Valid || v.Int64 != 0, nil
}

// SetAccountEmailNotifications writes the account's email opt-out flag.
func (tx Tx) SetAccountEmailNotifications(accountID types.AccountID, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE accounts SET emailNotifications = ? WHERE id = ?`, v, accountID,
	)
	if err != nil {
		return exc.WrapError("SetAccountEmailNotifications", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetAccountEmailNotifications: rows affected", err)
	}
	if n == 0 {
		return ErrNoSuchAccount
	}
	return nil
}
