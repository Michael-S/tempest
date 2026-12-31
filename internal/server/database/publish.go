package database

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// ErrNoSuchPublishedSite is returned when a public id names no row, or names
// one the caller may not manage.
var ErrNoSuchPublishedSite = errors.New("no such published site")

// ErrNotPublishedSiteOwner is returned when a caller who does not own the grain
// tries to publish it.
var ErrNotPublishedSiteOwner = errors.New("only the grain owner can publish it")

// PublishedSite is one row of publishedSites (M6-02): a grain's public id and
// whether the owner has made its sandbox/www directory visible at that id.
//
// Published is false for a row the app allocated on getPublicId but the owner
// has not published; RevokedAt is set when the owner unpublishes. A site is
// publicly served only when Published and RevokedAt == nil.
type PublishedSite struct {
	PublicID     string
	GrainID      types.GrainID
	AccountID    types.AccountID
	Path         string
	CreatedAt    time.Time
	RevokedAt    *time.Time
	Published    bool
	AllowScripts bool

	// GrainTitle is filled by listing queries only.
	GrainTitle string
}

// OwnedGrain is the minimal grain description the publishing page needs.
type OwnedGrain struct {
	ID    types.GrainID
	Title string
}

const publishedSiteColumns = `s.publicId, s.grainId, s.accountId, s.path,
	s.createdAt, s.revokedAt, s.published, s.allowScripts`

type publishedSiteScanner interface {
	Scan(dest ...any) error
}

// scanPublishedSite reads publishedSiteColumns, plus an optional title column
// when withTitle is true. The title is the last selected column.
func scanPublishedSite(row publishedSiteScanner, withTitle bool) (PublishedSite, error) {
	var (
		site         PublishedSite
		createdAt    int64
		revokedAt    sql.NullInt64
		published    int
		allowScripts int
		title        sql.NullString
	)
	dest := []any{
		&site.PublicID,
		&site.GrainID,
		&site.AccountID,
		&site.Path,
		&createdAt,
		&revokedAt,
		&published,
		&allowScripts,
	}
	if withTitle {
		dest = append(dest, &title)
	}
	if err := row.Scan(dest...); err != nil {
		return PublishedSite{}, err
	}
	site.CreatedAt = time.Unix(createdAt, 0)
	if revokedAt.Valid {
		t := time.Unix(revokedAt.Int64, 0)
		site.RevokedAt = &t
	}
	site.Published = published != 0
	site.AllowScripts = allowScripts != 0
	site.GrainTitle = title.String
	return site, nil
}

// PublishedSiteForGrainPath reads the row for (grain, path), or
// ErrNoSuchPublishedSite. The row is returned even when unpublished or
// revoked, so callers can inspect the state.
func (tx Tx) PublishedSiteForGrainPath(grainID types.GrainID, path string) (PublishedSite, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+publishedSiteColumns+` FROM publishedSites s
		WHERE s.grainId = ? AND s.path = ?`,
		grainID, path,
	)
	site, err := scanPublishedSite(row, false)
	if errors.Is(err, sql.ErrNoRows) {
		return PublishedSite{}, ErrNoSuchPublishedSite
	}
	if err != nil {
		return PublishedSite{}, exc.WrapError("PublishedSiteForGrainPath", err)
	}
	return site, nil
}

// EnsurePublicID returns the grain's site row for path, allocating a fresh
// 128-bit base64url public id (and inserting an unpublished row owned by the
// grain owner) when none exists. Repeated calls return the same id: the id is
// stable for the grain, as HackSessionContext.getPublicId promises.
//
// The generated id never starts with "ui-": that prefix is the grain-view host
// namespace, and the router matches ui- hosts first.
func (tx Tx) EnsurePublicID(grainID types.GrainID, path string, now time.Time) (PublishedSite, error) {
	if site, err := tx.PublishedSiteForGrainPath(grainID, path); err == nil {
		return site, nil
	} else if !errors.Is(err, ErrNoSuchPublishedSite) {
		return PublishedSite{}, err
	}

	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		return PublishedSite{}, exc.WrapError("EnsurePublicID: grain owner", err)
	}
	for attempt := 0; attempt < 8; attempt++ {
		publicID := tokenutil.Gen128Base64()
		if strings.HasPrefix(publicID, "ui-") {
			continue
		}
		res, err := tx.sqlTx.Exec(
			`INSERT INTO publishedSites
				(publicId, grainId, accountId, path, createdAt, published, allowScripts)
				VALUES (?, ?, ?, ?, ?, 0, 0)
				ON CONFLICT DO NOTHING`,
			publicID, grainID, owner, path, now.Unix(),
		)
		if err != nil {
			return PublishedSite{}, exc.WrapError("EnsurePublicID: insert", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return PublishedSite{}, exc.WrapError("EnsurePublicID: rows", err)
		}
		if n == 0 {
			// Either another caller inserted the (grain, path) row first
			// (the lookup finds it) or the random id collided with an
			// unrelated row (retry with a fresh id).
			if site, err := tx.PublishedSiteForGrainPath(grainID, path); err == nil {
				return site, nil
			}
			continue
		}
		return tx.PublishedSiteForGrainPath(grainID, path)
	}
	return PublishedSite{}, errors.New("EnsurePublicID: could not allocate a public id")
}

// PublishedSiteByPublicID looks up a site for the public host, with the grain
// title filled in. A grain in the trash is reported as absent, so its public
// URL 404s while it is trashed.
func (tx Tx) PublishedSiteByPublicID(publicID string) (PublishedSite, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+publishedSiteColumns+`, g.title
		FROM publishedSites s
		JOIN grains g ON g.id = s.grainId
		WHERE s.publicId = ? AND g.deletedAt IS NULL`,
		publicID,
	)
	site, err := scanPublishedSite(row, true)
	if errors.Is(err, sql.ErrNoRows) {
		return PublishedSite{}, ErrNoSuchPublishedSite
	}
	if err != nil {
		return PublishedSite{}, exc.WrapError("PublishedSiteByPublicID", err)
	}
	return site, nil
}

// PublishGrainSite makes the grain's site public at its public id, allocating
// the id if the app has never asked for one. allowScripts sets whether the
// public host's CSP lets the site's own scripts run. The caller must be the
// grain's owner.
func (tx Tx) PublishGrainSite(
	grainID types.GrainID,
	accountID types.AccountID,
	allowScripts bool,
	now time.Time,
) (PublishedSite, error) {
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		return PublishedSite{}, exc.WrapError("PublishGrainSite: grain owner", err)
	}
	if owner != accountID {
		return PublishedSite{}, ErrNotPublishedSiteOwner
	}
	site, err := tx.EnsurePublicID(grainID, "", now)
	if err != nil {
		return PublishedSite{}, err
	}
	if _, err := tx.sqlTx.Exec(
		`UPDATE publishedSites
		SET published = 1, allowScripts = ?, revokedAt = NULL
		WHERE publicId = ?`,
		allowScripts, site.PublicID,
	); err != nil {
		return PublishedSite{}, exc.WrapError("PublishGrainSite: update", err)
	}
	return tx.PublishedSiteForGrainPath(grainID, "")
}

// UnpublishPublishedSite revokes a site: revokedAt is recorded and the row is
// kept for the 30-day purge. Only the owning account's rows are matched;
// unknown ids and rows owned by someone else report ErrNoSuchPublishedSite.
func (tx Tx) UnpublishPublishedSite(
	publicID string,
	accountID types.AccountID,
	now time.Time,
) error {
	res, err := tx.sqlTx.Exec(
		`UPDATE publishedSites
		SET published = 0, revokedAt = ?
		WHERE publicId = ? AND accountId = ?
			AND EXISTS (
				SELECT 1 FROM grains g
				WHERE g.id = publishedSites.grainId
					AND g.ownerId = ? AND g.deletedAt IS NULL
			)`,
		now.Unix(), publicID, accountID, accountID,
	)
	if err != nil {
		return exc.WrapError("UnpublishPublishedSite", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("UnpublishPublishedSite: rows", err)
	}
	if n == 0 {
		return ErrNoSuchPublishedSite
	}
	return nil
}

// PublishedSitesForAccount lists the account's non-revoked sites (published or
// waiting for publication), newest first, with the grain title.
func (tx Tx) PublishedSitesForAccount(accountID types.AccountID) ([]PublishedSite, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+publishedSiteColumns+`, g.title
		FROM publishedSites s
		JOIN grains g ON g.id = s.grainId
		WHERE s.accountId = ? AND s.revokedAt IS NULL AND g.deletedAt IS NULL
		ORDER BY s.createdAt DESC, s.publicId`,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("PublishedSitesForAccount", err)
	}
	defer func() { _ = rows.Close() }()
	var sites []PublishedSite
	for rows.Next() {
		site, err := scanPublishedSite(rows, true)
		if err != nil {
			return nil, exc.WrapError("PublishedSitesForAccount: scan", err)
		}
		sites = append(sites, site)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("PublishedSitesForAccount", err)
	}
	return sites, nil
}

// OwnedGrainsBy lists the account's live grains by title, for the publishing
// page's grain picker.
func (tx Tx) OwnedGrainsBy(accountID types.AccountID) ([]OwnedGrain, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id, title FROM grains
		WHERE ownerId = ? AND deletedAt IS NULL
		ORDER BY title, id`,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("OwnedGrainsBy", err)
	}
	defer func() { _ = rows.Close() }()
	var grains []OwnedGrain
	for rows.Next() {
		var g OwnedGrain
		if err := rows.Scan(&g.ID, &g.Title); err != nil {
			return nil, exc.WrapError("OwnedGrainsBy: scan", err)
		}
		grains = append(grains, g)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("OwnedGrainsBy", err)
	}
	return grains, nil
}

// DeleteRevokedSitesBeforeBatch deletes at most limit revoked sites whose
// revocation is older than cutoff and returns the count (M18-02). R6 keeps a
// revoked row for 30 days. A limit <= 0 deletes nothing.
func (tx Tx) DeleteRevokedSitesBeforeBatch(cutoff time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	res, err := tx.sqlTx.Exec(
		`DELETE FROM publishedSites WHERE rowid IN
			(SELECT rowid FROM publishedSites
			 WHERE revokedAt IS NOT NULL AND revokedAt < ? LIMIT ?)`,
		cutoff.Unix(), limit,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteRevokedSitesBeforeBatch", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteRevokedSitesBeforeBatch: rows", err)
	}
	return n, nil
}

// DeleteRevokedSitesBefore deletes all revoked sites whose revocation is older
// than cutoff in one unbounded statement and returns the count. Kept for
// callers and tests that want one shot; periodic maintenance uses
// DeleteRevokedSitesBeforeBatch instead (M18-02).
func (tx Tx) DeleteRevokedSitesBefore(cutoff time.Time) (int64, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM publishedSites WHERE revokedAt IS NOT NULL AND revokedAt < ?`,
		cutoff.Unix(),
	)
	if err != nil {
		return 0, exc.WrapError("DeleteRevokedSitesBefore", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteRevokedSitesBefore: rows", err)
	}
	return n, nil
}

// ImportPublishedSite inserts a site row from a legacy import. It is
// idempotent: an existing publicId is left untouched.
func (tx Tx) ImportPublishedSite(site PublishedSite) error {
	var revokedAt any
	if site.RevokedAt != nil {
		revokedAt = site.RevokedAt.Unix()
	}
	_, err := tx.sqlTx.Exec(
		`INSERT INTO publishedSites
			(publicId, grainId, accountId, path, createdAt, revokedAt, published, allowScripts)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(publicId) DO NOTHING`,
		site.PublicID, site.GrainID, site.AccountID, site.Path,
		site.CreatedAt.Unix(), revokedAt,
		boolInt(site.Published), boolInt(site.AllowScripts),
	)
	return exc.WrapError("ImportPublishedSite", err)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
