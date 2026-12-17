package database

// This file contains SQL query wrappers for queries_accounts.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"database/sql"
	"errors"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
	"zenhack.net/go/util/exn"
)

type NewAccount struct {
	ID      types.AccountID
	Role    types.Role
	Profile identity.Profile
}

type NewCredential struct {
	AccountID  types.AccountID
	Login      bool
	Credential types.Credential
}

func (tx Tx) AddAccount(a NewAccount) error {
	profile, err := encodeCapnp(a.Profile)
	if err != nil {
		return err
	}
	_, err = tx.sqlTx.Exec(
		`INSERT INTO accounts
			( id
			, role
			, profile
			)
			VALUES (?, ?, ?)`,
		a.ID,
		a.Role,
		profile,
	)
	return err
}

func (tx Tx) AddCredential(c NewCredential) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO credentials
			( accountId
			, login
			, type
			, scopedId
			)
			VALUES (?, ?, ?, ?)`,
		c.AccountID,
		c.Login,
		c.Credential.Type,
		c.Credential.ScopedID,
	)
	return err
}

// AddAnonymousAccount creates a visitor account for a guest identity (M2-05)
// with the given profile, plus its anonymous credential marked login = false.
// The credential exists so the session and any redeemed grants have an account
// to hang off; it must never authenticate a login. The caller supplies the id
// because the display name ("Anonymous <suffix>") is derived from it.
func (tx Tx) AddAnonymousAccount(
	id types.AccountID,
	profile identity.Profile,
	cred types.Credential,
) error {
	if err := tx.AddAccount(NewAccount{
		ID:      id,
		Role:    types.RoleVisitor,
		Profile: profile,
	}); err != nil {
		return err
	}
	return tx.AddCredential(NewCredential{
		AccountID:  id,
		Login:      false,
		Credential: cred,
	})
}

// AccountProfile returns the stored profile of an account, or
// ErrNoSuchAccount if the id is unknown.
func (tx Tx) AccountProfile(accountID types.AccountID) (identity.Profile, error) {
	var (
		buf []byte
	)
	row := tx.sqlTx.QueryRow("SELECT profile FROM accounts WHERE id = ?", accountID)
	err := row.Scan(&buf)
	if errors.Is(err, sql.ErrNoRows) {
		return identity.Profile{}, ErrNoSuchAccount
	}
	if err != nil {
		return identity.Profile{}, err
	}
	return decodeCapnp[identity.Profile](buf)
}

// SetAccountProfile replaces the stored profile of an account. It returns
// ErrNoSuchAccount if the account does not exist, so a caller cannot create
// half an account by writing a profile.
func (tx Tx) SetAccountProfile(accountID types.AccountID, profile identity.Profile) error {
	buf, err := encodeCapnp(profile)
	if err != nil {
		return err
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE accounts SET profile = ? WHERE id = ?`,
		buf,
		accountID,
	)
	if err != nil {
		return exc.WrapError("SetAccountProfile", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetAccountProfile", err)
	}
	if n == 0 {
		return ErrNoSuchAccount
	}
	return nil
}

// AccountExists reports whether an account with the given id exists. It is
// used by read paths that must not create an account as a side effect (e.g.
// serving a public avatar URL).
func (tx Tx) AccountExists(accountID types.AccountID) (bool, error) {
	var one int
	err := tx.sqlTx.QueryRow(
		`SELECT 1 FROM accounts WHERE id = ?`, accountID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, exc.WrapError("AccountExists", err)
}

// CredentialAccount returns the account ID associated with the credential.
// If there is no existing account, one is created with the visitor role.
func (tx Tx) CredentialAccount(cred types.Credential) (types.AccountID, error) {
	accountID, err := exn.Try(func(throw exn.Thrower) types.AccountID {
		row := tx.sqlTx.QueryRow(
			`SELECT accountId FROM credentials WHERE type = ? AND scopedId = ?`,
			cred.Type, cred.ScopedID,
		)
		var accountID types.AccountID
		err := row.Scan(&accountID)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
			// No account; create one and link it to the credential:
			accountID = types.AccountID(tokenutil.Gen128Base64())
			throw(tx.AddAccount(NewAccount{
				ID:   accountID,
				Role: types.RoleVisitor,
			}))
			throw(tx.AddCredential(NewCredential{
				AccountID:  accountID,
				Login:      true,
				Credential: cred,
			}))
		}
		throw(err)
		return accountID
	})
	err = exc.WrapError("CredentialAccount", err)
	return accountID, err
}

// CredentialAccountID returns the account linked to cred, or "" if no account
// has that credential. Unlike CredentialAccount it never creates an account;
// it is for read-only authorization checks such as downloading a grain
// backup.
func (tx Tx) CredentialAccountID(cred types.Credential) (types.AccountID, error) {
	var accountID types.AccountID
	err := tx.sqlTx.QueryRow(
		`SELECT accountId FROM credentials WHERE type = ? AND scopedId = ?`,
		cred.Type,
		cred.ScopedID,
	).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return accountID, exc.WrapError("CredentialAccountID", err)
}

// AccountIDsForEmail returns the accounts that can log in with addr. A
// credential row of type "email" with login = TRUE exists only after control
// of the address was proven (the magic-link handler) or for imported legacy
// accounts whose email identity Sandstorm had verified.
//
// credentials is keyed by (type, scopedId), so today at most one account can
// hold an email credential for a given address. The slice keeps the callers'
// "refuse to pick one" rule explicit: a later step that also matches emails
// from profile data must not silently choose an account.
func (tx Tx) AccountIDsForEmail(addr string) ([]types.AccountID, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT accountId FROM credentials
		WHERE type = ? AND scopedId = ? AND login = TRUE
		ORDER BY accountId`,
		types.EmailCredential,
		addr,
	)
	if err != nil {
		return nil, exc.WrapError("AccountIDsForEmail", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []types.AccountID
	for rows.Next() {
		var accountID types.AccountID
		if err := rows.Scan(&accountID); err != nil {
			return nil, exc.WrapError("AccountIDsForEmail", err)
		}
		ret = append(ret, accountID)
	}
	return ret, exc.WrapError("AccountIDsForEmail", rows.Err())
}

// LoginCredentials returns the account's login credentials, ordered by type
// and scoped id. Non-login credentials are excluded: a backup records the
// credentials that identify a person, not capabilities shared by several
// users.
func (tx Tx) LoginCredentials(accountID types.AccountID) ([]types.Credential, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT type, scopedId
		FROM credentials
		WHERE accountId = ? AND login
		ORDER BY type, scopedId`,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("LoginCredentials", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []types.Credential
	for rows.Next() {
		var cred types.Credential
		if err := rows.Scan(&cred.Type, &cred.ScopedID); err != nil {
			return nil, exc.WrapError("LoginCredentials", err)
		}
		ret = append(ret, cred)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("LoginCredentials", err)
	}
	return ret, nil
}

// CredentialRole gets the role corresponding to the credential. Returns RoleVisitor for unknown
// credentials.
func (tx Tx) CredentialRole(cred types.Credential) (role types.Role, err error) {
	row := tx.sqlTx.QueryRow(`
		SELECT role
		FROM accounts, credentials
		WHERE
			accounts.id = credentials.accountId
			AND credentials.type = ?
			AND credentials.scopedId = ?`,
		cred.Type,
		cred.ScopedID)
	err = row.Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return types.RoleVisitor, nil
	}
	return role, exc.WrapError("CredentialRole", err)
}

// ErrNoSuchAccount is returned when a query names an account id that has no
// row.
var ErrNoSuchAccount = errors.New("no such account")

// AccountRole returns the account's current role, or ErrNoSuchAccount.
func (tx Tx) AccountRole(accountID types.AccountID) (types.Role, error) {
	var role types.Role
	err := tx.sqlTx.QueryRow(
		`SELECT role FROM accounts WHERE id = ?`, accountID,
	).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoSuchAccount
	}
	return role, exc.WrapError("AccountRole", err)
}

// FirstAdminAccountID returns the id of one admin account, in id order. It is
// how a headless invite or a legacy import finds an account to attribute work
// to; ok is false when the server has no admin yet.
func (tx Tx) FirstAdminAccountID() (id types.AccountID, ok bool, err error) {
	err = tx.sqlTx.QueryRow(
		`SELECT id FROM accounts WHERE role = ? ORDER BY id LIMIT 1`,
		types.RoleAdmin,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, true, exc.WrapError("FirstAdminAccountID", err)
}

// nullAccountID converts the empty account id to SQL NULL, the "unknown"
// convention in columns like invites.createdBy.
func nullAccountID(id types.AccountID) any {
	if id == "" {
		return nil
	}
	return string(id)
}

// unixOrNull stores a zero time as SQL NULL.
func unixOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// AccountWantsEmailNotifications reports the account's email opt-out flag. A
// NULL column means yes: imported accounts and rows written before the column
// existed have no stored preference.
func (tx Tx) AccountWantsEmailNotifications(accountID types.AccountID) (bool, error) {
	var v sql.NullInt64
	err := tx.sqlTx.QueryRow(
		`SELECT emailNotifications FROM accounts WHERE id = ?`, accountID,
	).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNoSuchAccount
	}
	if err != nil {
		return false, exc.WrapError("AccountWantsEmailNotifications", err)
	}
	return !v.Valid || v.Int64 != 0, nil
}

// SetAccountEmailNotifications writes the account's email opt-out flag.
func (tx Tx) SetAccountEmailNotifications(accountID types.AccountID, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE accounts SET emailNotifications = ? WHERE id = ?`, v, accountID,
	)
	if err != nil {
		return exc.WrapError("SetAccountEmailNotifications", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetAccountEmailNotifications: rows affected", err)
	}
	if n == 0 {
		return ErrNoSuchAccount
	}
	return nil
}
