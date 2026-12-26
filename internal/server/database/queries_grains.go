package database

// This file contains SQL query wrappers for queries_grains.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"database/sql"
	"errors"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

type NewGrain struct {
	GrainID types.GrainID
	PkgID   types.ID[Package]
	OwnerID types.AccountID
	Title   string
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
	// Cross-grain powerbox attachments owned by this grain are removed here
	// explicitly (their grainId names the source grain, not this one); rows
	// pointing at this grain as their source go with the grainId clause.
	if _, err := tx.DeleteGrainAttachmentsByOwner(grainID); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: attachments", err)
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
	// M17-04: a grain's inbound mailboxes and messages die with it. The
	// message rows are deleted explicitly (like the rows above) so the
	// purge is complete even where foreign-key enforcement is off; the
	// caller removes the files under the mail directory.
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM mailMessages WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: mailMessages", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM mailboxes WHERE grainId = ?`, grainID,
	); err != nil {
		return exc.WrapError("PermanentlyDeleteGrain: mailboxes", err)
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
	defer func() { _ = rows.Close() }()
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
	defer func() { _ = rows.Close() }()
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
