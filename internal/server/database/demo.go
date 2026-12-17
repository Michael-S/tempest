package database

import (
	"fmt"
)

// Queries used by the demo-mode reset job (M5-07). They live in the database
// package so no SQL leaks into the server code.

// DeleteAllSessions deletes every session row and returns the ids that were
// removed, so the caller can mark them revoked in the in-process validator
// (which otherwise caches a positive answer for up to 30 seconds).
func (tx Tx) DeleteAllSessions() ([]string, error) {
	rows, err := tx.sqlTx.Query(`SELECT id FROM sessions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("DeleteAllSessions: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("DeleteAllSessions: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("DeleteAllSessions: %w", err)
	}
	_ = rows.Close()
	if _, err := tx.sqlTx.Exec(`DELETE FROM sessions`); err != nil {
		return nil, fmt.Errorf("DeleteAllSessions: %w", err)
	}
	return ids, nil
}

// DeleteAllActivity deletes every activity feed row and returns the count.
func (tx Tx) DeleteAllActivity() (int64, error) {
	res, err := tx.sqlTx.Exec(`DELETE FROM activity`)
	if err != nil {
		return 0, fmt.Errorf("DeleteAllActivity: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("DeleteAllActivity: %w", err)
	}
	return n, nil
}

// DeleteAllInvites deletes every invite row and returns the count.
func (tx Tx) DeleteAllInvites() (int64, error) {
	res, err := tx.sqlTx.Exec(`DELETE FROM invites`)
	if err != nil {
		return 0, fmt.Errorf("DeleteAllInvites: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("DeleteAllInvites: %w", err)
	}
	return n, nil
}

// MakeAllPackagesGlobal clears packages.ownerAccountId for every package. A
// demo reset deletes user accounts while keeping packages (M5-07 R2); a
// package owned by a deleted account would otherwise violate the
// ownerAccountId foreign key, so its ownership is widened to global.
func (tx Tx) MakeAllPackagesGlobal() error {
	if _, err := tx.sqlTx.Exec(`UPDATE packages SET ownerAccountId = NULL`); err != nil {
		return fmt.Errorf("MakeAllPackagesGlobal: %w", err)
	}
	return nil
}
