package database

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
	"os"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
)

// Migration is one step in the database's schema history.
//
// Migrations are append-only: a version is persisted in every user database,
// so never renumber one, never reuse a version, and never edit a migration
// after it has shipped. Add a new one instead.
//
// Up receives an open transaction. If it returns an error the transaction is
// rolled back and the version is not recorded, so a failed migration leaves
// the database exactly as it was.
type Migration struct {
	Version     int
	Description string
	Up          func(*sql.Tx) error
}

// migrations is the ordered list of schema migrations. The last entry is the
// newest schema this binary understands.
var migrations = []Migration{
	{Version: 1, Description: "initial schema", Up: upgradeInitialSchema},

	// Columns added in place by the pre-M5-03 helper (addColumnIfMissing).
	// Each is guarded with PRAGMA table_info, because an adopted database
	// (one created before versioning existed) may already have the column
	// while its recorded version lags behind.
	{Version: 2, Description: "packages.appId", Up: addColumn("packages", "appId", "VARCHAR")},
	{Version: 3, Description: "packages.appVersion", Up: addColumn("packages", "appVersion", "INTEGER")},
	{Version: 4, Description: "packages.minUpgradableAppVersion", Up: addColumn("packages", "minUpgradableAppVersion", "INTEGER")},
	{Version: 5, Description: "packages.ownerAccountId", Up: addColumn("packages", "ownerAccountId", "VARCHAR REFERENCES accounts(id)")},
	{Version: 6, Description: "packages.installTime", Up: addColumn("packages", "installTime", "INTEGER")},
	{Version: 7, Description: "accounts.disabledAt", Up: addColumn("accounts", "disabledAt", "INTEGER")},
	{Version: 8, Description: "accounts.emailNotifications", Up: addColumn("accounts", "emailNotifications", "INTEGER DEFAULT 1")},
	{Version: 9, Description: "grains.deletedAt", Up: addColumn("grains", "deletedAt", "INTEGER")},
	{Version: 10, Description: "sturdyRefs.createdAt", Up: addColumn("sturdyRefs", "createdAt", "INTEGER")},
	{Version: 11, Description: "sturdyRefs.label", Up: addColumn("sturdyRefs", "label", "TEXT")},
	{Version: 12, Description: "sturdyRefs.token", Up: addColumn("sturdyRefs", "token", "BLOB")},
	{Version: 13, Description: "sessions.csrfToken", Up: addColumn("sessions", "csrfToken", "TEXT NOT NULL DEFAULT ''")},
	{Version: 14, Description: "activity.actorId", Up: addColumn("activity", "actorId", "VARCHAR")},
	{Version: 15, Description: "activity.mentioned", Up: addColumn("activity", "mentioned", "INTEGER NOT NULL DEFAULT 0")},
	{Version: 16, Description: "publishedSites", Up: upgradePublishedSites},
	{Version: 17, Description: "apiTokens", Up: upgradeAPITokens},
	{Version: 18, Description: "grains.memoryMax/cpuMax", Up: upgradeGrainLimits},
	{Version: 19, Description: "grains.diskQuota/diskUsed/diskOverQuota/projectId", Up: upgradeGrainDiskQuota},
	{Version: 20, Description: "groupRoleMap", Up: upgradeGroupRoleMap},
	{Version: 21, Description: "mailboxes", Up: upgradeMailboxes},
	{Version: 22, Description: "transfers", Up: upgradeTransfers},
	{Version: 23, Description: "grains.standbyTimeout/standbyDisabled", Up: upgradeGrainStandby},
	{Version: 24, Description: "sturdyRefs.attenuatedPermissions", Up: upgradeSturdyRefPermissions},
	{Version: 25, Description: "keyringEntries per-view columns and root backfill", Up: upgradeKeyringViews},
	{Version: 26, Description: "orgAdmins and auditLog.orgId", Up: upgradeOrgAdmins},
	{Version: 27, Description: "indexes for owner, trash, grain deletion and admin grain queries", Up: upgradeQueryIndexes},
}

// upgradeQueryIndexes adds the indexes that back the owner, trash-purge,
// grain-deletion and admin grain queries (M18-03):
//
//   - grains_owner(ownerId, id): GrainsOwnedBy selects a user's grains ordered
//     by id, TransferGrains updates by ownerId, and DeleteAccount counts by
//     ownerId; the (ownerId, id) key serves all three without a temp B-tree.
//   - grains_deletedAt(deletedAt) WHERE deletedAt IS NOT NULL: GrainsTrashedBefore
//     scans for trashed grains older than a cutoff; the partial predicate keeps
//     live grains out of the index.
//   - activity_grain(grainId): PermanentlyDeleteGrain deletes a grain's feed.
//   - scheduledJobs_grain(grainId): PermanentlyDeleteGrain deletes a grain's
//     scheduled jobs.
//   - sturdyRefs_grain(grainId): PermanentlyDeleteGrain and keyring lookups
//     filter sturdyRefs by grainId; the partial sturdyrefs_grain_object index
//     requires an ownerType/objectId predicate these statements lack.
//
// CREATE INDEX IF NOT EXISTS makes a rerun on an already-indexed database a
// no-op; the migration runs inside the normal migration transaction.
func upgradeQueryIndexes(tx *sql.Tx) error {
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS grains_owner ON grains(ownerId, id)`,
		`CREATE INDEX IF NOT EXISTS grains_deletedAt ON grains(deletedAt) WHERE deletedAt IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS activity_grain ON activity(grainId)`,
		`CREATE INDEX IF NOT EXISTS scheduledJobs_grain ON scheduledJobs(grainId)`,
		`CREATE INDEX IF NOT EXISTS sturdyRefs_grain ON sturdyRefs(grainId)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// upgradeOrgAdmins adds organization-scoped administration (M17-25): the
// orgAdmins table designates accounts that may administer one organization
// without gaining server-admin powers, and auditLog.orgId records which
// organization an admin mutation belongs to so an org admin's audit view can
// be filtered to their own organizations.
func upgradeOrgAdmins(tx *sql.Tx) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS orgAdmins (
			orgId TEXT NOT NULL REFERENCES orgs(id),
			accountId TEXT NOT NULL REFERENCES accounts(id),
			createdAt INTEGER NOT NULL,
			PRIMARY KEY (orgId, accountId)
		)`,
		`CREATE INDEX IF NOT EXISTS orgAdmins_account ON orgAdmins(accountId)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	if err := addColumnIfMissing(tx, "auditLog", "orgId", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	_, err := tx.Exec(`CREATE INDEX IF NOT EXISTS auditLog_org ON auditLog(orgId)`)
	return err
}

// upgradeKeyringViews makes each keyring entry a first-class view row (M17-17):
// it adds the view's grain id, object id, title, root flag and created/updated
// timestamps to keyringEntries, backfills them from the sturdyRefs rows they
// already point at, creates a root entry for any grain whose owner has none,
// and adds the partial unique index that keeps AttachGrain/AddView idempotent
// per (account, grain, object).
//
// The migration is idempotent: column guards, COALESCE updates and the
// "missing only" backfill insert make a rerun safe.
func upgradeKeyringViews(tx *sql.Tx) error {
	for _, col := range []struct{ name, decl string }{
		{"grainId", "VARCHAR(22)"},
		{"objectId", "BLOB"},
		{"viewTitle", "TEXT"},
		{"isRoot", "INTEGER NOT NULL DEFAULT 0"},
		{"createdAt", "INTEGER"},
		{"updatedAt", "INTEGER"},
	} {
		if err := addColumnIfMissing(tx, "keyringEntries", col.name, col.decl); err != nil {
			return err
		}
	}

	// Backfill every existing entry from the sturdyRef it references. The
	// sturdyRef is authoritative for grainId/objectId and for the root marker
	// (a NULL objectId is the grain's root UiView); the timestamps fall back
	// to the sturdyRef's createdAt or the migration time when unknown.
	now := time.Now().Unix()
	if _, err := tx.Exec(
		`UPDATE keyringEntries SET
			grainId = COALESCE(grainId, (
				SELECT sturdyRefs.grainId FROM sturdyRefs
				WHERE sturdyRefs.sha256 = keyringEntries.sha256
			)),
			objectId = COALESCE(objectId, (
				SELECT sturdyRefs.objectId FROM sturdyRefs
				WHERE sturdyRefs.sha256 = keyringEntries.sha256
			)),
			isRoot = CASE WHEN (
				SELECT sturdyRefs.objectId FROM sturdyRefs
				WHERE sturdyRefs.sha256 = keyringEntries.sha256
			) IS NULL THEN 1 ELSE 0 END,
			createdAt = COALESCE(createdAt, (
				SELECT sturdyRefs.createdAt FROM sturdyRefs
				WHERE sturdyRefs.sha256 = keyringEntries.sha256
			), ?),
			updatedAt = COALESCE(updatedAt, (
				SELECT sturdyRefs.createdAt FROM sturdyRefs
				WHERE sturdyRefs.sha256 = keyringEntries.sha256
			), ?),
			viewTitle = COALESCE(viewTitle, '')
		`,
		now, now,
	); err != nil {
		return err
	}

	// A grain whose owner has no root keyring row at all predates the row
	// AddGrain writes, or lost it through manual surgery. Recreate exactly
	// the owner's root entry (never a non-owner's) with a fresh sturdyRef;
	// this grants no one access they did not already have.
	type missingRoot struct {
		grainID types.GrainID
		ownerID types.AccountID
	}
	var missing []missingRoot
	rows, err := tx.Query(
		`SELECT grains.id, grains.ownerId FROM grains
		WHERE NOT EXISTS (
			SELECT 1 FROM keyringEntries
			WHERE keyringEntries.id = grains.id
				AND keyringEntries.accountId = grains.ownerId
		)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var m missingRoot
		if err := rows.Scan(&m.grainID, &m.ownerID); err != nil {
			_ = rows.Close()
			return err
		}
		missing = append(missing, m)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for _, m := range missing {
		token := make([]byte, 32)
		if _, err := rand.Read(token); err != nil {
			return err
		}
		sum := sha256.Sum256(token)
		if _, err := tx.Exec(
			`INSERT INTO sturdyRefs
				(sha256, ownerType, owner, expires, grainId, objectId, createdAt)
			VALUES (?, 'userkeyring', ?, ?, ?, NULL, ?)`,
			sum[:], m.ownerID, int64(math.MaxInt64), m.grainID, now,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO keyringEntries
				(id, accountId, sha256, appPermissions, grainId, objectId,
				 viewTitle, isRoot, createdAt, updatedAt)
			VALUES (?, ?, ?, '', ?, NULL, '', 1, ?, ?)`,
			m.grainID, m.ownerID, sum[:], m.grainID, now, now,
		); err != nil {
			return err
		}
	}

	stmts := []string{
		`CREATE INDEX IF NOT EXISTS keyringentries_account_grain
			ON keyringEntries(accountId, grainId)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS keyringentries_account_grain_object
			ON keyringEntries(accountId, grainId, objectId)
			WHERE grainId IS NOT NULL AND objectId IS NOT NULL`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// upgradeSturdyRefPermissions adds the permission cap column for cross-grain
// powerbox attachments (M17-13) and rebuilds the partial unique index so a
// target grain's attachment does not collide with the source grain's own saved
// reference for the same object. idempotent: the column guard and DROP INDEX
// IF EXISTS let a rerun (or a fresh database whose base schema is already
// current) succeed.
func upgradeSturdyRefPermissions(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "sturdyRefs", "attenuatedPermissions", "VARCHAR"); err != nil {
		return err
	}
	stmts := []string{
		`DROP INDEX IF EXISTS sturdyrefs_grain_object`,
		`CREATE UNIQUE INDEX IF NOT EXISTS sturdyrefs_grain_object
			 ON sturdyRefs(owner, grainId, objectId)
			 WHERE ownerType = 'grain' AND objectId IS NOT NULL`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// upgradeTransfers creates the server-to-server transfer tables (M17-08).
//
// transfers holds one row per transfer operation. direction is "outgoing"
// (a short-lived bearer token another server may use to list and pull the
// caller's selected grains) or "incoming" (a pull this server performs from a
// remote source). An outgoing token is stored only as its sha256 hash
// (tokenHash); the plaintext is returned once at creation. An incoming row
// needs the remote bearer token again for its download, so it is stored sealed
// under the session key (tokenSealed), like sturdyRefs.token; a database leak
// alone cannot use it. transferGrains records the selected grains and, for an
// incoming transfer, the per-grain progress/status, reason and the restored
// local grain id.
func upgradeTransfers(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS transfers (
			id TEXT PRIMARY KEY NOT NULL,
			direction TEXT NOT NULL,
			accountId TEXT NOT NULL REFERENCES accounts(id),
			tokenHash BLOB,
			tokenSealed BLOB,
			remoteUrl TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			createdAt INTEGER NOT NULL,
			expiresAt INTEGER NOT NULL,
			completedAt INTEGER,
			cancelledAt INTEGER,
			error TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS transfers_account ON transfers(accountId, createdAt)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS transfers_token_hash
			ON transfers(tokenHash) WHERE tokenHash IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS transferGrains (
			transferId TEXT NOT NULL REFERENCES transfers(id) ON DELETE CASCADE,
			grainId TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			appId TEXT NOT NULL DEFAULT '',
			appVersion INTEGER NOT NULL DEFAULT 0,
			packageId TEXT NOT NULL DEFAULT '',
			size INTEGER NOT NULL DEFAULT 0,
			lastUsed INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			localGrainId TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (transferId, grainId)
		)`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// upgradeMailboxes creates the inbound-mail tables (M17-04).
//
// mailboxes is one row per address history entry: the active row for a grain
// has revokedAt NULL and at most one active row may exist per grain (enforced
// by a partial unique index). Rotating revokes the old row and inserts a new
// one carrying rotatedFrom = old id; revoked rows stay for audit/history.
//
// mailMessages is one row per stored message. The raw RFC 822 message lives on
// disk at the relative path in "path" (under <localstatedir>/sandstorm/mail);
// the row is inserted only after the file exists, so a row never points at a
// missing file. Deleting a mailbox cascades its message rows (and the files
// are removed by the caller after the transaction commits).
func upgradeMailboxes(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS mailboxes (
			id TEXT PRIMARY KEY NOT NULL,
			grainId TEXT NOT NULL REFERENCES grains(id) ON DELETE CASCADE,
			createdAt INTEGER NOT NULL,
			revokedAt INTEGER,
			rotatedFrom TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS mailboxes_grain ON mailboxes(grainId)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS mailboxes_one_active
			ON mailboxes(grainId) WHERE revokedAt IS NULL`,
		`CREATE TABLE IF NOT EXISTS mailMessages (
			id TEXT PRIMARY KEY NOT NULL,
			mailboxId TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			grainId TEXT NOT NULL,
			receivedAt INTEGER NOT NULL,
			size INTEGER NOT NULL,
			path TEXT NOT NULL,
			messageId TEXT,
			sender TEXT,
			subject TEXT,
			readAt INTEGER
		)`,
		`CREATE INDEX IF NOT EXISTS mailMessages_mailbox_received
			ON mailMessages(mailboxId, receivedAt)`,
		`CREATE INDEX IF NOT EXISTS mailMessages_grain ON mailMessages(grainId)`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// upgradeGroupRoleMap creates the LDAP group-to-role mapping table (M17-02).
//
// One row per (group, role) pair; a group may map to several roles and the
// highest matching role wins at login. "group" is a SQL keyword, so it is
// always quoted. confirmedAt/confirmedBy record the admin confirmation a
// mapping to role 'admin' needs before it takes effect (NULL = pending); they
// are cleared by deleting the mapping, so re-adding it requires a new
// confirmation.
func upgradeGroupRoleMap(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS groupRoleMap (
		"group" TEXT NOT NULL,
		role TEXT NOT NULL,
		confirmedAt INTEGER,
		confirmedBy TEXT REFERENCES accounts(id),
		PRIMARY KEY ("group", role)
	)`)
	return err
}

// upgradeGrainDiskQuota adds the per-grain disk quota and measurement columns
// (M6-05b). diskQuota NULL means "use the DISK_QUOTA_BYTES server default";
// diskUsed/diskOverQuota are written by the periodic size check; projectId is
// the filesystem project quota id assigned to the grain's sandbox directory,
// or NULL when project quotas are not in use.
func upgradeGrainDiskQuota(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "grains", "diskQuota", "TEXT"); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "grains", "diskUsed", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := addColumnIfMissing(tx, "grains", "diskOverQuota", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	return addColumnIfMissing(tx, "grains", "projectId", "INTEGER")
}

// upgradeGrainLimits adds the per-grain cgroup override columns (M6-05a).
// NULL means "use the server defaults" (MEMORY_MAX / CPU_MAX settings).
func upgradeGrainLimits(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "grains", "memoryMax", "TEXT"); err != nil {
		return err
	}
	return addColumnIfMissing(tx, "grains", "cpuMax", "TEXT")
}

// upgradeGrainStandby adds the per-grain standby overrides (M17-10).
// standbyTimeout is seconds (NULL = the GRAIN_STANDBY_TIMEOUT default);
// standbyDisabled is 1/0 (NULL = the GRAIN_STANDBY_ENABLED default).
func upgradeGrainStandby(tx *sql.Tx) error {
	if err := addColumnIfMissing(tx, "grains", "standbyTimeout", "INTEGER"); err != nil {
		return err
	}
	return addColumnIfMissing(tx, "grains", "standbyDisabled", "INTEGER")
}

// upgradeAPITokens creates the table behind API tokens (M6-03a).
//
// One row per token, keyed by the raw sha256 of the bearer token (only the
// hash is stored; the plaintext is shown once at creation and never kept).
// grainId NULL means account-wide: the token's permissions column is then an
// empty string because the account's live permissions on the requested grain
// are re-checked at request time (M6-03b). delivery selects the one request
// shape the token accepts, host (<token>.<root>) or bearer (Authorization:
// Bearer), chosen at creation.
func upgradeAPITokens(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS apiTokens (
			tokenHash BLOB PRIMARY KEY NOT NULL,
			accountId TEXT NOT NULL,
			grainId TEXT,
			label TEXT NOT NULL,
			permissions VARCHAR NOT NULL,
			delivery TEXT NOT NULL DEFAULT 'host',
			createdAt INTEGER NOT NULL,
			expiresAt INTEGER,
			lastUsedAt INTEGER,
			revokedAt INTEGER
		)`,
		`CREATE INDEX IF NOT EXISTS apiTokens_account ON apiTokens(accountId)`,
		`CREATE INDEX IF NOT EXISTS apiTokens_grain ON apiTokens(grainId)`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// upgradePublishedSites creates the table behind web publishing (M6-02).
//
// One row per (grain, path): the app's public id allocates an unpublished row
// on its first getPublicId call; the grain's owner publishes or revokes it.
// revokedAt is set on unpublish (the public host 404s immediately) and the row
// is deleted 30 days later by the purge loop.
func upgradePublishedSites(tx *sql.Tx) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS publishedSites (
			publicId VARCHAR(22) PRIMARY KEY NOT NULL,
			grainId VARCHAR(22) NOT NULL REFERENCES grains(id),
			accountId VARCHAR NOT NULL REFERENCES accounts(id),
			path TEXT NOT NULL DEFAULT '',
			createdAt INTEGER NOT NULL,
			revokedAt INTEGER,
			published INTEGER NOT NULL DEFAULT 0,
			allowScripts INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS publishedSites_grain_path
			ON publishedSites(grainId, path)`,
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// LatestVersion is the newest schema version this binary knows about.
func LatestVersion() int {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].Version
}

// Migrate brings sqlDB up to LatestVersion, applying each pending migration in
// order and in its own transaction.
//
// When anything is pending it first takes a backup next to the database file
// ("<path>.pre-v<N>.bak", where N is the version being migrated to). A
// database that is newer than this binary is refused rather than modified.
//
// A database created before versioning existed carries no schemaVersion rows;
// it is adopted as version 1 when its schema already contains everything
// version 1 creates, so its data is kept and only later versions run.
func Migrate(sqlDB *sql.DB, log *slog.Logger) error {
	return migrateList(sqlDB, log, migrations)
}

// PendingMigrations reports the database's current version and the migrations
// that would be applied by Migrate. It does not modify the database.
//
// ErrDatabaseNewer is returned when the recorded version is newer than this
// binary understands.
func PendingMigrations(sqlDB *sql.DB) (current int, pending []Migration, err error) {
	cur, err := currentVersion(sqlDB)
	if err != nil {
		return 0, nil, fmt.Errorf("reading schema version: %w", err)
	}
	latest := LatestVersion()
	if cur > latest {
		return cur, nil, fmt.Errorf("%w (schema version %d, this binary knows %d)", ErrDatabaseNewer, cur, latest)
	}
	for _, m := range migrations {
		if m.Version > cur {
			pending = append(pending, m)
		}
	}
	return cur, pending, nil
}

// ErrDatabaseNewer means the database's schema version is ahead of this
// binary, which usually means an older binary was started against a newer
// database.
var ErrDatabaseNewer = errMigrate("database is newer than this binary")

type errMigrate string

func (e errMigrate) Error() string { return string(e) }

// migrateList applies list to sqlDB. It is separate from Migrate so tests can
// drive a small, deliberately broken migration list.
func migrateList(sqlDB *sql.DB, log *slog.Logger, list []Migration) error {
	if log == nil {
		log = slog.Default()
	}
	latest := 0
	if len(list) > 0 {
		latest = list[len(list)-1].Version
	}

	if err := ensureSchemaVersionTable(sqlDB); err != nil {
		return fmt.Errorf("creating schemaVersion table: %w", err)
	}
	cur, err := currentVersion(sqlDB)
	if err != nil {
		return fmt.Errorf("reading schema version: %w", err)
	}
	if cur > latest {
		return fmt.Errorf("%w (schema version %d, this binary knows %d)", ErrDatabaseNewer, cur, latest)
	}

	if cur == 0 && len(list) > 0 && list[0].Version == 1 {
		adopt, err := canAdoptAsV1(sqlDB)
		if err != nil {
			return fmt.Errorf("inspecting existing schema: %w", err)
		}
		if adopt {
			// A database predating versioning is already at the v1 shape
			// (or newer); record that instead of replaying the DDL, which
			// would be a no-op for existing tables but would still be a
			// misleading version row. Later migrations then bring the
			// recorded version up to date.
			if _, err := sqlDB.Exec(
				`INSERT INTO schemaVersion(version, appliedAt, description) VALUES (?, ?, ?)`,
				1, time.Now().Unix(), list[0].Description,
			); err != nil {
				return fmt.Errorf("adopting existing database: %w", err)
			}
			cur = 1
			log.Info("adopted existing database schema", "version", 1)
		}
	}

	var pending []Migration
	for _, m := range list {
		if m.Version > cur {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return nil
	}

	if err := backupBeforeMigration(sqlDB, log, pending[len(pending)-1].Version); err != nil {
		return err
	}

	for _, m := range pending {
		if err := applyMigration(sqlDB, m); err != nil {
			return err
		}
		log.Info("applied database migration", "version", m.Version, "description", m.Description)
	}
	return nil
}

// applyMigration runs one migration and records its version in the same
// transaction, so an interrupted or failing migration is never half-applied
// and never claims a version it does not have.
func applyMigration(sqlDB *sql.DB, m Migration) error {
	tx, err := sqlDB.Begin()
	if err != nil {
		return fmt.Errorf("migration %d (%s): %w", m.Version, m.Description, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := m.Up(tx); err != nil {
		return fmt.Errorf("migration %d (%s): %w", m.Version, m.Description, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO schemaVersion(version, appliedAt, description) VALUES (?, ?, ?)`,
		m.Version, time.Now().Unix(), m.Description,
	); err != nil {
		return fmt.Errorf("recording migration %d (%s): %w", m.Version, m.Description, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing migration %d (%s): %w", m.Version, m.Description, err)
	}
	return nil
}

// ensureSchemaVersionTable creates the version table. It runs outside the
// migration loop (and outside any transaction), because the current version
// has to be readable before the first migration runs.
func ensureSchemaVersionTable(sqlDB *sql.DB) error {
	_, err := sqlDB.Exec(
		`CREATE TABLE IF NOT EXISTS schemaVersion (
			version INTEGER PRIMARY KEY,
			appliedAt INTEGER NOT NULL,
			description TEXT NOT NULL
		)`)
	return err
}

// currentVersion reads the newest applied version, or 0 when the database has
// no version table yet. It never writes.
func currentVersion(sqlDB *sql.DB) (int, error) {
	ok, err := hasTable(sqlDB, "schemaVersion")
	if err != nil || !ok {
		return 0, err
	}
	var version sql.NullInt64
	if err := sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version); err != nil {
		return 0, err
	}
	if !version.Valid {
		return 0, nil
	}
	return int(version.Int64), nil
}

// hasTable reports whether the database has a table with the given name.
func hasTable(sqlDB *sql.DB, name string) (bool, error) {
	var n int
	err := sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name,
	).Scan(&n)
	return n > 0, err
}

// canAdoptAsV1 reports whether the database already has the complete schema
// that migration 1 creates. Such a database predates versioning and is adopted
// without replaying the DDL. A database missing any of the tables runs
// migration 1, whose CREATE ... IF NOT EXISTS statements are safe on the
// tables it does have and create the ones it lacks.
func canAdoptAsV1(sqlDB *sql.DB) (bool, error) {
	for _, table := range initialSchemaTables {
		ok, err := hasTable(sqlDB, table)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

// backupBeforeMigration copies the database to "<path>.pre-v<target>.bak"
// using VACUUM INTO, which is safe on a live database (a file copy is not).
// In-memory databases have nowhere to put a backup and are skipped.
//
// The backup runs before any migration transaction is opened: VACUUM cannot
// run inside a transaction.
func backupBeforeMigration(sqlDB *sql.DB, log *slog.Logger, target int) error {
	dbPath, err := databaseFilePath(sqlDB)
	if err != nil {
		return fmt.Errorf("locating database file for backup: %w", err)
	}
	if dbPath == "" {
		log.Debug("skipping pre-migration backup for in-memory database")
		return nil
	}
	dest := fmt.Sprintf("%s.pre-v%d.bak", dbPath, target)
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing stale migration backup %q: %w", dest, err)
	}
	if _, err := sqlDB.Exec(`VACUUM INTO ?`, dest); err != nil {
		return fmt.Errorf("backup before migration %d: %w", target, err)
	}
	log.Info("database backed up before migration", "path", dest, "targetVersion", target)
	return nil
}

// databaseFilePath returns the on-disk path of the main database, or "" for an
// in-memory database.
func databaseFilePath(sqlDB *sql.DB) (string, error) {
	rows, err := sqlDB.Query(`PRAGMA database_list`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			seq  int
			name string
			file string
		)
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return "", err
		}
		if name == "main" {
			return file, nil
		}
	}
	return "", rows.Err()
}

// addColumn returns a migration step that adds a column if it is missing. It
// keeps the guard the old addColumnIfMissing helper used: adopted databases
// may already have the column while their recorded version lags behind, and
// SQLite has no "ADD COLUMN IF NOT EXISTS".
func addColumn(table, column, decl string) func(*sql.Tx) error {
	return func(tx *sql.Tx) error {
		return addColumnIfMissing(tx, table, column, decl)
	}
}

// upgradeInitialSchema creates the schema as it stood before versioning
// existed. It is verbatim the statement set InitDB used to run, so a database
// created by an older binary needs nothing beyond the column migrations that
// follow, and a fresh database gets the complete current shape.
func upgradeInitialSchema(tx *sql.Tx) error {
	for _, stmt := range initialSchemaStatements {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// initialSchemaTables lists every table migration 1 creates, in dependency
// order. It is what canAdoptAsV1 checks.
var initialSchemaTables = []string{
	"packages",
	"accounts",
	"credentials",
	"grains",
	"sturdyRefs",
	"keyringEntries",
	"grants",
	"orgs",
	"orgMembers",
	"invites",
	"sessions",
	"auditLog",
	"activity",
	"ongoingNotifications",
	"settings",
	"scheduledJobs",
}

// initialSchemaStatements is the v1 schema, verbatim from the pre-M5-03
// InitDB. Do not edit these: migration 1 has shipped to user databases. Change
// the schema by appending a migration.
//
// Anywhere a capnp value is stored in a column it is a single segment (no
// headers) in packed encoding.
var initialSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS packages (
				-- 128-bit prefix of the sha256 hash of the spk file, hex encoded:
				id VARCHAR(32) PRIMARY KEY NOT NULL,

				-- The app id: the package's signing key, in Sandstorm's
				-- base32 text format (spk.AppID.String()). Packages are
				-- versions of the same app iff their appId matches. Empty
				-- means unknown: rows imported before M1-06 (or whose
				-- Mongo document had no appId) cannot be updated, only
				-- reinstalled.
				--
				-- These five columns are declared nullable to match what
				-- addColumnIfMissing can add to pre-existing databases
				-- (SQLite cannot add a NOT NULL column without a default,
				-- and a default would have to be a lie). M5-03 tightens
				-- the schema once every row has been backfilled.
				appId VARCHAR,

				-- appVersion and minUpgradableAppVersion are copied from
				-- the manifest on install so queries can find the newest
				-- version of an app without decoding every manifest.
				appVersion INTEGER,
				minUpgradableAppVersion INTEGER,

				-- The account that installed the package; NULL means the
				-- package is global (legacy import, or installed before
				-- M1-07).
				ownerAccountId VARCHAR REFERENCES accounts(id),

				-- Unix seconds at which the package was installed. NULL for
				-- imported rows whose snapshot had no timestamp.
				installTime INTEGER,

				-- capnp-encoded package manifest
				manifest BLOB NOT NULL,

				-- Is the package ready to use? The process of installing a package
				-- works like:
				--
				-- 1. Add an entry to this table for the package with ready = false
				-- 2. Move the extracted package to the right location
				-- 3. Set ready to true
				ready BOOLEAN NOT NULL
			)`,
	`CREATE TABLE IF NOT EXISTS accounts (
				id VARCHAR PRIMARY KEY,

				-- Either "visitor", "user", or "admin"
				role VARCHAR NOT NULL,

				-- capnp encoded Profile from identity.capnp
				profile BLOB NOT NULL,

				-- Unix seconds at which an admin disabled the account; NULL
				-- means the account may log in. Disabling revokes the
				-- account's sessions (M3-07b). Nullable to match what
				-- addColumnIfMissing can add to pre-existing databases.
				disabledAt INTEGER,

				-- Whether the account wants email notifications (M4-06b).
				-- 1 means yes; NULL is treated as 1, which covers imported
				-- accounts and rows written before the column existed.
				emailNotifications INTEGER DEFAULT 1
			)`,
	// NOTE: LDAP/SAML/SSO are deferred out of the first release (plan decision
	// 5); credentials.type is generic so a provider can be added later.
	`CREATE TABLE IF NOT EXISTS credentials (
				accountId VARCHAR NOT NULL REFERENCES accounts(id),
				-- Whether this credential is sufficient for logging
				-- in to the account:
				login BOOLEAN NOT NULL,
				-- The type of the credential. Currently always "dev".
				type VARCHAR NOT NULL,
				-- The name of the credential, within the type's naming system.
				-- e.g. for an email authentication system this would just be
				-- the email address.
				scopedId VARCHAR NOT NULL,
				PRIMARY KEY (type, scopedId)
			)`,
	`CREATE TABLE IF NOT EXISTS grains (
				-- random base64 url-encoded:
				id VARCHAR(22) PRIMARY KEY NOT NULL,
				-- id of the package for this grain:
				packageId VARCHAR(32) NOT NULL REFERENCES packages(id),
				-- Human readable title chosen by the grain owner:
				title VARCHAR NOT NULL,
				ownerId VARCHAR NOT NULL REFERENCES accounts(id),
				-- cached results for .getViewInfo() on the grain's main UiView.
				cachedViewInfo BLOB,
				-- Unix seconds at which the grain was moved to the trash;
				-- NULL means the grain is live.
				deletedAt INTEGER
			)`,
	`-- A SturdyRef is a random token that grants access to a live capability.
			 --
			 -- This table stores information necessary to restore a sturdyRef. We
			 -- do not store the token itself; instead, we store a sha256 hash, so
			 -- that a database leak does not reveal the necessary information to
			 -- actually restore a sturdyref; the original token must be presented,
			 -- and it is not derivable from the contents of the database.
			CREATE TABLE IF NOT EXISTS sturdyRefs (
				-- raw sha256 hash of the token.
				sha256 BLOB PRIMARY KEY NOT NULL,

				-- "ownerType" and "owner" determine who is allowed to restore
				-- the sturdyRef, and from where. The meaning of "owner" depends
				-- on the value of "ownerType":
				-- * 'grain': "owner" is a grain ID, and the sturdyRef must be
				--   restored via SandstormApi.restore(), from the grain with
				--   the specified ID. grainId FOO
				-- * 'userkeyring': "owner" is in accounts.id: not restorable
				--   directly; logically each user has a "keyring" of capabilities
				--   reachable via APIs that require them to be logged in, the
				--   entries of which are stored in keyringEntries. Code that
				--   uses the keyring generally just does a join with this table
				--   rather than keeping track of the token.
				-- * 'external-api': "owner" is the empty string, and the sturdyRef
				--   must be restored via ExternalApi.restore().
				ownerType VARCHAR NOT NULL,
				owner VARCHAR NOT NULL,

				-- Unix timestamp after which this entry is invalid.
				expires INTEGER,

				-- If not null, this is a reference hosted by the grain with
				-- id 'grainId'. Otherwise, this is provided by the platform
				-- itself.
				grainId VARCHAR(22) REFERENCES grains(id) ON DELETE CASCADE,

				-- capnp struct describing the object this sturdyRef refers to.
				--
				-- If grainId is not null, then the root object of the message
				-- is the ObjectId returned by AppPersistent.save() (see grain.capnp).
				-- If this is null, then this sturdyRef refers to the root UiView
				-- exported by the grain.
				--
				-- If grainId is null, then this the root object is a struct of type
				-- SystemObjectId, from system.capnp.
				objectId BLOB,

				-- Unix timestamp at which this entry was created. Nullable,
				-- because databases created before this column existed (and
				-- imported rows) have no value for it.
				createdAt INTEGER,

				-- Human-readable description of a grain-saved capability
				-- (SandstormApi.save's label), so the owner UI can list it.
				-- Nullable: only ownerType='grain' rows use it.
				label TEXT,

				-- The bearer token sealed with the session key (session.Store.
				-- SealToken). Only ownerType='grain' rows use it: re-saving the
				-- same object must return the same token, and the sha256 alone
				-- cannot reproduce it. Sealed so a database leak does not yield
				-- a restorable token.
				token BLOB,

				-- The permission cap (t/f string) stored when a powerbox offer
				-- was attached to another grain (M17-13). NULL for ordinary
				-- saved references. Kept in the base schema so a fresh database
				-- matches migration 24's path.
				attenuatedPermissions VARCHAR
				)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS sturdyrefs_grain_object
			 ON sturdyRefs(owner, grainId, objectId)
			 WHERE ownerType = 'grain' AND objectId IS NOT NULL`,
	`-- Entries in users' keyrings -- these hold references to a user's
			 -- capabilities and give them names that can be used in URLs and such.
			 CREATE TABLE IF NOT EXISTS keyringEntries (
				-- base64 url-encoded. If this is a grain's root UiView, we arrange
				-- for this to match. Otherwise we pick something at random.
				id VARCHAR (22) NOT NULL,

				-- The account that owns this capability
				accountId VARCHAR NOT NULL REFERENCES accounts(id),

				-- An entry in sturdyRefs that contains more info about this entry.
				sha256 BLOB UNIQUE NOT NULL REFERENCES sturdyRefs(sha256),

				-- The permissions defined by the app this sturdyref grants on the grain.
				-- This is a logically a PermissionSet from identity.capnp, encoded as a string
				-- of the characters 't' and 'f' indicating boolean values.
				--
				-- NOTE: if the user is the owner of a grain, then they have all
				-- possible permissions, regardless of the value of this field.
				appPermissions VARCHAR NOT NULL,

				UNIQUE (id, accountId)
			)`,
	`CREATE TABLE IF NOT EXISTS grants (
				grainId VARCHAR(22) NOT NULL REFERENCES grains(id),
				granteeId VARCHAR NOT NULL REFERENCES accounts(id),
				grantorId VARCHAR NOT NULL REFERENCES accounts(id),
				appPermissions VARCHAR NOT NULL,
				note VARCHAR NOT NULL DEFAULT '',
				createdAt INTEGER NOT NULL,
				PRIMARY KEY (grainId, granteeId, grantorId)
			)`,
	`CREATE INDEX IF NOT EXISTS grants_grantee ON grants(granteeId)`,
	`CREATE TABLE IF NOT EXISTS orgs (
				id TEXT PRIMARY KEY NOT NULL,
				name TEXT NOT NULL,
				domain TEXT NOT NULL UNIQUE,
				logoPath TEXT,
				splashPath TEXT,
				tosUrl TEXT,
				privacyUrl TEXT,
				disallowOutsideCollaboration INTEGER NOT NULL DEFAULT 0,
				createdAt INTEGER NOT NULL
			)`,
	`CREATE TABLE IF NOT EXISTS orgMembers (
				orgId TEXT NOT NULL REFERENCES orgs(id),
				accountId TEXT NOT NULL REFERENCES accounts(id),
				joinedAt INTEGER NOT NULL,
				removedAt INTEGER,
				PRIMARY KEY (orgId, accountId)
			)`,
	`CREATE INDEX IF NOT EXISTS orgMembers_account ON orgMembers(accountId)`,
	`CREATE TABLE IF NOT EXISTS invites (
			-- raw sha256 hash of the token.
			tokenHash BLOB PRIMARY KEY NOT NULL,

			-- 'visitor' | 'user' | 'admin'
			role TEXT NOT NULL,

			note TEXT NOT NULL DEFAULT '',

			-- Address the invite was emailed to; empty for link-only
			-- invites. Kept for display and legacy parity.
			email TEXT NOT NULL DEFAULT '',

			createdBy TEXT REFERENCES accounts(id),
			createdAt INTEGER NOT NULL,

			-- Unix seconds; NULL means the invite never expires.
			expiresAt INTEGER,

			usedBy TEXT REFERENCES accounts(id),
			usedAt INTEGER
		)`,
	`CREATE TABLE IF NOT EXISTS sessions (
				-- base64url of UserSession.SessionID (see session.IDKey).
				id TEXT PRIMARY KEY NOT NULL,

				accountId TEXT NOT NULL REFERENCES accounts(id),

				-- Unix seconds.
				createdAt INTEGER NOT NULL,
				lastSeenAt INTEGER NOT NULL,

				userAgent TEXT NOT NULL DEFAULT '',
				remoteAddr TEXT NOT NULL DEFAULT '',

				-- NULL while the session is live; set once, by logout or an
				-- explicit revoke. A row with revokedAt set is never valid
				-- again; it only survives for the audit trail and the purge.
				revokedAt INTEGER,

				-- Random per-session token that state-changing HTML forms
				-- must echo back (M3-07b). Stored server-side rather than
				-- in a readable cookie: a grain app on a subdomain could
				-- otherwise overwrite a double-submit cookie for the root
				-- domain. Empty for sessions minted before the column
				-- existed; the token is generated on first use.
				csrfToken TEXT NOT NULL DEFAULT ''
			)`,
	`CREATE INDEX IF NOT EXISTS sessions_account ON sessions(accountId)`,
	`CREATE INDEX IF NOT EXISTS sessions_revokedAt ON sessions(revokedAt)`,
	`CREATE TABLE IF NOT EXISTS auditLog (
				id INTEGER PRIMARY KEY AUTOINCREMENT,

				-- Unix seconds.
				at INTEGER NOT NULL,

				actorId TEXT REFERENCES accounts(id),
				action TEXT NOT NULL,

				-- The id of the thing acted on (account, invite hash,
				-- ...). Never a display value that could be confused
				-- with an id.
				target TEXT NOT NULL DEFAULT '',

				detail TEXT NOT NULL DEFAULT ''
			)`,
	`CREATE INDEX IF NOT EXISTS auditLog_at ON auditLog(at)`,
	`CREATE TABLE IF NOT EXISTS activity (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				-- The grain the event belongs to.
				grainId VARCHAR(22) NOT NULL,
				-- The recipient. One row per recipient.
				accountId VARCHAR NOT NULL REFERENCES accounts(id),
				-- The acting account; NULL when nobody acted.
				actorId VARCHAR,
				path TEXT NOT NULL DEFAULT '',
				threadPath TEXT,
				typeId INTEGER NOT NULL,
				title TEXT NOT NULL,
				body TEXT NOT NULL DEFAULT '',
				mentioned INTEGER NOT NULL DEFAULT 0,
				createdAt INTEGER NOT NULL,
				readAt INTEGER
			)`,
	`CREATE INDEX IF NOT EXISTS activity_account ON activity(accountId, id)`,
	`CREATE INDEX IF NOT EXISTS activity_createdAt ON activity(createdAt)`,
	`CREATE TABLE IF NOT EXISTS ongoingNotifications (
				id TEXT PRIMARY KEY NOT NULL,
				grainId VARCHAR(22) NOT NULL,
				accountId VARCHAR NOT NULL REFERENCES accounts(id),
				caption TEXT NOT NULL,
				createdAt INTEGER NOT NULL
			)`,
	`CREATE INDEX IF NOT EXISTS ongoingNotifications_account ON ongoingNotifications(accountId)`,
	`CREATE TABLE IF NOT EXISTS settings (
				-- The setting name, matching Setting.name in
				-- capnp/settings.capnp (e.g. "BASE_URL").
				name TEXT PRIMARY KEY NOT NULL,

				-- The value as text; bools are "true"/"false" and numbers
				-- are decimal. An empty string is a valid value, so a
				-- missing row (not "") means "not overridden here".
				value TEXT NOT NULL,

				-- Unix seconds of the last write.
				updatedAt INTEGER NOT NULL,

				-- Account that made the last write; NULL for headless
				-- writes (CLI, import) and rows written before admin
				-- attribution existed.
				updatedBy TEXT REFERENCES accounts(id)
			)`,
	`CREATE TABLE IF NOT EXISTS scheduledJobs (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				grainId VARCHAR(22) NOT NULL,
				name TEXT NOT NULL DEFAULT '',
				callbackObjectId BLOB NOT NULL,
				whenNs INTEGER NOT NULL DEFAULT 0,
				slackNs INTEGER NOT NULL DEFAULT 0,
				period TEXT NOT NULL DEFAULT '',
				nextRunNs INTEGER NOT NULL,
				lastRunNs INTEGER,
				failures INTEGER NOT NULL DEFAULT 0
			)`,
	`CREATE INDEX IF NOT EXISTS scheduledJobs_nextRun ON scheduledJobs(nextRunNs)`,
}

// addColumnIfMissing adds column to table if the current schema does not
// already have it. It is idempotent: running it on a database that already
// has the column is a no-op.
//
// This is the guard column migrations use. It is not a migration mechanism on
// its own: migrations are ordered and versioned in migrations above.
func addColumnIfMissing(tx *sql.Tx, table, column, decl string) error {
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var (
			cid          int
			name         string
			typ          string
			notNull      int
			defaultValue sql.NullString
			pk           int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == column {
			found = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + decl)
	return err
}
