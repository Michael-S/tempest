package database

import (
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
)

// ErrAccountHasGrains is returned by DeleteAccount while grains still reference
// the account. The caller must transfer or purge them first: an ownerless
// grain row would otherwise be reachable only by id and never by keyring.
var ErrAccountHasGrains = errors.New("account still owns grains")

// AccountSummary is one account as shown by the admin user list and by the
// account lookup behind share-with-a-person (UserSession.findAccounts). The
// email is the account's verified login email; it is empty when the account
// has no email credential.
type AccountSummary struct {
	ID          types.AccountID
	Role        types.Role
	DisplayName string
	Handle      string
	Email       string
	Disabled    bool
}

// accountSummaries reads every account. Accounts are few (one admin listing
// and the share dialog are the only consumers) and the profile is a capnp
// blob SQL cannot search, so matching and sorting happen in Go.
func (tx Tx) accountSummaries() ([]AccountSummary, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT a.id, a.role, a.profile, a.disabledAt,
			(SELECT c.scopedId FROM credentials c
			 WHERE c.accountId = a.id AND c.type = ? AND c.login = TRUE
			 ORDER BY c.scopedId LIMIT 1)
		 FROM accounts a`,
		types.EmailCredential,
	)
	if err != nil {
		return nil, exc.WrapError("accountSummaries", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []AccountSummary
	for rows.Next() {
		var (
			id, role    string
			profile     []byte
			disabledAt  sql.NullInt64
			email       sql.NullString
			displayName string
			handle      string
		)
		if err := rows.Scan(&id, &role, &profile, &disabledAt, &email); err != nil {
			return nil, exc.WrapError("accountSummaries", err)
		}
		if p, err := decodeCapnp[identity.Profile](profile); err == nil {
			if nameField, err := p.DisplayName(); err == nil {
				displayName, _ = nameField.DefaultText()
			}
			handle, _ = p.PreferredHandle()
		}
		ret = append(ret, AccountSummary{
			ID:          types.AccountID(id),
			Role:        types.Role(role),
			DisplayName: displayName,
			Handle:      handle,
			Email:       email.String,
			Disabled:    disabledAt.Valid,
		})
	}
	return ret, exc.WrapError("accountSummaries", rows.Err())
}

// accountMatchesQuery reports whether s contains q as a case-insensitive
// substring. An empty query matches everything.
func accountMatchesQuery(s, q string) bool {
	return q == "" || strings.Contains(strings.ToLower(s), strings.ToLower(q))
}

// sortAccountSummaries orders accounts by display name, then handle, then id,
// so the admin page and the lookup results are stable across loads.
func sortAccountSummaries(accounts []AccountSummary) {
	sort.SliceStable(accounts, func(i, j int) bool {
		a, b := accounts[i], accounts[j]
		if !strings.EqualFold(a.DisplayName, b.DisplayName) {
			return strings.ToLower(a.DisplayName) < strings.ToLower(b.DisplayName)
		}
		if !strings.EqualFold(a.Handle, b.Handle) {
			return strings.ToLower(a.Handle) < strings.ToLower(b.Handle)
		}
		return a.ID < b.ID
	})
}

// ListAccounts returns one page of accounts whose id, display name, handle or
// email contains query (case-insensitive, empty matches all), plus the total
// number of matches. limit <= 0 means "no limit".
func (tx Tx) ListAccounts(query string, limit, offset int) ([]AccountSummary, int, error) {
	all, err := tx.accountSummaries()
	if err != nil {
		return nil, 0, err
	}
	var matched []AccountSummary
	for _, a := range all {
		if accountMatchesQuery(string(a.ID), query) ||
			accountMatchesQuery(a.DisplayName, query) ||
			accountMatchesQuery(a.Handle, query) ||
			accountMatchesQuery(a.Email, query) {
			matched = append(matched, a)
		}
	}
	sortAccountSummaries(matched)
	total := len(matched)
	if offset > len(matched) {
		offset = len(matched)
	}
	matched = matched[offset:]
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	return matched, total, nil
}

// AccountByID returns one account's summary, or ErrNoSuchAccount.
func (tx Tx) AccountByID(accountID types.AccountID) (AccountSummary, error) {
	all, err := tx.accountSummaries()
	if err != nil {
		return AccountSummary{}, err
	}
	for _, a := range all {
		if a.ID == accountID {
			return a, nil
		}
	}
	return AccountSummary{}, ErrNoSuchAccount
}

// FindAccounts is the lookup behind UserSession.findAccounts: it matches
// query against every account's verified email and preferred handle exactly,
// and - when prefix is true, which callers allow only for role user and above -
// against display name and handle as a case-insensitive prefix. Results are
// capped at limit and sorted for a stable order.
//
// The caller decides how much of each result to expose: the email is always
// returned here so the server can apply the M2-04 privacy rule (admins see it
// for every match; others only for an exact email match).
func (tx Tx) FindAccounts(query string, limit int, prefix bool) ([]AccountSummary, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	all, err := tx.accountSummaries()
	if err != nil {
		return nil, err
	}
	lower := strings.ToLower(query)
	var ret []AccountSummary
	for _, a := range all {
		exact := (a.Email != "" && strings.EqualFold(a.Email, query)) ||
			(a.Handle != "" && strings.EqualFold(a.Handle, query))
		if !exact && !prefix {
			continue
		}
		if !exact {
			if !strings.HasPrefix(strings.ToLower(a.DisplayName), lower) &&
				!strings.HasPrefix(strings.ToLower(a.Handle), lower) {
				continue
			}
		}
		ret = append(ret, a)
	}
	sortAccountSummaries(ret)
	if limit > 0 && len(ret) > limit {
		ret = ret[:limit]
	}
	return ret, nil
}

// SetAccountRole changes an account's role. It returns ErrNoSuchAccount when
// the id is unknown.
func (tx Tx) SetAccountRole(accountID types.AccountID, role types.Role) error {
	res, err := tx.sqlTx.Exec(
		`UPDATE accounts SET role = ? WHERE id = ?`, role, accountID)
	if err != nil {
		return exc.WrapError("SetAccountRole", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetAccountRole", err)
	}
	if n == 0 {
		return ErrNoSuchAccount
	}
	return nil
}

// SetAccountDisabled sets or clears accounts.disabledAt. Disabling does not by
// itself revoke sessions; the caller does that in the same transaction (or the
// account could keep using a live cookie).
func (tx Tx) SetAccountDisabled(accountID types.AccountID, disabled bool, at time.Time) error {
	var value any
	if disabled {
		value = at.Unix()
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE accounts SET disabledAt = ? WHERE id = ?`, value, accountID)
	if err != nil {
		return exc.WrapError("SetAccountDisabled", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetAccountDisabled", err)
	}
	if n == 0 {
		return ErrNoSuchAccount
	}
	return nil
}

// AccountDisabled reports whether the account exists and is disabled.
func (tx Tx) AccountDisabled(accountID types.AccountID) (bool, error) {
	var disabledAt sql.NullInt64
	err := tx.sqlTx.QueryRow(
		`SELECT disabledAt FROM accounts WHERE id = ?`, accountID,
	).Scan(&disabledAt)
	if err == sql.ErrNoRows {
		return false, ErrNoSuchAccount
	}
	return disabledAt.Valid, exc.WrapError("AccountDisabled", err)
}

// GrainsOwnedBy returns the ids of grains owned by account, in id order.
func (tx Tx) GrainsOwnedBy(accountID types.AccountID) ([]types.GrainID, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id FROM grains WHERE ownerId = ? ORDER BY id`, accountID)
	if err != nil {
		return nil, exc.WrapError("GrainsOwnedBy", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []types.GrainID
	for rows.Next() {
		var id types.GrainID
		if err := rows.Scan(&id); err != nil {
			return nil, exc.WrapError("GrainsOwnedBy", err)
		}
		ret = append(ret, id)
	}
	return ret, exc.WrapError("GrainsOwnedBy", rows.Err())
}

// TransferGrains makes to the owner of every grain owned by from. The caller
// is responsible for attaching the grains to to's keyring: ownership alone
// resolves permissions, but the UI lists what the keyring holds.
func (tx Tx) TransferGrains(from, to types.AccountID) (int64, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE grains SET ownerId = ? WHERE ownerId = ?`, to, from)
	if err != nil {
		return 0, exc.WrapError("TransferGrains", err)
	}
	// M6-02: the site row's accountId is the account allowed to manage it, so
	// it follows the grain to the new owner; otherwise the old owner could
	// still publish or unpublish after the transfer.
	if _, err := tx.sqlTx.Exec(
		`UPDATE publishedSites SET accountId = ? WHERE accountId = ?`, to, from); err != nil {
		return 0, exc.WrapError("TransferGrains: publishedSites", err)
	}
	return res.RowsAffected()
}

// AccountSessionIDs lists every session id belonging to account, live or
// revoked. Deleting or disabling an account must mark each of them revoked in
// the in-process validator as well: it caches positives for up to 30 s, so a
// deleted row otherwise keeps authenticating that cookie until the cache
// expires.
func (tx Tx) AccountSessionIDs(accountID types.AccountID) ([]string, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id FROM sessions WHERE accountId = ? ORDER BY id`, accountID)
	if err != nil {
		return nil, exc.WrapError("AccountSessionIDs", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, exc.WrapError("AccountSessionIDs", err)
		}
		ret = append(ret, id)
	}
	return ret, exc.WrapError("AccountSessionIDs", rows.Err())
}

// DeleteAccount removes an account and everything that authenticates as it:
// credentials, sessions, keyring entries and the sturdyRefs behind them. Invite
// rows the account created or redeemed are detached, not deleted: an unused
// invite link must keep working and stay revocable.
//
// The account's grains must already be gone (purged) or transferred; otherwise
// the call fails with ErrAccountHasGrains. Foreign keys are enforced, and
// accounts(id) is referenced without an ON DELETE clause by credentials,
// sessions, keyringEntries, grants, orgMembers, invites, activity,
// ongoingNotifications, publishedSites, settings and auditLog (plus
// grains.ownerId, guarded above). The deletes and NULLs below clear every
// referencing row before the final account delete; without that ordering the
// delete would fail with a FOREIGN KEY constraint error.
//
// M2-04's `grants` table has grantorId/granteeId columns referencing accounts;
// both directions are deleted here. (Deleting a grain deletes its grants in
// PermanentlyDeleteGrain, so an account's grains must still be gone first.)
func (tx Tx) DeleteAccount(accountID types.AccountID) error {
	var grains int
	if err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM grains WHERE ownerId = ?`, accountID,
	).Scan(&grains); err != nil {
		return exc.WrapError("DeleteAccount: counting grains", err)
	}
	if grains > 0 {
		return ErrAccountHasGrains
	}
	stmts := []struct {
		sql  string
		args []any
	}{
		// M5-07: audit rows and setting edits keep no dangling reference to a
		// deleted account (both columns are foreign keys). The rows stay for
		// the audit trail; only the attribution is cleared.
		{`UPDATE auditLog SET actorId = NULL WHERE actorId = ?`, []any{accountID}},
		{`UPDATE settings SET updatedBy = NULL WHERE updatedBy = ?`, []any{accountID}},
		// M17-02: an admin's confirmation of a group-to-admin mapping stays
		// but loses its attribution, like the audit rows above.
		{`UPDATE groupRoleMap SET confirmedBy = NULL WHERE confirmedBy = ?`, []any{accountID}},
		{`UPDATE invites SET createdBy = NULL WHERE createdBy = ?`, []any{accountID}},
		{`UPDATE invites SET usedBy = NULL WHERE usedBy = ?`, []any{accountID}},
		{`DELETE FROM grants WHERE grantorId = ?`, []any{accountID}},
		{`DELETE FROM grants WHERE granteeId = ?`, []any{accountID}},
		// M3-08: drop every membership row for the account (both current and
		// removed markers). The org itself stays.
		{`DELETE FROM orgMembers WHERE accountId = ?`, []any{accountID}},
		// M17-25: organization-admin designations go with the account; the
		// organizations stay (a remaining server admin can re-designate).
		{`DELETE FROM orgAdmins WHERE accountId = ?`, []any{accountID}},
		{`DELETE FROM keyringEntries WHERE accountId = ?`, []any{accountID}},
		// M4-06a: the feed is per recipient, so the account's copies go with
		// it. Activity rows never outlive the account (titles would otherwise
		// linger in the database after the account is gone).
		{`DELETE FROM activity WHERE accountId = ?`, []any{accountID}},
		// M4-06b: ongoing notifications belong to the account that may
		// dismiss them. A row for a deleted account would be undeletable
		// and its caption would linger.
		{`DELETE FROM ongoingNotifications WHERE accountId = ?`, []any{accountID}},
		// M6-02: a published site is managed by the account that owns its
		// grain; TransferGrains moves existing rows to the new owner, so
		// anything left here belongs to a grain that is already gone (and
		// was deleted with it) or a stale row that must not keep the
		// account alive as a foreign key.
		{`DELETE FROM publishedSites WHERE accountId = ?`, []any{accountID}},
		// M6-03a: API tokens are bearer credentials for the account (grain
		// tokens for grains the account created the token on, and
		// account-wide tokens); they must not outlive it. Grain-scoped rows
		// are also removed by PermanentlyDeleteGrain when their grain goes.
		{`DELETE FROM apiTokens WHERE accountId = ?`, []any{accountID}},
		// M17-08: an account's transfers are its own bookkeeping (outgoing
		// token hashes and incoming pulls); they must not keep the account
		// alive as a foreign key. Grain rows go explicitly (cascade might be
		// off in a plain test DSN).
		{`DELETE FROM transferGrains WHERE transferId IN (SELECT id FROM transfers WHERE accountId = ?)`, []any{accountID}},
		{`DELETE FROM transfers WHERE accountId = ?`, []any{accountID}},
		{`DELETE FROM sturdyRefs WHERE ownerType = 'userkeyring' AND owner = ?`, []any{accountID}},
		{`DELETE FROM credentials WHERE accountId = ?`, []any{accountID}},
		{`DELETE FROM sessions WHERE accountId = ?`, []any{accountID}},
	}
	for _, stmt := range stmts {
		if _, err := tx.sqlTx.Exec(stmt.sql, stmt.args...); err != nil {
			return exc.WrapError("DeleteAccount: "+stmt.sql, err)
		}
	}
	res, err := tx.sqlTx.Exec(`DELETE FROM accounts WHERE id = ?`, accountID)
	if err != nil {
		return exc.WrapError("DeleteAccount: accounts", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("DeleteAccount: accounts", err)
	}
	if n == 0 {
		return ErrNoSuchAccount
	}
	return nil
}

// ServerStats is the counter set AdminSession.stats reports. Grains counts
// live and trashed grains; packages counts installed packages (global and
// per-user).
type ServerStats struct {
	Users    int
	Grains   int
	Packages int
}

// ServerStats reads the three table counts in one transaction.
func (tx Tx) ServerStats() (ServerStats, error) {
	var s ServerStats
	for _, q := range []struct {
		sql string
		dst *int
	}{
		{`SELECT count(*) FROM accounts`, &s.Users},
		{`SELECT count(*) FROM grains`, &s.Grains},
		{`SELECT count(*) FROM packages`, &s.Packages},
	} {
		if err := tx.sqlTx.QueryRow(q.sql).Scan(q.dst); err != nil {
			return ServerStats{}, exc.WrapError("ServerStats: "+q.sql, err)
		}
	}
	return s, nil
}

// AuditEntry is one row of the admin audit trail.
type AuditEntry struct {
	ID    int64
	At    time.Time
	Actor types.AccountID // empty for headless actions (CLI, import)
	// OrgID scopes an organization mutation to its organization (M17-25).
	// Empty for actions that are not organization-scoped. It is a plain id,
	// not a foreign key, so the row keeps its history after the org is
	// deleted.
	OrgID  string
	Action string
	Target string
	Detail string
}

// WriteAudit appends one audit row. Callers pass ids and field names only in
// target/detail, never request bodies or secrets.
func (tx Tx) WriteAudit(e AuditEntry) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO auditLog (at, actorId, action, target, detail, orgId)
		VALUES (?, ?, ?, ?, ?, ?)`,
		e.At.Unix(), nullAccountID(e.Actor), e.Action, e.Target, e.Detail, e.OrgID,
	)
	return exc.WrapError("WriteAudit", err)
}

// LatestAuditForAction returns the newest audit row with the given action.
// ok is false when no row has that action yet.
func (tx Tx) LatestAuditForAction(action string) (AuditEntry, bool, error) {
	var (
		id     int64
		at     int64
		actor  sql.NullString
		orgID  string
		target string
		detail string
		found  string
	)
	err := tx.sqlTx.QueryRow(
		`SELECT id, at, actorId, action, target, detail, orgId
		FROM auditLog WHERE action = ? ORDER BY at DESC, id DESC LIMIT 1`,
		action,
	).Scan(&id, &at, &actor, &found, &target, &detail, &orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return AuditEntry{}, false, nil
	}
	if err != nil {
		return AuditEntry{}, false, exc.WrapError("LatestAuditForAction", err)
	}
	return AuditEntry{
		ID:     id,
		At:     time.Unix(at, 0),
		Actor:  types.AccountID(actor.String),
		OrgID:  orgID,
		Action: found,
		Target: target,
		Detail: detail,
	}, true, nil
}

// ListAudit returns the newest limit audit rows.
func (tx Tx) ListAudit(limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := tx.sqlTx.Query(
		`SELECT id, at, actorId, action, target, detail, orgId
		FROM auditLog ORDER BY at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, exc.WrapError("ListAudit", err)
	}
	return scanAuditRows(rows, "ListAudit")
}

// ListAuditForOrgs returns the newest limit audit rows scoped to one of
// orgIDs (M17-25). An org admin's audit view uses it so entries outside their
// organizations never appear.
func (tx Tx) ListAuditForOrgs(orgIDs []string, limit int) ([]AuditEntry, error) {
	if len(orgIDs) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(orgIDs)), ", ")
	args := make([]any, 0, len(orgIDs)+1)
	for _, id := range orgIDs {
		args = append(args, id)
	}
	args = append(args, limit)
	rows, err := tx.sqlTx.Query(
		`SELECT id, at, actorId, action, target, detail, orgId
		FROM auditLog WHERE orgId IN (`+placeholders+`)
		ORDER BY at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, exc.WrapError("ListAuditForOrgs", err)
	}
	return scanAuditRows(rows, "ListAuditForOrgs")
}

func scanAuditRows(rows *sql.Rows, label string) ([]AuditEntry, error) {
	defer func() { _ = rows.Close() }()
	var ret []AuditEntry
	for rows.Next() {
		var (
			id     int64
			at     int64
			actor  sql.NullString
			action string
			target string
			detail string
			orgID  string
		)
		if err := rows.Scan(&id, &at, &actor, &action, &target, &detail, &orgID); err != nil {
			return nil, exc.WrapError(label, err)
		}
		ret = append(ret, AuditEntry{
			ID:     id,
			At:     time.Unix(at, 0),
			Actor:  types.AccountID(actor.String),
			OrgID:  orgID,
			Action: action,
			Target: target,
			Detail: detail,
		})
	}
	return ret, exc.WrapError(label, rows.Err())
}

// DeleteAuditLogBeforeBatch deletes at most limit audit rows recorded strictly
// before cutoff and returns how many went (M18-04). The hourly retention purge
// loops it, one transaction per batch, so a large backlog never holds the
// single writer lock for long. A limit <= 0 deletes nothing.
func (tx Tx) DeleteAuditLogBeforeBatch(cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	res, err := tx.sqlTx.Exec(
		`DELETE FROM auditLog WHERE rowid IN
			(SELECT rowid FROM auditLog WHERE at < ? LIMIT ?)`,
		cutoff.Unix(), limit,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteAuditLogBeforeBatch", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteAuditLogBeforeBatch: rows affected", err)
	}
	return int(n), nil
}
