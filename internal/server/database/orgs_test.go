package database

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// addTestEmailCredential gives an account a verified login email, which is the
// only source of organization membership.
func addTestEmailCredential(t *testing.T, tx Tx, id types.AccountID, email string) {
	t.Helper()
	require.NoError(t, tx.AddCredential(NewCredential{
		AccountID: id,
		Login:     true,
		Credential: types.Credential{
			Type:     types.EmailCredential,
			ScopedID: email,
		},
	}))
}

// orgTestTx starts a transaction that is rolled back when the test finishes;
// a test that needs committed rows for a second transaction commits itself.
func orgTestTx(t *testing.T, db DB) Tx {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { tx.Rollback() })
	return tx
}

func testOrg() Org {
	return Org{
		ID:        "org1",
		Name:      "Example Inc",
		Domain:    "example.com",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

// TestOrgCRUD covers create/read/update/delete and the single-domain rule:
// the domain is stored lower-case, a second org cannot claim it, and
// SetOrgLogo/SetOrgSplash persist paths without touching settings.
func TestOrgCRUD(t *testing.T) {
	db := openTestDB(t)
	tx := orgTestTx(t, db)

	org := testOrg()
	org.Domain = "  Example.COM "
	require.NoError(t, tx.CreateOrg(org))
	got, err := tx.OrgByID("org1")
	require.NoError(t, err)
	assert.Equal(t, "example.com", got.Domain, "domain is normalised to lower-case")
	assert.Equal(t, "Example Inc", got.Name)
	assert.Equal(t, org.CreatedAt.Unix(), got.CreatedAt.Unix())

	_, err = tx.OrgByID("nope")
	assert.ErrorIs(t, err, ErrNoSuchOrg)
	got, err = tx.OrgByDomain("EXAMPLE.com")
	require.NoError(t, err)
	assert.Equal(t, "org1", got.ID)
	got, err = tx.OrgByEmail("alice@example.com")
	require.NoError(t, err)
	assert.Equal(t, "org1", got.ID)

	dup := Org{ID: "org2", Name: "Other", Domain: "example.com"}
	assert.ErrorIs(t, tx.CreateOrg(dup), ErrOrgDomainTaken)
	require.NoError(t, tx.CreateOrg(Org{ID: "org2", Name: "Other", Domain: "other.example"}))

	updated := got
	updated.Name = "Example Corp"
	updated.Domain = "corp.example"
	updated.TOSURL = "https://example.com/tos"
	updated.PrivacyURL = "https://example.com/privacy"
	updated.DisallowOutsideCollaboration = true
	require.NoError(t, tx.UpdateOrg(updated))
	got, err = tx.OrgByID("org1")
	require.NoError(t, err)
	assert.Equal(t, "Example Corp", got.Name)
	assert.Equal(t, "corp.example", got.Domain)
	assert.True(t, got.DisallowOutsideCollaboration)
	assert.Equal(t, "https://example.com/tos", got.TOSURL)

	// Branding paths are separate writes so a settings save cannot drop them.
	require.NoError(t, tx.SetOrgLogo("org1", "org1/logo.png"))
	require.NoError(t, tx.SetOrgSplash("org1", "org1/splash.png"))
	require.NoError(t, tx.UpdateOrg(got))
	got, err = tx.OrgByID("org1")
	require.NoError(t, err)
	assert.Equal(t, "org1/logo.png", got.LogoPath)
	assert.Equal(t, "org1/splash.png", got.SplashPath)
	require.NoError(t, tx.SetOrgLogo("org1", ""))
	got, _ = tx.OrgByID("org1")
	assert.Empty(t, got.LogoPath)
	assert.ErrorIs(t, tx.SetOrgLogo("nope", "x"), ErrNoSuchOrg)

	orgs, err := tx.Orgs()
	require.NoError(t, err)
	require.Len(t, orgs, 2)
	assert.Equal(t, "Example Corp", orgs[0].Name, "orgs are listed by name")

	require.NoError(t, tx.DeleteOrg("org1"))
	_, err = tx.OrgByID("org1")
	assert.ErrorIs(t, err, ErrNoSuchOrg)
	// Deleting again is idempotent.
	require.NoError(t, tx.DeleteOrg("org1"))
}

// TestMembershipSyncExactDomain covers R2 and the pitfall on subdomains:
// membership is added once from an exact, case-insensitive domain match, and
// sub.example.com does not join example.com.
func TestMembershipSyncExactDomain(t *testing.T) {
	db := openTestDB(t)
	tx := orgTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	require.NoError(t, tx.CreateOrg(testOrg()))

	now := time.Now()
	n, err := tx.SyncOrgMembership("id_alice", "alice@example.com", now)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	n, err = tx.SyncOrgMembership("id_alice", "alice@EXAMPLE.com", now)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "membership is idempotent")

	org, err := tx.OrgForAccount("id_alice")
	require.NoError(t, err)
	assert.Equal(t, "org1", org.ID)

	member, err := tx.IsOrgMember("org1", "id_alice")
	require.NoError(t, err)
	assert.True(t, member)

	// A subdomain is a different domain: exact matching only.
	n, err = tx.SyncOrgMembership("id_alice", "alice@sub.example.com", now)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	// A malformed address cannot join.
	n, err = tx.SyncOrgMembership("id_alice", "alice@b@example.com", now)
	require.NoError(t, err)
	assert.Equal(t, 0, n)

	// No org: the zero value, not an error.
	org, err = tx.OrgForAccount("id_nobody")
	require.NoError(t, err)
	assert.Empty(t, org.ID)
}

// TestRemovedMemberNotReadded covers R6: an admin's removal survives the next
// login (the sync inserts only when no row exists), and the removed account is
// an outsider for every sharing decision.
func TestRemovedMemberNotReadded(t *testing.T) {
	db := openTestDB(t)
	tx := orgTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	require.NoError(t, tx.CreateOrg(testOrg()))
	now := time.Now()
	_, err := tx.SyncOrgMembership("id_alice", "alice@example.com", now)
	require.NoError(t, err)

	removed, err := tx.RemoveOrgMember("org1", "id_alice", now)
	require.NoError(t, err)
	assert.True(t, removed)
	member, err := tx.IsOrgMember("org1", "id_alice")
	require.NoError(t, err)
	assert.False(t, member)
	org, err := tx.OrgForAccount("id_alice")
	require.NoError(t, err)
	assert.Empty(t, org.ID, "a removed member is not in the org")

	n, err := tx.SyncOrgMembership("id_alice", "alice@example.com", now)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "a login must not re-add a removed member")
	member, err = tx.IsOrgMember("org1", "id_alice")
	require.NoError(t, err)
	assert.False(t, member)

	again, err := tx.RemoveOrgMember("org1", "id_alice", now)
	require.NoError(t, err)
	assert.False(t, again, "removal is idempotent")
}

// TestMembershipBackfill covers the startup pass: an org created after the
// accounts already exist picks up every verified email credential on the next
// start.
func TestMembershipBackfill(t *testing.T) {
	db := openTestDB(t)
	tx := orgTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addTestEmailCredential(t, tx, "id_alice", "alice@example.com")
	addTestAccount(t, tx, "id_bob")
	addTestEmailCredential(t, tx, "id_bob", "bob@elsewhere.example")
	addTestAccount(t, tx, "id_carol") // no email credential
	require.NoError(t, tx.CreateOrg(testOrg()))

	added, err := tx.BackfillOrgMembership(time.Now())
	require.NoError(t, err)
	assert.Equal(t, 1, added)

	member, err := tx.IsOrgMember("org1", "id_alice")
	require.NoError(t, err)
	assert.True(t, member)
	member, err = tx.IsOrgMember("org1", "id_bob")
	require.NoError(t, err)
	assert.False(t, member)
	member, err = tx.IsOrgMember("org1", "id_carol")
	require.NoError(t, err)
	assert.False(t, member, "a dev-only account has no verified email")

	added, err = tx.BackfillOrgMembership(time.Now())
	require.NoError(t, err)
	assert.Equal(t, 0, added, "the backfill is idempotent")

	members, err := tx.OrgMembers("org1")
	require.NoError(t, err)
	require.Len(t, members, 1)
	assert.Equal(t, types.AccountID("id_alice"), members[0].Account.ID)
	assert.False(t, members[0].Removed)
}

// TestOrgMembersOrderAndRemoved covers the admin listing's order: current
// members first, then removed ones.
func TestOrgMembersOrderAndRemoved(t *testing.T) {
	db := openTestDB(t)
	tx := orgTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	require.NoError(t, tx.CreateOrg(testOrg()))
	now := time.Now()
	_, err := tx.SyncOrgMembership("id_alice", "alice@example.com", now)
	require.NoError(t, err)
	_, err = tx.SyncOrgMembership("id_bob", "bob@example.com", now)
	require.NoError(t, err)
	_, err = tx.RemoveOrgMember("org1", "id_alice", now)
	require.NoError(t, err)

	members, err := tx.OrgMembers("org1")
	require.NoError(t, err)
	require.Len(t, members, 2)
	assert.Equal(t, types.AccountID("id_bob"), members[0].Account.ID)
	assert.False(t, members[0].Removed)
	assert.Equal(t, types.AccountID("id_alice"), members[1].Account.ID)
	assert.True(t, members[1].Removed)
	assert.False(t, members[1].JoinedAt.IsZero())
}

// TestDeleteAccountRemovesOrgMembers covers the M3-07b integration: deleting
// an account from the admin page must not leave a dangling membership row.
func TestDeleteAccountRemovesOrgMembers(t *testing.T) {
	db := openTestDB(t)
	tx := orgTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	require.NoError(t, tx.CreateOrg(testOrg()))
	_, err := tx.SyncOrgMembership("id_alice", "alice@example.com", time.Now())
	require.NoError(t, err)

	require.NoError(t, tx.DeleteAccount("id_alice"))
	members, err := tx.OrgMembers("org1")
	require.NoError(t, err)
	assert.Empty(t, members)

	// Deleting the org cleans up its remaining rows too.
	addTestAccount(t, tx, "id_bob")
	_, err = tx.SyncOrgMembership("id_bob", "bob@example.com", time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.DeleteOrg("org1"))
	require.NoError(t, tx.Commit())

	tx2, err := db.Begin()
	require.NoError(t, err)
	defer tx2.Rollback()
	var count int
	require.NoError(t, tx2.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM orgMembers`).Scan(&count))
	assert.Zero(t, count)
}

// TestOrgAdminsAndReaddition covers M17-25's new queries: an account may
// administer multiple organizations, designations can be added and removed
// without touching the account, DeleteOrg removes orgAdmins, and ReaddOrgMember
// only restores membership while a verified email matches the org domain.
func TestOrgAdminsAndReaddition(t *testing.T) {
	db := openTestDB(t)
	tx := orgTestTx(t, db)

	require.NoError(t, tx.AddAccount(NewAccount{
		ID: "id_alice", Role: types.RoleUser, Profile: testProfile(t, "Alice", "alice"),
	}))
	require.NoError(t, tx.AddAccount(NewAccount{
		ID: "id_bob", Role: types.RoleUser, Profile: testProfile(t, "Bob", "bob"),
	}))
	addTestEmailCredential(t, tx, "id_alice", "alice@example.com")
	require.NoError(t, tx.CreateOrg(testOrg()))
	require.NoError(t, tx.CreateOrg(Org{
		ID: "org2", Name: "Second Org", Domain: "second.example", CreatedAt: time.Now(),
	}))

	now := time.Now()
	require.NoError(t, tx.AddOrgAdmin("org1", "id_alice", now))
	require.NoError(t, tx.AddOrgAdmin("org2", "id_alice", now))
	require.NoError(t, tx.AddOrgAdmin("org1", "id_alice", now), "idempotent")

	ok, err := tx.IsOrgAdmin("org1", "id_alice")
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = tx.IsOrgAdmin("org2", "id_alice")
	require.NoError(t, err)
	assert.True(t, ok, "one account may administer multiple organizations")
	ok, err = tx.IsOrgAdmin("org1", "id_bob")
	require.NoError(t, err)
	assert.False(t, ok)

	orgs, err := tx.OrgsAdministeredBy("id_alice")
	require.NoError(t, err)
	require.Len(t, orgs, 2)

	admins, err := tx.OrgAdmins("org1")
	require.NoError(t, err)
	require.Len(t, admins, 1)
	assert.Equal(t, types.AccountID("id_alice"), admins[0].Account.ID)

	removed, err := tx.RemoveOrgAdmin("org1", "id_alice")
	require.NoError(t, err)
	assert.True(t, removed)
	_, err = tx.AccountByID("id_alice")
	require.NoError(t, err, "removing an org admin must not delete the account")

	// Re-add a removed member: verified email succeeds; an account with no
	// verified email at the domain is refused (R4).
	_, err = tx.SyncOrgMembership("id_alice", "alice@example.com", now)
	require.NoError(t, err)
	_, err = tx.RemoveOrgMember("org1", "id_alice", now)
	require.NoError(t, err)
	readded, err := tx.ReaddOrgMember("org1", "id_alice")
	require.NoError(t, err)
	assert.True(t, readded)
	member, err := tx.IsOrgMember("org1", "id_alice")
	require.NoError(t, err)
	assert.True(t, member)

	_, err = tx.SyncOrgMembership("id_bob", "bob@example.com", now)
	require.NoError(t, err)
	_, err = tx.RemoveOrgMember("org1", "id_bob", now)
	require.NoError(t, err)
	_, err = tx.ReaddOrgMember("org1", "id_bob")
	assert.ErrorIs(t, err, ErrOrgMemberNotVerified,
		"membership stays derived from a verified email credential")

	require.NoError(t, tx.DeleteOrg("org2"))
	var n int
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM orgAdmins WHERE orgId = 'org2'`).Scan(&n))
	assert.Zero(t, n, "deleting an organization removes its org-admin rows")
}

// TestMigrationExistingOrgsHaveNoOrgAdmins covers M17-25's legacy-parity
// fixture: migrating an existing database adds orgAdmins with no rows for
// pre-existing organizations and an empty auditLog.orgId on old audit rows.
func TestMigrationExistingOrgsHaveNoOrgAdmins(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, migrateList(sqlDB, quietLog(), migrations[:25]))

	_, err := sqlDB.Exec(`INSERT INTO accounts (id, role, profile) VALUES ('id_a', 'user', X'')`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO orgs (id, name, domain, createdAt) VALUES ('org1', 'Example Inc', 'example.com', 1)`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO orgMembers (orgId, accountId, joinedAt) VALUES ('org1', 'id_a', 1)`)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO auditLog (at, action, target, detail) VALUES (1, 'test', '', 'old row')`)
	require.NoError(t, err)

	require.NoError(t, Migrate(sqlDB, quietLog())) // applies migration 26

	var version int
	require.NoError(t, sqlDB.QueryRow(`SELECT MAX(version) FROM schemaVersion`).Scan(&version))
	assert.Equal(t, LatestVersion(), version)

	var admins int
	require.NoError(t, sqlDB.QueryRow(`SELECT COUNT(*) FROM orgAdmins`).Scan(&admins))
	assert.Zero(t, admins, "existing organizations start with no org admins")

	var orgID string
	require.NoError(t, sqlDB.QueryRow(
		`SELECT orgId FROM auditLog WHERE action = 'test'`).Scan(&orgID))
	assert.Equal(t, "", orgID, "old audit rows default to no org scope")

	// The table accepts a new designation once the account and org exist.
	_, err = sqlDB.Exec(
		`INSERT INTO orgAdmins (orgId, accountId, createdAt) VALUES ('org1', 'id_a', 2)`)
	require.NoError(t, err)
}

// TestEmailDomainParsing pins the address parsing used by membership sync.
func TestEmailDomainParsing(t *testing.T) {
	for _, tc := range []struct {
		addr, want string
		ok         bool
	}{
		{"alice@example.com", "example.com", true},
		{"alice@Example.COM", "example.com", true},
		{" alice@example.com ", "example.com", true},
		{"alice@sub.example.com", "sub.example.com", true},
		{"alice@b@example.com", "", false},
		{"@example.com", "", false},
		{"alice@", "", false},
		{"alice.example.com", "", false},
		{"", "", false},
	} {
		got, ok := emailDomain(tc.addr)
		assert.Equal(t, tc.ok, ok, tc.addr)
		assert.Equal(t, tc.want, got, tc.addr)
		assert.False(t, strings.HasPrefix(got, "@"), tc.addr)
	}
}
