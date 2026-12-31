package database

import (
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openMigrateTestDB opens an on-disk database with the production DSN, so
// foreign keys are enforced and the pre-migration backup has a file to write.
func openMigrateTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sqlite3")
	sqlDB, err := OpenSQL(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB, path
}

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
}

// TestFreshDatabaseMigratesToLatest checks that a brand-new database ends up
// at the newest version with the complete schema.
func TestFreshDatabaseMigratesToLatest(t *testing.T) {
	db, err := OpenPath(filepath.Join(t.TempDir(), "fresh.sqlite3"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	var version int
	require.NoError(t, tx.sqlTx.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, LatestVersion(), version)

	for _, table := range initialSchemaTables {
		var n int
		require.NoError(t, tx.sqlTx.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
		).Scan(&n))
		assert.Equal(t, 1, n, "table %s is missing", table)
	}
}

// TestExistingDatabaseAdoptedAsV1 checks the upgrade path: a database created
// before versioning existed has the full v1 schema but no schemaVersion rows.
// It must be adopted (not replayed) and its data must survive.
func TestExistingDatabaseAdoptedAsV1(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, Migrate(sqlDB, quietLog()))

	// Simulate a pre-M5-03 database: full schema, no version rows, data in it.
	_, err := sqlDB.Exec(`DELETE FROM schemaVersion`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO settings(name, value, updatedAt) VALUES ('BASE_URL', 'https://old.example', 1)`)
	require.NoError(t, err)

	require.NoError(t, Migrate(sqlDB, quietLog()))

	var version int
	require.NoError(t, sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, LatestVersion(), version)

	var value string
	require.NoError(t, sqlDB.QueryRow(`SELECT value FROM settings WHERE name = 'BASE_URL'`).Scan(&value))
	assert.Equal(t, "https://old.example", value, "adoption must not lose data")
}

// TestMailboxMigrationUpgradesVersion20 covers M17-04's new tables on the
// upgrade path: a database at version 20 is migrated in place by migration 21.
func TestMailboxMigrationUpgradesVersion20(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	// Stop before the mailboxes migration (version 21).
	require.NoError(t, migrateList(sqlDB, quietLog(), migrations[:20]))
	for _, table := range []string{"mailboxes", "mailMessages"} {
		var n int
		require.NoError(t, sqlDB.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
		).Scan(&n))
		assert.Zero(t, n, "%s must not exist before migration 21", table)
	}

	require.NoError(t, Migrate(sqlDB, quietLog()))
	for _, table := range []string{"mailboxes", "mailMessages"} {
		var n int
		require.NoError(t, sqlDB.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
		).Scan(&n))
		assert.Equal(t, 1, n, "%s must be created by migration 21", table)
	}
	var version int
	require.NoError(t, sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, LatestVersion(), version)
}

// TestPendingMigrationAppliedInOrder checks that pending migrations run in
// version order and each records its version.
func TestPendingMigrationAppliedInOrder(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	list := []Migration{
		{Version: 1, Description: "create marker", Up: func(tx *sql.Tx) error {
			_, err := tx.Exec(`CREATE TABLE marker (step INTEGER NOT NULL)`)
			return err
		}},
		{Version: 2, Description: "second", Up: func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO marker(step) VALUES (2)`)
			return err
		}},
		{Version: 3, Description: "third", Up: func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO marker(step) VALUES (3)`)
			return err
		}},
	}
	require.NoError(t, migrateList(sqlDB, quietLog(), list))

	rows, err := sqlDB.Query(`SELECT step FROM marker ORDER BY step`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var got []int
	for rows.Next() {
		var step int
		require.NoError(t, rows.Scan(&step))
		got = append(got, step)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []int{2, 3}, got)

	var versions []int
	rows2, err := sqlDB.Query(`SELECT version FROM schemaVersion ORDER BY version`)
	require.NoError(t, err)
	defer func() { _ = rows2.Close() }()
	for rows2.Next() {
		var v int
		require.NoError(t, rows2.Scan(&v))
		versions = append(versions, v)
	}
	require.NoError(t, rows2.Err())
	assert.Equal(t, []int{1, 2, 3}, versions)

	// The recorded version is the newest one in the list.
	cur, _, err := PendingMigrations(sqlDB)
	require.NoError(t, err)
	assert.Equal(t, 3, cur)
}

// TestMigrationBackfillsRootViewsForExistingGrains covers M17-17 R4: migration
// 25 fills the new per-view columns from each row's sturdyRef, creates the
// owner's root keyring view for a grain that has none (and never grants a
// non-owner access), and is safe to rerun.
func TestMigrationBackfillsRootViewsForExistingGrains(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, migrateList(sqlDB, quietLog(), migrations[:24]))

	_, err := sqlDB.Exec(`INSERT INTO accounts(id, role, profile) VALUES ('a1', 'user', x'00'), ('b1', 'user', x'00')`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO packages(id, manifest, ready) VALUES ('p1', x'00', 1)`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(
		`INSERT INTO grains(id, packageId, title, ownerId) VALUES
		 ('g1', 'p1', 'Grain One', 'a1'),
		 ('g2', 'p1', 'Grain Two', 'a1')`)
	require.NoError(t, err)

	// g1 has an old-shape root entry and an old-shape saved view.
	_, err = sqlDB.Exec(
		`INSERT INTO sturdyRefs(sha256, ownerType, owner, expires, grainId, createdAt)
		 VALUES (x'0102', 'userkeyring', 'a1', 9223372036854775807, 'g1', 111)`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(
		`INSERT INTO keyringEntries(id, accountId, sha256, appPermissions)
		 VALUES ('g1', 'a1', x'0102', '')`)
	require.NoError(t, err)
	viewOID, err := encodeCapnp(newTestObjectID(t, 5))
	require.NoError(t, err)
	_, err = sqlDB.Exec(
		`INSERT INTO sturdyRefs(sha256, ownerType, owner, expires, grainId, objectId, createdAt)
		 VALUES (x'0304', 'userkeyring', 'a1', 9223372036854775807, 'g1', ?, 222)`,
		viewOID)
	require.NoError(t, err)
	_, err = sqlDB.Exec(
		`INSERT INTO keyringEntries(id, accountId, sha256, appPermissions)
		 VALUES ('view1', 'a1', x'0304', 't')`)
	require.NoError(t, err)
	// g2 has no keyring row at all.

	require.NoError(t, Migrate(sqlDB, quietLog()))

	var (
		grainID              sql.NullString
		objectID             []byte
		isRoot               int
		createdAt, updatedAt sql.NullInt64
		title                string
	)
	require.NoError(t, sqlDB.QueryRow(
		`SELECT grainId, objectId, isRoot, createdAt, updatedAt, viewTitle
		 FROM keyringEntries WHERE id = 'g1' AND accountId = 'a1'`,
	).Scan(&grainID, &objectID, &isRoot, &createdAt, &updatedAt, &title))
	assert.Equal(t, "g1", grainID.String)
	assert.Empty(t, objectID, "a root row has a NULL object id")
	assert.Equal(t, 1, isRoot)
	assert.Equal(t, int64(111), createdAt.Int64)
	assert.Equal(t, int64(111), updatedAt.Int64)
	assert.Empty(t, title)

	require.NoError(t, sqlDB.QueryRow(
		`SELECT grainId, objectId, isRoot, createdAt, updatedAt
		 FROM keyringEntries WHERE id = 'view1' AND accountId = 'a1'`,
	).Scan(&grainID, &objectID, &isRoot, &createdAt, &updatedAt))
	assert.Equal(t, "g1", grainID.String)
	assert.Equal(t, viewOID, objectID)
	assert.Equal(t, 0, isRoot)
	assert.Equal(t, int64(222), createdAt.Int64)
	assert.Equal(t, int64(222), updatedAt.Int64)

	require.NoError(t, sqlDB.QueryRow(
		`SELECT grainId, objectId, isRoot, createdAt, updatedAt
		 FROM keyringEntries WHERE id = 'g2' AND accountId = 'a1'`,
	).Scan(&grainID, &objectID, &isRoot, &createdAt, &updatedAt))
	assert.Equal(t, "g2", grainID.String)
	assert.Empty(t, objectID)
	assert.Equal(t, 1, isRoot)
	assert.True(t, createdAt.Valid)
	assert.True(t, updatedAt.Valid)

	var refs int
	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sturdyRefs
		 WHERE ownerType = 'userkeyring' AND owner = 'a1'
		   AND grainId = 'g2' AND objectId IS NULL`,
	).Scan(&refs))
	assert.Equal(t, 1, refs, "the backfilled root entry has its own sturdyRef")

	var otherRows int
	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM keyringEntries WHERE accountId = 'b1'`,
	).Scan(&otherRows))
	assert.Zero(t, otherRows, "backfill must not grant a non-owner access")

	var indexSQL string
	require.NoError(t, sqlDB.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'index'
		   AND name = 'keyringentries_account_grain_object'`,
	).Scan(&indexSQL))
	assert.Contains(t, indexSQL, "accountId, grainId, objectId")

	// The migration is idempotent: a rerun leaves the same three rows.
	require.NoError(t, Migrate(sqlDB, quietLog()))
	tx, err := sqlDB.Begin()
	require.NoError(t, err)
	require.NoError(t, upgradeKeyringViews(tx))
	require.NoError(t, upgradeKeyringViews(tx))
	require.NoError(t, tx.Commit())
	var total int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM keyringEntries`).Scan(&total))
	assert.Equal(t, 3, total)
}

// TestFailingMigrationRollsBack checks that a migration which errors leaves
// its version unrecorded and its own changes rolled back, while earlier
// migrations stay applied.
func TestFailingMigrationRollsBack(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	list := []Migration{
		{Version: 1, Description: "good", Up: func(tx *sql.Tx) error {
			_, err := tx.Exec(`CREATE TABLE good (id INTEGER NOT NULL)`)
			return err
		}},
		{Version: 2, Description: "bad", Up: func(tx *sql.Tx) error {
			if _, err := tx.Exec(`CREATE TABLE bad (id INTEGER NOT NULL)`); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO does_not_exist VALUES (1)`)
			return err
		}},
	}

	err := migrateList(sqlDB, quietLog(), list)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "migration 2 (bad)")

	var version int
	require.NoError(t, sqlDB.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, 1, version)

	var n int
	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'bad'`,
	).Scan(&n))
	assert.Equal(t, 0, n, "the failed migration's table must be rolled back")
	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'good'`,
	).Scan(&n))
	assert.Equal(t, 1, n, "the successful migration must stay applied")
}

// TestNewerDatabaseRefused checks that a database migrated by a newer binary
// is refused instead of being written to.
func TestNewerDatabaseRefused(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, ensureSchemaVersionTable(sqlDB))
	_, err := sqlDB.Exec(
		`INSERT INTO schemaVersion(version, appliedAt, description) VALUES (?, 0, 'from the future')`,
		LatestVersion()+1,
	)
	require.NoError(t, err)

	err = Migrate(sqlDB, quietLog())
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrDatabaseNewer), "error %v does not wrap ErrDatabaseNewer", err)
	assert.Contains(t, err.Error(), "newer than this binary")

	_, _, err = PendingMigrations(sqlDB)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrDatabaseNewer))
}

// TestBackupCreatedBeforeMigration checks R6: a database with pending
// migrations is copied to "<path>.pre-v<N>.bak" before anything is changed.
func TestBackupCreatedBeforeMigration(t *testing.T) {
	sqlDB, path := openMigrateTestDB(t)
	require.NoError(t, Migrate(sqlDB, quietLog()))

	backupPath := path + ".pre-v" + strconv.Itoa(LatestVersion()) + ".bak"
	info, err := os.Stat(backupPath)
	require.NoError(t, err, "expected a pre-migration backup at %s", backupPath)
	assert.NotZero(t, info.Size())

	// The backup is a usable database as it was before the pending migrations:
	// no application tables and no recorded version (the version table itself
	// is created before the backup so the backup is a complete SQLite file).
	backup, err := OpenSQL(backupPath)
	require.NoError(t, err)
	defer func() { _ = backup.Close() }()
	var n int
	require.NoError(t, backup.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'packages'`,
	).Scan(&n))
	assert.Equal(t, 0, n, "the backup must be the database as it was before migrating")
	require.NoError(t, backup.QueryRow(`SELECT COUNT(*) FROM schemaVersion`).Scan(&n))
	assert.Equal(t, 0, n, "the backup must record no version")

	// Nothing pending: no second backup is written.
	require.NoError(t, os.Remove(backupPath))
	require.NoError(t, Migrate(sqlDB, quietLog()))
	_, err = os.Stat(backupPath)
	assert.True(t, os.IsNotExist(err), "an up-to-date database must not be backed up")
}

// TestForeignKeysEnforced checks R8: the production DSN turns on foreign key
// enforcement, references are checked, and ON DELETE CASCADE fires.
func TestForeignKeysEnforced(t *testing.T) {
	db, err := OpenPath(filepath.Join(t.TempDir(), "fk.sqlite3"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	// A grain whose package does not exist is refused.
	_, err = db.sqlDB.Exec(
		`INSERT INTO grains(id, packageId, title, ownerId) VALUES ('g1', 'nopkg', 't', 'noaccount')`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FOREIGN KEY constraint failed")

	// Seed the parents by hand: this test is about constraint enforcement,
	// not about the query helpers.
	_, err = db.sqlDB.Exec(`INSERT INTO accounts(id, role, profile) VALUES ('acc1', 'user', x'00')`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(`INSERT INTO packages(id, manifest, ready) VALUES ('pkg1', x'00', 1)`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(
		`INSERT INTO grains(id, packageId, title, ownerId) VALUES ('g1', 'pkg1', 't', 'acc1')`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(
		`INSERT INTO sturdyRefs(sha256, ownerType, owner, grainId) VALUES (x'01', 'grain', 'g1', 'g1')`)
	require.NoError(t, err)

	// Deleting the grain cascades to the sturdyRef that points at it.
	_, err = db.sqlDB.Exec(`DELETE FROM grains WHERE id = 'g1'`)
	require.NoError(t, err)
	var n int
	require.NoError(t, db.sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sturdyRefs WHERE sha256 = x'01'`,
	).Scan(&n))
	assert.Equal(t, 0, n, "ON DELETE CASCADE did not fire")
}

// TestForeignKeyCascadeAndNoCascade locks the foreign-key invariants the
// database comments (and PermanentlyDeleteGrain's delete order) rely on:
// enforcement is on for every connection, ON DELETE CASCADE fires where the
// schema declares it, and a REFERENCES clause without ON DELETE blocks
// deleting the parent row.
func TestForeignKeyCascadeAndNoCascade(t *testing.T) {
	db, err := OpenPath(filepath.Join(t.TempDir(), "fk-invariants.sqlite3"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	_, err = db.sqlDB.Exec(`INSERT INTO accounts(id, role, profile) VALUES ('acc1', 'user', x'00')`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(`INSERT INTO packages(id, manifest, ready) VALUES ('pkg1', x'00', 1)`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(
		`INSERT INTO grains(id, packageId, title, ownerId) VALUES ('g1', 'pkg1', 't', 'acc1')`)
	require.NoError(t, err)

	// keyringEntries.sha256 -> sturdyRefs(sha256), no ON DELETE clause: a
	// dangling reference is refused on insert.
	_, err = db.sqlDB.Exec(
		`INSERT INTO keyringEntries(id, accountId, sha256, appPermissions) VALUES ('k1', 'acc1', x'99', '')`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FOREIGN KEY constraint failed")

	// Seed a real sturdyRef and a keyring entry that references it.
	_, err = db.sqlDB.Exec(
		`INSERT INTO sturdyRefs(sha256, ownerType, owner, grainId) VALUES (x'01', 'grain', 'g1', 'g1')`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(
		`INSERT INTO keyringEntries(id, accountId, sha256, appPermissions) VALUES ('k1', 'acc1', x'01', '')`)
	require.NoError(t, err)

	// The uncascaded REFERENCES blocks deleting the keyring entry's
	// sturdyRef while the entry exists (why keyringEntries go first).
	_, err = db.sqlDB.Exec(`DELETE FROM sturdyRefs WHERE sha256 = x'01'`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FOREIGN KEY constraint failed")

	_, err = db.sqlDB.Exec(`DELETE FROM keyringEntries WHERE id = 'k1'`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(`DELETE FROM sturdyRefs WHERE sha256 = x'01'`)
	require.NoError(t, err)

	// grants.grainId -> grains(id), no ON DELETE clause: a grant blocks
	// deleting its grain.
	_, err = db.sqlDB.Exec(
		`INSERT INTO sturdyRefs(sha256, ownerType, owner, grainId) VALUES (x'02', 'grain', 'g1', 'g1')`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(
		`INSERT INTO grants(grainId, granteeId, grantorId, appPermissions, createdAt) VALUES ('g1', 'acc1', 'acc1', 't', 1)`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(`DELETE FROM grains WHERE id = 'g1'`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FOREIGN KEY constraint failed")

	// With the grant gone the grain delete succeeds, and sturdyRefs.grainId's
	// ON DELETE CASCADE removes the grain's sturdyRef.
	_, err = db.sqlDB.Exec(`DELETE FROM grants WHERE grainId = 'g1'`)
	require.NoError(t, err)
	_, err = db.sqlDB.Exec(`DELETE FROM grains WHERE id = 'g1'`)
	require.NoError(t, err)
	var n int
	require.NoError(t, db.sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sturdyRefs WHERE sha256 = x'02'`,
	).Scan(&n))
	assert.Equal(t, 0, n, "ON DELETE CASCADE did not fire")
}

// assertMigration27Indexes checks every index named by migration 27 exists in
// sqlite_master on the expected table.
func assertMigration27Indexes(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	want := map[string]string{
		"grains_owner":        "grains",
		"grains_deletedAt":    "grains",
		"activity_grain":      "activity",
		"scheduledJobs_grain": "scheduledJobs",
		"sturdyRefs_grain":    "sturdyRefs",
	}
	for name, table := range want {
		var tbl string
		err := sqlDB.QueryRow(
			`SELECT tbl_name FROM sqlite_master WHERE type = 'index' AND name = ?`, name,
		).Scan(&tbl)
		require.NoError(t, err, "index %s is missing", name)
		assert.Equal(t, table, tbl, "index %s is on the wrong table", name)
	}
}

// TestMigration27AddsIndexesOnFreshDatabase checks that a brand-new database
// lands at version 27 and has all five M18-03 indexes.
func TestMigration27AddsIndexesOnFreshDatabase(t *testing.T) {
	db, err := OpenPath(filepath.Join(t.TempDir(), "fresh-m27.sqlite3"))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	var version int
	require.NoError(t, db.sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, 27, version)
	assert.Equal(t, 27, LatestVersion())

	assertMigration27Indexes(t, db.sqlDB)
}

// TestMigration27UpgradesV26DatabaseAndIsIdempotent checks that a database at
// version 26 gains the indexes when migration 27 applies, that the version is
// recorded once, and that repeated Migrate calls and a rerun of the migration
// body are no-ops.
func TestMigration27UpgradesV26DatabaseAndIsIdempotent(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	// Stop before migration 27.
	require.NoError(t, migrateList(sqlDB, quietLog(), migrations[:26]))

	var version int
	require.NoError(t, sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, 26, version)
	var n int
	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, "grains_owner",
	).Scan(&n))
	assert.Zero(t, n, "grains_owner must not exist before migration 27")

	require.NoError(t, Migrate(sqlDB, quietLog()))
	require.NoError(t, sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, 27, version)
	assertMigration27Indexes(t, sqlDB)

	// A second Migrate sees nothing pending and records nothing new.
	require.NoError(t, Migrate(sqlDB, quietLog()))
	require.NoError(t, sqlDB.QueryRow(
		`SELECT COUNT(*) FROM schemaVersion WHERE version = 27`,
	).Scan(&n))
	assert.Equal(t, 1, n, "migration 27 must be recorded exactly once")

	// Rerunning the migration body directly is also a no-op.
	tx, err := sqlDB.Begin()
	require.NoError(t, err)
	require.NoError(t, upgradeQueryIndexes(tx))
	require.NoError(t, tx.Commit())
	assertMigration27Indexes(t, sqlDB)
}
