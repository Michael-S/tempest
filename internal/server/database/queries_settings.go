package database

// This file contains SQL query wrappers for queries_settings.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"database/sql"
	"errors"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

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
	defer func() { _ = rows.Close() }()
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
	tx, err := db.BeginWrite()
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
