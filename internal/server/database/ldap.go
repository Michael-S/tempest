package database

import (
	"database/sql"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// GroupRoleMapping is one row of groupRoleMap: a directory group name mapped
// to a Tempest role (M17-02). A mapping to admin is pending (not effective)
// until an admin confirms it: ConfirmedAt is nil until then.
type GroupRoleMapping struct {
	Group       string
	Role        types.Role
	ConfirmedAt *time.Time
	ConfirmedBy types.AccountID
}

// GroupRoleMappings lists every mapping sorted by group then role, for the
// admin page and login-time resolution.
func (tx Tx) GroupRoleMappings() ([]GroupRoleMapping, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT "group", role, confirmedAt, confirmedBy FROM groupRoleMap ORDER BY "group", role`)
	if err != nil {
		return nil, exc.WrapError("GroupRoleMappings", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []GroupRoleMapping
	for rows.Next() {
		var (
			m       GroupRoleMapping
			role    string
			at      sql.NullInt64
			byActor sql.NullString
		)
		if err := rows.Scan(&m.Group, &role, &at, &byActor); err != nil {
			return nil, exc.WrapError("GroupRoleMappings", err)
		}
		m.Role = types.Role(role)
		if at.Valid {
			t := time.Unix(at.Int64, 0)
			m.ConfirmedAt = &t
		}
		m.ConfirmedBy = types.AccountID(byActor.String)
		ret = append(ret, m)
	}
	return ret, exc.WrapError("GroupRoleMappings", rows.Err())
}

// AddGroupRoleMapping inserts a (group, role) mapping. An admin mapping starts
// unconfirmed (confirmedAt NULL) and is not effective until ConfirmGroupRoleMapping.
// It returns false when the pair already exists (no change).
func (tx Tx) AddGroupRoleMapping(group string, role types.Role) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`INSERT OR IGNORE INTO groupRoleMap ("group", role) VALUES (?, ?)`,
		group, role,
	)
	if err != nil {
		return false, exc.WrapError("AddGroupRoleMapping", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("AddGroupRoleMapping", err)
	}
	return n > 0, nil
}

// DeleteGroupRoleMapping removes one (group, role) mapping. Removing and
// re-adding an admin mapping therefore requires a fresh confirmation.
func (tx Tx) DeleteGroupRoleMapping(group string, role types.Role) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM groupRoleMap WHERE "group" = ? AND role = ?`,
		group, role,
	)
	if err != nil {
		return false, exc.WrapError("DeleteGroupRoleMapping", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("DeleteGroupRoleMapping", err)
	}
	return n > 0, nil
}

// ConfirmGroupRoleMapping records the one-time admin confirmation for a
// (group, admin) mapping. It returns false when the mapping does not exist
// (or is already confirmed).
func (tx Tx) ConfirmGroupRoleMapping(group string, role types.Role, actor types.AccountID, now time.Time) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE groupRoleMap SET confirmedAt = ?, confirmedBy = ?
		 WHERE "group" = ? AND role = ? AND confirmedAt IS NULL`,
		now.Unix(), nullAccountID(actor), group, role,
	)
	if err != nil {
		return false, exc.WrapError("ConfirmGroupRoleMapping", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("ConfirmGroupRoleMapping", err)
	}
	return n > 0, nil
}

// EffectiveLDAPRole returns the highest role mapped to any of groups. A
// mapping to admin only counts once an admin has confirmed it. The second
// result is false when no mapping matches.
func (tx Tx) EffectiveLDAPRole(groups []string) (types.Role, bool, error) {
	if len(groups) == 0 {
		return "", false, nil
	}
	args := make([]any, 0, len(groups))
	for _, g := range groups {
		args = append(args, g)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(groups)), ",")
	rows, err := tx.sqlTx.Query(
		`SELECT role FROM groupRoleMap
		 WHERE "group" IN (`+placeholders+`)
		   AND (role != 'admin' OR confirmedAt IS NOT NULL)`,
		args...,
	)
	if err != nil {
		return "", false, exc.WrapError("EffectiveLDAPRole", err)
	}
	defer func() { _ = rows.Close() }()
	var best types.Role
	found := false
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return "", false, exc.WrapError("EffectiveLDAPRole", err)
		}
		r := types.Role(raw)
		if !r.IsValid() {
			continue
		}
		if !found || r.Encompasses(best) {
			best, found = r, true
		}
	}
	if err := rows.Err(); err != nil {
		return "", false, exc.WrapError("EffectiveLDAPRole", err)
	}
	return best, found, nil
}

// OtherEnabledAdmins counts enabled admin accounts other than accountID. Zero
// means accountID is the last admin, whom a directory-driven role refresh must
// not demote (M17-02 R6).
func (tx Tx) OtherEnabledAdmins(accountID types.AccountID) (int, error) {
	var n int
	err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM accounts
		 WHERE role = 'admin' AND disabledAt IS NULL AND id != ?`,
		accountID,
	).Scan(&n)
	if err != nil {
		return 0, exc.WrapError("OtherEnabledAdmins", err)
	}
	return n, nil
}
