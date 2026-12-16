package database

import (
	"errors"
	"fmt"
	"strings"
)

// ErrDatabaseNotEmpty is returned by Tx.CheckImportTargetEmpty when the target
// database already holds rows in any table other than schemaVersion. The
// legacy Sandstorm importer refuses such a target (M7-05a R4) rather than
// merging into live data.
var ErrDatabaseNotEmpty = errors.New("database is not empty")

// CheckImportTargetEmpty returns ErrDatabaseNotEmpty when any table other than
// the schema-version bookkeeping table contains a row. A database that has
// only been created and migrated is empty for import purposes.
func (tx Tx) CheckImportTargetEmpty() error {
	rows, err := tx.sqlTx.Query(
		`SELECT name FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'schemaVersion'`,
	)
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, name := range names {
		var exists int
		// Table names come from sqlite_master rather than user input; quote
		// them defensively anyway.
		query := fmt.Sprintf(
			`SELECT EXISTS(SELECT 1 FROM "%s")`,
			strings.ReplaceAll(name, `"`, `""`),
		)
		if err := tx.sqlTx.QueryRow(query).Scan(&exists); err != nil {
			return err
		}
		if exists != 0 {
			return fmt.Errorf("%w (table %s has rows)", ErrDatabaseNotEmpty, name)
		}
	}
	return nil
}
