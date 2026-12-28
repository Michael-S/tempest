package database

import (
	"errors"
	"fmt"
	"strings"

	"zenhack.net/go/tempest/internal/common/types"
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
			_ = rows.Close()
			return err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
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

// ImportCounts are the row counts an import writes, read back inside the
// import transaction so the verification pass can compare them with the
// counts derived from the snapshot (M7-05b R1). A silent drop shows up as a
// mismatch here.
type ImportCounts struct {
	Accounts        int
	Admins          int
	Users           int
	Visitors        int
	Credentials     int
	CredentialTypes map[types.CredentialType]int
	Packages        int
	Grains          int
	Grants          int
	Invites         int
	APITokens       int
	Orgs            int
	OrgAdmins       int
	PublishedSites  int
}

// ImportCounts counts the rows the legacy importer writes in the tables it
// fills. It runs on the caller's transaction, so it sees rows that are not
// committed yet.
func (tx Tx) ImportCounts() (ImportCounts, error) {
	var c ImportCounts
	c.CredentialTypes = make(map[types.CredentialType]int)

	rows, err := tx.sqlTx.Query(`SELECT role, COUNT(*) FROM accounts GROUP BY role`)
	if err != nil {
		return c, err
	}
	for rows.Next() {
		var role string
		var n int
		if err := rows.Scan(&role, &n); err != nil {
			_ = rows.Close()
			return c, err
		}
		c.Accounts += n
		switch types.Role(role) {
		case types.RoleAdmin:
			c.Admins += n
		case types.RoleUser:
			c.Users += n
		default:
			c.Visitors += n
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return c, err
	}
	_ = rows.Close()

	rows, err = tx.sqlTx.Query(`SELECT type, COUNT(*) FROM credentials GROUP BY type`)
	if err != nil {
		return c, err
	}
	for rows.Next() {
		var credType string
		var n int
		if err := rows.Scan(&credType, &n); err != nil {
			_ = rows.Close()
			return c, err
		}
		c.Credentials += n
		c.CredentialTypes[types.CredentialType(credType)] += n
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return c, err
	}
	_ = rows.Close()

	for _, tc := range []struct {
		table string
		dst   *int
	}{
		{"packages", &c.Packages},
		{"grains", &c.Grains},
		{"grants", &c.Grants},
		{"invites", &c.Invites},
		{"apiTokens", &c.APITokens},
		{"orgs", &c.Orgs},
		{"orgAdmins", &c.OrgAdmins},
		{"publishedSites", &c.PublishedSites},
	} {
		if err := tx.sqlTx.QueryRow(`SELECT COUNT(*) FROM "` + tc.table + `"`).Scan(tc.dst); err != nil {
			return c, err
		}
	}
	return c, nil
}
