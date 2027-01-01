package database

import (
	"database/sql"
	"fmt"

	"zenhack.net/go/tempest/internal/common/types"
)

// VacuumInto writes a consistent snapshot of the database at path using
// SQLite's VACUUM INTO.
//
// A whole-server backup (M5-04) must never copy the database file: a live
// SQLite file can be caught mid-write, and the copy is then corrupt. VACUUM
// INTO runs inside SQLite, so the snapshot reflects one consistent moment
// while readers and writers keep going. It needs a destination that does not
// exist yet, and it cannot run inside a transaction.
func VacuumInto(sqlDB *sql.DB, path string) error {
	_, err := sqlDB.Exec(`VACUUM INTO ?`, path)
	return err
}

// IntegrityCheck runs SQLite's PRAGMA integrity_check on sqlDB and returns an
// error describing the corruption when the database is not well formed.
//
// A restore uses it to refuse a damaged archive before the live data directory
// is moved aside (M5-04 R5): finding out after the swap that the archive's
// database is unreadable would leave the server down.
func IntegrityCheck(sqlDB *sql.DB) error {
	var result string
	if err := sqlDB.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("integrity_check: %s", result)
	}
	return nil
}

// OpenExistingSQL wraps an already-open database without applying migrations.
//
// It is for read-only consumers that must not change the file they are looking
// at: the whole-server backup reads its grain and package lists from the
// database snapshot it just took (M5-04). Initialising that snapshot would
// defeat the point of validating it as-is.
func OpenExistingSQL(sqlDB *sql.DB) DB {
	// stats is allocated (with no path: this handle never reports WAL size)
	// so DB.Stats() reports pool numbers for the snapshot without panicking.
	return DB{sqlDB: sqlDB, stats: &dbStats{}}
}

// AllGrainIDs lists every grain row, ordered by id so a backup's progress
// output and archive entry order are stable.
func (tx Tx) AllGrainIDs() ([]types.GrainID, error) {
	rows, err := tx.sqlTx.Query(`SELECT id FROM grains ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var ids []types.GrainID
	for rows.Next() {
		var id types.GrainID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AllPackageIDs lists every package row. A server backup copies the
// apps/<pkgID> directory for each of these; the rest of the row only matters to
// the database, which is snapshotted whole.
func (tx Tx) AllPackageIDs() ([]types.ID[Package], error) {
	rows, err := tx.sqlTx.Query(`SELECT id FROM packages ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var ids []types.ID[Package]
	for rows.Next() {
		var id types.ID[Package]
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
