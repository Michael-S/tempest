package database

import (
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ErrNoSuchOrg is returned when an organization id or domain is unknown.
var ErrNoSuchOrg = errors.New("no such organization")

// ErrOrgDomainTaken is returned by CreateOrg/UpdateOrg when another
// organization already owns the domain. One domain identifies at most one
// organization (the UNIQUE constraint in schema.go).
var ErrOrgDomainTaken = errors.New("an organization with this domain already exists")

// ErrOrgMemberNotVerified is returned by ReaddOrgMember when the account no
// longer has a verified login email at the organization's domain. Membership
// stays derived from verified email: an org admin cannot manually re-add an
// unverified address.
var ErrOrgMemberNotVerified = errors.New("account has no verified email at this organization's domain")

// Org is one organization (M3-08): a name, exactly one email domain, optional
// branding and terms links, and the "disallow outside collaboration" policy.
//
// Membership is derived from the email domain, not stored here; see
// SyncOrgMembership and OrgForAccount.
type Org struct {
	ID                           string
	Name                         string
	Domain                       string // always lower-case
	LogoPath                     string // relative to config.OrgsDir; "" means none
	SplashPath                   string // relative to config.OrgsDir; "" means none
	TOSURL                       string
	PrivacyURL                   string
	DisallowOutsideCollaboration bool
	CreatedAt                    time.Time
}

// OrgForAccount returns the organization the account is a current member of,
// or a zero Org when it is a member of none. A removed member (removedAt set)
// is not in an organization: membership affects sharing only, so a removed
// member is treated exactly like an outsider. An account can belong to at most
// one org in practice because a domain is unique; if several rows match, the
// lowest org id wins so the answer is stable.
func (tx Tx) OrgForAccount(accountID types.AccountID) (Org, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT o.id, o.name, o.domain, o.logoPath, o.splashPath,
			o.tosUrl, o.privacyUrl, o.disallowOutsideCollaboration, o.createdAt
		FROM orgs o
		JOIN orgMembers m ON m.orgId = o.id
		WHERE m.accountId = ? AND m.removedAt IS NULL
		ORDER BY o.id LIMIT 1`,
		accountID,
	)
	org, err := scanOrg(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Org{}, nil
	}
	return org, err
}

// IsOrgMember reports whether accountID is a current (not removed) member of
// orgID.
func (tx Tx) IsOrgMember(orgID string, accountID types.AccountID) (bool, error) {
	var n int
	err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM orgMembers
		WHERE orgId = ? AND accountId = ? AND removedAt IS NULL`,
		orgID, accountID,
	).Scan(&n)
	if err != nil {
		return false, exc.WrapError("IsOrgMember", err)
	}
	return n > 0, nil
}

// SyncOrgMembership inserts a membership row for every organization whose
// domain exactly matches the domain of email (case-insensitive, no subdomain
// matching), unless a row already exists. An existing row is never touched:
// that is what keeps an admin's removal in place across the user's next login.
// It returns the number of memberships added.
//
// email must be a *verified* address: the caller passes the email credential's
// scoped id, or the verified address a login provider returned.
func (tx Tx) SyncOrgMembership(accountID types.AccountID, email string, now time.Time) (int, error) {
	domain, ok := emailDomain(email)
	if !ok {
		return 0, nil
	}
	res, err := tx.sqlTx.Exec(
		`INSERT INTO orgMembers (orgId, accountId, joinedAt)
		SELECT id, ?, ? FROM orgs WHERE lower(domain) = ?
		ON CONFLICT(orgId, accountId) DO NOTHING`,
		accountID, now.Unix(), domain,
	)
	if err != nil {
		return 0, exc.WrapError("SyncOrgMembership", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("SyncOrgMembership", err)
	}
	return int(n), nil
}

// emailDomain returns the lower-case domain part of addr, requiring a
// non-empty local part and domain. Addresses without exactly one '@' are
// rejected: the domain is the part after the last '@', so "a@b@c.example" does
// not silently join c.example.
func emailDomain(addr string) (string, bool) {
	addr = strings.TrimSpace(addr)
	// Exactly one '@': the domain is what follows it. A malformed double '@'
	// must not match an org.
	if strings.Count(addr, "@") != 1 {
		return "", false
	}
	at := strings.IndexByte(addr, '@')
	if at <= 0 || at == len(addr)-1 {
		return "", false
	}
	return strings.ToLower(addr[at+1:]), true
}

// AccountLoginEmails lists the account's verified login email addresses. Only
// credentials of type "email" with login = true are returned: a dev or OAuth
// credential carries no verified address here, and a non-login credential is
// not an identity.
func (tx Tx) AccountLoginEmails(accountID types.AccountID) ([]string, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT scopedId FROM credentials
		WHERE accountId = ? AND type = ? AND login = TRUE
		ORDER BY scopedId`,
		accountID, types.EmailCredential,
	)
	if err != nil {
		return nil, exc.WrapError("AccountLoginEmails", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []string
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, exc.WrapError("AccountLoginEmails", err)
		}
		ret = append(ret, addr)
	}
	return ret, exc.WrapError("AccountLoginEmails", rows.Err())
}

// BackfillOrgMembership derives membership for every existing account with a
// verified login email. It is the startup pass that covers accounts created
// before an organization existed (including imported ones); accounts that only
// have a provider credential are added on their next login, when the provider
// supplies the verified address. It is idempotent and returns the number of
// memberships added.
func (tx Tx) BackfillOrgMembership(now time.Time) (int, error) {
	type pending struct {
		accountID types.AccountID
		email     string
	}
	var all []pending
	rows, err := tx.sqlTx.Query(
		`SELECT accountId, scopedId FROM credentials
		WHERE type = ? AND login = TRUE
		ORDER BY accountId, scopedId`,
		types.EmailCredential,
	)
	if err != nil {
		return 0, exc.WrapError("BackfillOrgMembership", err)
	}
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.accountID, &p.email); err != nil {
			_ = rows.Close()
			return 0, exc.WrapError("BackfillOrgMembership", err)
		}
		all = append(all, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, exc.WrapError("BackfillOrgMembership", err)
	}
	if err := rows.Close(); err != nil {
		return 0, exc.WrapError("BackfillOrgMembership", err)
	}

	added := 0
	for _, p := range all {
		n, err := tx.SyncOrgMembership(p.accountID, p.email, now)
		if err != nil {
			return added, err
		}
		added += n
	}
	return added, nil
}

// Orgs returns every organization ordered by name (case-insensitive), then id.
func (tx Tx) Orgs() ([]Org, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id, name, domain, logoPath, splashPath, tosUrl, privacyUrl,
			disallowOutsideCollaboration, createdAt
		FROM orgs
		ORDER BY lower(name), id`)
	if err != nil {
		return nil, exc.WrapError("Orgs", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Org
	for rows.Next() {
		org, err := scanOrg(rows)
		if err != nil {
			return nil, err
		}
		ret = append(ret, org)
	}
	return ret, exc.WrapError("Orgs", rows.Err())
}

// OrgByID returns one organization, or ErrNoSuchOrg.
func (tx Tx) OrgByID(id string) (Org, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT id, name, domain, logoPath, splashPath, tosUrl, privacyUrl,
			disallowOutsideCollaboration, createdAt
		FROM orgs WHERE id = ?`, id)
	org, err := scanOrg(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Org{}, ErrNoSuchOrg
	}
	return org, err
}

// OrgByDomain returns the organization owning domain (case-insensitive exact
// match), or ErrNoSuchOrg.
func (tx Tx) OrgByDomain(domain string) (Org, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT id, name, domain, logoPath, splashPath, tosUrl, privacyUrl,
			disallowOutsideCollaboration, createdAt
		FROM orgs WHERE lower(domain) = lower(?)`,
		strings.TrimSpace(domain))
	org, err := scanOrg(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Org{}, ErrNoSuchOrg
	}
	return org, err
}

// OrgByEmail returns the organization whose domain exactly matches the domain
// of addr, or ErrNoSuchOrg. It is used for branding hints from an invite
// address; it does not create membership.
func (tx Tx) OrgByEmail(addr string) (Org, error) {
	domain, ok := emailDomain(addr)
	if !ok {
		return Org{}, ErrNoSuchOrg
	}
	return tx.OrgByDomain(domain)
}

// CreateOrg inserts an organization. Domain is normalised to lower-case here,
// so callers may pass the admin's casing. ErrOrgDomainTaken is returned when
// the domain is already in use.
func (tx Tx) CreateOrg(o Org) error {
	domain := strings.ToLower(strings.TrimSpace(o.Domain))
	createdAt := o.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	_, err := tx.sqlTx.Exec(
		`INSERT INTO orgs (id, name, domain, logoPath, splashPath, tosUrl,
			privacyUrl, disallowOutsideCollaboration, createdAt)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ID, strings.TrimSpace(o.Name), domain,
		nullString(o.LogoPath), nullString(o.SplashPath),
		nullString(o.TOSURL), nullString(o.PrivacyURL),
		o.DisallowOutsideCollaboration, createdAt.Unix(),
	)
	if isUniqueDomainError(err) {
		return ErrOrgDomainTaken
	}
	return exc.WrapError("CreateOrg", err)
}

// UpdateOrg changes an organization's settings and policy. Branding files are
// updated by SetOrgLogo/SetOrgSplash so a settings save cannot drop them.
// Changing the domain does not touch existing members: membership is per
// account, and the accounts already in the org stay in it.
func (tx Tx) UpdateOrg(o Org) error {
	domain := strings.ToLower(strings.TrimSpace(o.Domain))
	res, err := tx.sqlTx.Exec(
		`UPDATE orgs SET name = ?, domain = ?, tosUrl = ?, privacyUrl = ?,
			disallowOutsideCollaboration = ?
		WHERE id = ?`,
		strings.TrimSpace(o.Name), domain,
		nullString(o.TOSURL), nullString(o.PrivacyURL),
		o.DisallowOutsideCollaboration, o.ID,
	)
	if isUniqueDomainError(err) {
		return ErrOrgDomainTaken
	}
	if err != nil {
		return exc.WrapError("UpdateOrg", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("UpdateOrg", err)
	}
	if n == 0 {
		return ErrNoSuchOrg
	}
	return nil
}

// SetOrgLogo stores the logo file path (relative to config.OrgsDir; "" clears
// it). It returns ErrNoSuchOrg for an unknown organization.
func (tx Tx) SetOrgLogo(orgID, path string) error {
	return tx.setOrgBrandingPath("logoPath", orgID, path)
}

// SetOrgSplash is SetOrgLogo for the splash image.
func (tx Tx) SetOrgSplash(orgID, path string) error {
	return tx.setOrgBrandingPath("splashPath", orgID, path)
}

func (tx Tx) setOrgBrandingPath(column, orgID, path string) error {
	res, err := tx.sqlTx.Exec(
		`UPDATE orgs SET `+column+` = ? WHERE id = ?`, nullString(path), orgID)
	if err != nil {
		return exc.WrapError("setOrgBrandingPath", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("setOrgBrandingPath", err)
	}
	if n == 0 {
		return ErrNoSuchOrg
	}
	return nil
}

// DeleteOrg removes an organization and its membership and org-admin rows. It
// is idempotent.
func (tx Tx) DeleteOrg(orgID string) error {
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM orgAdmins WHERE orgId = ?`, orgID); err != nil {
		return exc.WrapError("DeleteOrg: orgAdmins", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM orgMembers WHERE orgId = ?`, orgID); err != nil {
		return exc.WrapError("DeleteOrg: orgMembers", err)
	}
	if _, err := tx.sqlTx.Exec(`DELETE FROM orgs WHERE id = ?`, orgID); err != nil {
		return exc.WrapError("DeleteOrg: orgs", err)
	}
	return nil
}

// OrgMember is one row of an organization's member list. Removed members are
// included (Removed true) so an admin can see why a colleague lost access;
// they are not members for any sharing decision.
type OrgMember struct {
	Account  AccountSummary
	JoinedAt time.Time
	Removed  bool
}

// OrgMembers returns the organization's membership rows with account details,
// current members first, then removed ones, each by display name. Accounts
// whose row is missing from accounts are skipped (there should be none).
func (tx Tx) OrgMembers(orgID string) ([]OrgMember, error) {
	type rowState struct {
		accountID types.AccountID
		joinedAt  int64
		removed   bool
	}
	rows, err := tx.sqlTx.Query(
		`SELECT accountId, joinedAt, removedAt IS NOT NULL FROM orgMembers
		WHERE orgId = ? ORDER BY accountId`, orgID)
	if err != nil {
		return nil, exc.WrapError("OrgMembers", err)
	}
	var states []rowState
	for rows.Next() {
		var s rowState
		if err := rows.Scan(&s.accountID, &s.joinedAt, &s.removed); err != nil {
			_ = rows.Close()
			return nil, exc.WrapError("OrgMembers", err)
		}
		states = append(states, s)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, exc.WrapError("OrgMembers", err)
	}
	if err := rows.Close(); err != nil {
		return nil, exc.WrapError("OrgMembers", err)
	}

	accounts, err := tx.accountSummaries()
	if err != nil {
		return nil, err
	}
	byID := make(map[types.AccountID]AccountSummary, len(accounts))
	for _, a := range accounts {
		byID[a.ID] = a
	}
	var ret []OrgMember
	for _, s := range states {
		acct, ok := byID[s.accountID]
		if !ok {
			continue
		}
		ret = append(ret, OrgMember{
			Account:  acct,
			JoinedAt: time.Unix(s.joinedAt, 0),
			Removed:  s.removed,
		})
	}
	sortOrgMembers(ret)
	return ret, nil
}

// sortOrgMembers orders current members before removed ones, and each group by
// display name, handle and id - the same order the admin user list uses.
func sortOrgMembers(members []OrgMember) {
	sort.SliceStable(members, func(i, j int) bool {
		a, b := members[i], members[j]
		if a.Removed != b.Removed {
			return !a.Removed
		}
		if !strings.EqualFold(a.Account.DisplayName, b.Account.DisplayName) {
			return strings.ToLower(a.Account.DisplayName) < strings.ToLower(b.Account.DisplayName)
		}
		if !strings.EqualFold(a.Account.Handle, b.Account.Handle) {
			return strings.ToLower(a.Account.Handle) < strings.ToLower(b.Account.Handle)
		}
		return a.Account.ID < b.Account.ID
	})
}

// RemoveOrgMember marks a current member removed, so the next login does not
// re-add them. It reports whether a live membership existed. Removing a member
// does not touch their grains or grants: membership only constrains sharing.
func (tx Tx) RemoveOrgMember(orgID string, accountID types.AccountID, now time.Time) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE orgMembers SET removedAt = ?
		WHERE orgId = ? AND accountId = ? AND removedAt IS NULL`,
		now.Unix(), orgID, accountID)
	if err != nil {
		return false, exc.WrapError("RemoveOrgMember", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("RemoveOrgMember", err)
	}
	return n > 0, nil
}

// ReaddOrgMember clears a removed member's removedAt marker, restoring their
// membership, but only while the account still has a verified login email at
// the organization's domain. That keeps membership derived from verified
// email: an org admin cannot manually add an unverified address. It returns
// (false, nil) when the account was not a removed member of this org and
// ErrOrgMemberNotVerified when the verified-email check fails.
func (tx Tx) ReaddOrgMember(orgID string, accountID types.AccountID) (bool, error) {
	org, err := tx.OrgByID(orgID)
	if err != nil {
		return false, err
	}
	emails, err := tx.AccountLoginEmails(accountID)
	if err != nil {
		return false, err
	}
	verified := false
	for _, addr := range emails {
		if domain, ok := emailDomain(addr); ok && domain == org.Domain {
			verified = true
			break
		}
	}
	if !verified {
		return false, ErrOrgMemberNotVerified
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE orgMembers SET removedAt = NULL
		WHERE orgId = ? AND accountId = ? AND removedAt IS NOT NULL`,
		orgID, accountID)
	if err != nil {
		return false, exc.WrapError("ReaddOrgMember", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("ReaddOrgMember", err)
	}
	return n > 0, nil
}

// AddOrgAdmin designates accountID as an administrator of orgID (M17-25). It
// is idempotent. The caller must already have checked that the account and
// organization exist (foreign keys also enforce this when enabled).
func (tx Tx) AddOrgAdmin(orgID string, accountID types.AccountID, now time.Time) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO orgAdmins (orgId, accountId, createdAt)
		VALUES (?, ?, ?)
		ON CONFLICT(orgId, accountId) DO NOTHING`,
		orgID, accountID, now.Unix())
	return exc.WrapError("AddOrgAdmin", err)
}

// RemoveOrgAdmin removes one organization-admin designation. It reports
// whether a designation existed. It never deletes the account or its grains.
func (tx Tx) RemoveOrgAdmin(orgID string, accountID types.AccountID) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM orgAdmins WHERE orgId = ? AND accountId = ?`,
		orgID, accountID)
	if err != nil {
		return false, exc.WrapError("RemoveOrgAdmin", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("RemoveOrgAdmin", err)
	}
	return n > 0, nil
}

// IsOrgAdmin reports whether accountID is an organization administrator of
// orgID.
func (tx Tx) IsOrgAdmin(orgID string, accountID types.AccountID) (bool, error) {
	var n int
	err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM orgAdmins WHERE orgId = ? AND accountId = ?`,
		orgID, accountID).Scan(&n)
	if err != nil {
		return false, exc.WrapError("IsOrgAdmin", err)
	}
	return n > 0, nil
}

// OrgsAdministeredBy returns the organizations accountID administers, ordered
// like Orgs. A server admin has no rows here and keeps full access through
// the role check instead.
func (tx Tx) OrgsAdministeredBy(accountID types.AccountID) ([]Org, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT o.id, o.name, o.domain, o.logoPath, o.splashPath,
			o.tosUrl, o.privacyUrl, o.disallowOutsideCollaboration, o.createdAt
		FROM orgs o
		JOIN orgAdmins a ON a.orgId = o.id
		WHERE a.accountId = ?
		ORDER BY lower(o.name), o.id`, accountID)
	if err != nil {
		return nil, exc.WrapError("OrgsAdministeredBy", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Org
	for rows.Next() {
		org, err := scanOrg(rows)
		if err != nil {
			return nil, err
		}
		ret = append(ret, org)
	}
	return ret, exc.WrapError("OrgsAdministeredBy", rows.Err())
}

// OrgAdmin is one organization-administrator designation with account details.
type OrgAdmin struct {
	Account AccountSummary
	AddedAt time.Time
}

// OrgAdmins returns the organization's administrators with account details,
// ordered by display name, handle and id.
func (tx Tx) OrgAdmins(orgID string) ([]OrgAdmin, error) {
	type rowState struct {
		accountID types.AccountID
		createdAt int64
	}
	rows, err := tx.sqlTx.Query(
		`SELECT accountId, createdAt FROM orgAdmins WHERE orgId = ? ORDER BY accountId`,
		orgID)
	if err != nil {
		return nil, exc.WrapError("OrgAdmins", err)
	}
	var states []rowState
	for rows.Next() {
		var s rowState
		if err := rows.Scan(&s.accountID, &s.createdAt); err != nil {
			_ = rows.Close()
			return nil, exc.WrapError("OrgAdmins", err)
		}
		states = append(states, s)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, exc.WrapError("OrgAdmins", err)
	}
	if err := rows.Close(); err != nil {
		return nil, exc.WrapError("OrgAdmins", err)
	}
	accounts, err := tx.accountSummaries()
	if err != nil {
		return nil, err
	}
	byID := make(map[types.AccountID]AccountSummary, len(accounts))
	for _, a := range accounts {
		byID[a.ID] = a
	}
	var ret []OrgAdmin
	for _, s := range states {
		acct, ok := byID[s.accountID]
		if !ok {
			continue
		}
		ret = append(ret, OrgAdmin{
			Account: acct,
			AddedAt: time.Unix(s.createdAt, 0),
		})
	}
	sort.SliceStable(ret, func(i, j int) bool {
		a, b := ret[i].Account, ret[j].Account
		if !strings.EqualFold(a.DisplayName, b.DisplayName) {
			return strings.ToLower(a.DisplayName) < strings.ToLower(b.DisplayName)
		}
		if !strings.EqualFold(a.Handle, b.Handle) {
			return strings.ToLower(a.Handle) < strings.ToLower(b.Handle)
		}
		return a.ID < b.ID
	})
	return ret, nil
}

// scanOrg reads one org row from a QueryRow or Rows. The nullable columns are
// scanned as sql.NullString so a legacy or pre-M3-08 row with NULLs reads as
// empty values.
func scanOrg(row interface{ Scan(...any) error }) (Org, error) {
	var (
		org                        Org
		logo, splash, tos, privacy sql.NullString
		disallow                   bool
		createdAt                  int64
	)
	err := row.Scan(
		&org.ID, &org.Name, &org.Domain, &logo, &splash, &tos, &privacy,
		&disallow, &createdAt,
	)
	if err != nil {
		return Org{}, err
	}
	org.LogoPath = logo.String
	org.SplashPath = splash.String
	org.TOSURL = tos.String
	org.PrivacyURL = privacy.String
	org.DisallowOutsideCollaboration = disallow
	if createdAt != 0 {
		org.CreatedAt = time.Unix(createdAt, 0)
	}
	return org, nil
}

// nullString maps "" to NULL: an empty string is stored as absent. Used by the
// org row and by sturdyRef labels, where "no value" is the meaningful state.
func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func isUniqueDomainError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
