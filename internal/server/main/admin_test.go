package servermain

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// devCred is the credential loginDev will create for name.
func devCred(name string) types.Credential {
	return types.Credential{Type: types.DevCredential, ScopedID: name}
}

// newAdminServer returns a server, its database, and a logged-in admin whose
// account id is "id_root".
func newAdminServer(t *testing.T) (database.DB, *server, *http.Cookie) {
	t.Helper()
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	return db, srv, adminClient(t, srv, "root")
}

// addNamedAccount creates an account with a display name and handle, so
// findAccounts' profile-based matching has something to match.
func addNamedAccount(t *testing.T, db database.DB, id types.AccountID, role types.Role, name, handle string) {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	profile, err := identity.NewRootProfile(seg)
	require.NoError(t, err)
	displayName, err := profile.NewDisplayName()
	require.NoError(t, err)
	require.NoError(t, displayName.SetDefaultText(name))
	require.NoError(t, err)
	require.NoError(t, profile.SetPreferredHandle(handle))

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      id,
		Role:    role,
		Profile: profile,
	}))
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID: id,
		Login:     true,
		Credential: types.Credential{
			Type:     types.DevCredential,
			ScopedID: string(id[len("id_"):]),
		},
	}))
	require.NoError(t, tx.Commit())
}

// userWithGrain creates a user-role account "id_<name>", logs it in, and gives
// it one grain. It returns the account's cookie.
func userWithGrain(t *testing.T, db database.DB, srv *server, name string) *http.Cookie {
	t.Helper()
	account := types.AccountID("id_" + name)
	addTestAccountWithRole(t, db, account, types.RoleUser, devCred(name))
	cookie, _ := loginDev(t, srv, name, "")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestGrain(t, tx, types.GrainID("grain_"+name), account)
	require.NoError(t, tx.Commit())
	return cookie
}

// auditRows returns the audit log, newest first.
func auditRows(t *testing.T, db database.DB) []database.AuditEntry {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.ListAudit(100)
	require.NoError(t, err)
	return rows
}

// TestAdminRoutesRequireAdmin covers R1/R2/R3: every admin surface answers 403
// for non-admins, and an admin reaches all of them.
func TestAdminRoutesRequireAdmin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	visitorCookie, _ := loginDev(t, srv, "visitor", "")
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
	}{
		{"visitor", visitorCookie},
		{"user", userCookie},
	} {
		for _, path := range []string{"/admin", "/admin/users", "/admin/audit"} {
			rec := withCookie(t, srv, "GET", path, tc.cookie)
			assert.Equal(t, http.StatusForbidden, rec.Code, "%s GET %s", tc.name, path)
		}
		// A mutation without admin rights is refused before CSRF is even
		// considered.
		rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/role",
			url.Values{"role": {"admin"}}, tc.cookie))
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s role change", tc.name)
	}

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_bob")
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "a refused request must not change the role")
	require.NoError(t, tx.Rollback())

	adminCookie := adminClient(t, srv, "root")
	for _, path := range []string{"/admin", "/admin/users", "/admin/audit"} {
		rec := withCookie(t, srv, "GET", path, adminCookie)
		require.Equal(t, http.StatusOK, rec.Code, "admin GET %s: %s", path, rec.Body.String())
	}
}

// TestAdminCannotDemoteSelf covers R3's self-demotion rule: the request is
// refused, the role is untouched and no audit row is written.
func TestAdminCannotDemoteSelf(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	csrf := csrfFor(t, srv, adminCookie)

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_root/role",
		url.Values{"role": {"user"}, "csrf": {csrf}}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_root")
	require.NoError(t, err)
	assert.Equal(t, types.RoleAdmin, role)
	require.NoError(t, tx.Rollback())
	assert.Empty(t, auditRows(t, db), "a refused request is not an audited mutation")
}

// TestDisableUserRevokesSessions covers R3: disabling writes accounts.disabledAt,
// revokes the user's sessions immediately, and blocks a new login.
func TestDisableUserRevokesSessions(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")
	userCookie := userWithGrain(t, db, srv, "bob")
	csrf := csrfFor(t, srv, adminCookie)

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/disable",
		url.Values{"csrf": {csrf}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	// The existing session stops working on the next request.
	rec = withCookie(t, srv, "GET", "/account/sessions", userCookie)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	disabled, err := tx.AccountDisabled("id_bob")
	require.NoError(t, err)
	assert.True(t, disabled, "accounts.disabledAt must be set")
	require.NoError(t, tx.Rollback())

	// A fresh login is refused.
	rec = serveHTTP(t, srv, devLoginRequest("bob", ""))
	assert.Equal(t, http.StatusForbidden, rec.Code, "a disabled account must not log in")

	rows := auditRows(t, db)
	require.Len(t, rows, 1)
	assert.Equal(t, auditActionDisable, rows[0].Action)
	assert.Equal(t, types.AccountID("id_root"), rows[0].Actor)
	assert.Equal(t, "id_bob", rows[0].Target)
}

// TestEnableUserAllowsLogin covers the reversal: clearing disabledAt lets the
// account log in again, and the action is audited.
func TestEnableUserAllowsLogin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")
	userWithGrain(t, db, srv, "bob")
	csrf := csrfFor(t, srv, adminCookie)

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/disable",
		url.Values{"csrf": {csrf}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	rec = serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/enable",
		url.Values{"csrf": {csrf}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)

	rec = serveHTTP(t, srv, devLoginRequest("bob", ""))
	assert.Equal(t, http.StatusSeeOther, rec.Code, "an enabled account may log in")

	rows := auditRows(t, db)
	require.Len(t, rows, 2)
	assert.Equal(t, auditActionEnable, rows[0].Action, "newest first")
}

// TestDeleteUserWithGrainsRequiresChoice covers R3: a bare delete of a user
// who owns grains is refused with the confirmation page, and nothing is
// deleted.
func TestDeleteUserWithGrainsRequiresChoice(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")
	userWithGrain(t, db, srv, "bob")
	csrf := csrfFor(t, srv, adminCookie)

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/delete",
		url.Values{"csrf": {csrf}}, adminCookie))
	assert.Equal(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "Transfer grains to me")
	assert.Contains(t, body, "Delete the grains too")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	exists, err := tx.AccountExists("id_bob")
	require.NoError(t, err)
	assert.True(t, exists, "the account must still exist")
	grains, err := tx.GrainsOwnedBy("id_bob")
	require.NoError(t, err)
	assert.Len(t, grains, 1, "the grain must still exist")
	require.NoError(t, tx.Rollback())
	assert.Empty(t, auditRows(t, db), "a refused request must not be audited")
}

// TestDeleteUserTransfersGrains covers R3's transfer option: the acting admin
// owns the grains afterwards, invites by the deleted user survive detached,
// and the account's credentials and sessions are gone.
func TestDeleteUserTransfersGrains(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")
	userCookie := userWithGrain(t, db, srv, "bob")
	csrf := csrfFor(t, srv, adminCookie)

	// An invite the deleted user created must survive, detached.
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.CreateInvite(database.Invite{
		TokenHash: []byte("hash"),
		Role:      types.RoleUser,
		CreatedBy: "id_bob",
		CreatedAt: time.Now(),
	}))
	require.NoError(t, tx.Commit())

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/delete",
		url.Values{"csrf": {csrf}, "mode": {"transfer"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	owner, err := tx.GrainOwner("grain_bob")
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_root"), owner, "the grain must change owner")

	exists, err := tx.AccountExists("id_bob")
	require.NoError(t, err)
	assert.False(t, exists, "the account must be deleted")

	accountID, err := tx.CredentialAccountID(devCred("bob"))
	require.NoError(t, err)
	assert.Empty(t, accountID, "the credential must be deleted")

	invites, err := tx.ListInvites()
	require.NoError(t, err)
	require.Len(t, invites, 1, "the invite must survive")
	assert.Empty(t, invites[0].CreatedBy, "createdBy must be NULLed, not deleted")
	require.NoError(t, tx.Rollback())

	rows := auditRows(t, db)
	require.Len(t, rows, 1)
	assert.Equal(t, auditActionDelete, rows[0].Action)
	assert.Contains(t, rows[0].Detail, "mode=transfer")
	assert.Contains(t, rows[0].Detail, "grains=1")

	// The deleted account's cookie no longer authenticates.
	rec = withCookie(t, srv, "GET", "/account/sessions", userCookie)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// TestDeleteUserDeletesGrains covers the other choice: the grains are purged
// (rows and directory) before the account row goes.
func TestDeleteUserDeletesGrains(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")
	userWithGrain(t, db, srv, "bob")
	csrf := csrfFor(t, srv, adminCookie)
	redirectGrainsDir(t)

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/delete",
		url.Values{"csrf": {csrf}, "mode": {"delete"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	exists, err := tx.AccountExists("id_bob")
	require.NoError(t, err)
	assert.False(t, exists)
	grains, err := tx.GrainsOwnedBy("id_bob")
	require.NoError(t, err)
	assert.Empty(t, grains, "the grain rows must be purged")
}

// TestAdminRoleChangeIsAudited covers the role endpoint's write path.
func TestAdminRoleChangeIsAudited(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	csrf := csrfFor(t, srv, adminCookie)

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/role",
		url.Values{"role": {"admin"}, "csrf": {csrf}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_bob")
	require.NoError(t, err)
	assert.Equal(t, types.RoleAdmin, role)
	require.NoError(t, tx.Rollback())

	rows := auditRows(t, db)
	require.Len(t, rows, 1)
	assert.Equal(t, auditActionRole, rows[0].Action)
	assert.Contains(t, rows[0].Detail, "to=admin")
}

// TestAuditLogWrittenForEveryMutation is the R4 table: every mutating admin
// endpoint appends exactly one row with the acting admin.
func TestAuditLogWrittenForEveryMutation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string
		run    func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string)
	}{
		{"role", auditActionRole, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
			rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/role",
				url.Values{"role": {"admin"}, "csrf": {csrf}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
		}},
		{"disable", auditActionDisable, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
			rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/disable",
				url.Values{"csrf": {csrf}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
		}},
		{"enable", auditActionEnable, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
			rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/disable",
				url.Values{"csrf": {csrf}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
			rec = serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/enable",
				url.Values{"csrf": {csrf}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
		}},
		{"delete", auditActionDelete, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
			rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/delete",
				url.Values{"csrf": {csrf}, "mode": {"delete"}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
		}},
		{"invite.create", auditActionInvites, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			rec := serveHTTP(t, srv, formRequest(t, "/admin/invites",
				url.Values{"role": {"user"}, "csrf": {csrf}}, adminCookie))
			require.Equal(t, http.StatusOK, rec.Code)
		}},
		{"invite.revoke", auditActionRevoke, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			token := createInviteForTest(t, db, types.RoleUser, time.Time{})
			rec := serveHTTP(t, srv, formRequest(t,
				"/admin/invites/"+inviteID(inviteTokenHash(token))+"/revoke",
				url.Values{"csrf": {csrf}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
		}},
		{"app.uninstall", auditActionAppUninstall, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			overrideDataDirs(t)
			seedPackage(t, db, "", "pkg_audit")
			rec := serveHTTP(t, srv, formRequest(t, "/admin/apps/pkg_audit/uninstall",
				url.Values{"csrf": {csrf}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
		}},
		{"setting.update", auditActionSetting, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			t.Setenv("SMTP_PORT", "")
			rec := serveHTTP(t, srv, formRequest(t, "/admin/settings",
				url.Values{"csrf": {csrf}, "SMTP_PORT": {"2525"}}, adminCookie))
			require.Equal(t, http.StatusSeeOther, rec.Code)
		}},
		{"smtp.test", auditActionSMTPTest, func(t *testing.T, db database.DB, srv *server, adminCookie *http.Cookie, csrf string) {
			setSetting(t, db, "SMTP_HOST", "smtp.example")
			setSetting(t, db, "SMTP_PORT", "587")
			srv.smtpSend = func(SMTPConfig, []string, []byte) error { return nil }
			rec := serveHTTP(t, srv, formRequest(t, "/admin/smtp-test",
				url.Values{"csrf": {csrf}, "to": {"admin@example.com"}}, adminCookie))
			require.Equal(t, http.StatusOK, rec.Code)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, srv, adminCookie := newAdminServer(t)
			csrf := csrfFor(t, srv, adminCookie)
			tc.run(t, db, srv, adminCookie, csrf)
			rows := auditRows(t, db)
			require.NotEmpty(t, rows, "the mutation must be audited")
			assert.Equal(t, tc.action, rows[0].Action)
			assert.Equal(t, types.AccountID("id_root"), rows[0].Actor)
		})
	}
}

// TestAdminCSRFRequired covers R6: a state-changing admin form without the
// session's token is refused and mutates nothing.
func TestAdminCSRFRequired(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))

	rec := serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/role",
		url.Values{"role": {"admin"}}, adminCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = serveHTTP(t, srv, formRequest(t, "/admin/invites",
		url.Values{"role": {"user"}}, adminCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// A token that belongs to a different session is refused too.
	otherCookie, _ := loginDev(t, srv, "other", "")
	otherCSRF := csrfFor(t, srv, otherCookie)
	rec = serveHTTP(t, srv, formRequest(t, "/admin/users/id_bob/role",
		url.Values{"role": {"admin"}, "csrf": {otherCSRF}}, adminCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_bob")
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role)
	invites, err := tx.ListInvites()
	require.NoError(t, err)
	assert.Empty(t, invites)
	audits, err := tx.ListAudit(100)
	require.NoError(t, err)
	assert.Empty(t, audits)
}

// foundAccount is a plain-Go copy of one external.AccountInfo result.
type foundAccount struct {
	ID, DisplayName, Handle, Email string
}

// callFindAccounts drives UserSession.findAccounts through a real client, as
// the shell does. The fields are copied out before the result message is
// released.
func callFindAccounts(
	t *testing.T,
	srv *server,
	store session.Store,
	cred types.Credential,
	query string,
) []foundAccount {
	t.Helper()
	c := external.UserSession_ServerToClient(testUserSession(srv, store, cred))
	defer c.Release()
	fut, rel := c.FindAccounts(context.Background(), func(p external.UserSession_findAccounts_Params) error {
		return p.SetQuery(query)
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	list, err := res.Accounts()
	require.NoError(t, err)
	out := make([]foundAccount, list.Len())
	for i := range out {
		item := list.At(i)
		id, err := item.Id()
		require.NoError(t, err)
		name, err := item.DisplayName()
		require.NoError(t, err)
		handle, err := item.Handle()
		require.NoError(t, err)
		email, err := item.Email()
		require.NoError(t, err)
		out[i] = foundAccount{ID: id, DisplayName: name, Handle: handle, Email: email}
	}
	return out
}

// TestFindAccountsEmailPrivacy covers R5/M2-04 R6 at the wire: a prefix search
// by a normal user returns matches with the email hidden, an exact email
// search reveals it, and an admin sees it for every match.
func TestFindAccountsEmailPrivacy(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	addNamedAccount(t, db, "id_alice", types.RoleAdmin, "Alice Example", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob Example", "bob")

	// Give Alice a verified email credential.
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  "id_alice",
		Login:      true,
		Credential: types.Credential{Type: types.EmailCredential, ScopedID: "alice@example.com"},
	}))
	require.NoError(t, tx.Commit())

	results := callFindAccounts(t, srv, store, devCred("bob"), "alice")
	require.Len(t, results, 1, "prefix match must find Alice")
	assert.Equal(t, "id_alice", results[0].ID)
	assert.Empty(t, results[0].Email, "a prefix match must not reveal an email")

	results = callFindAccounts(t, srv, store, devCred("bob"), "alice@example.com")
	require.Len(t, results, 1)
	assert.Equal(t, "alice@example.com", results[0].Email, "an exact email match may reveal it")

	// The admin search sees Alice's address even for a prefix match.
	results = callFindAccounts(t, srv, store, devCred("alice"), "ali")
	require.NotEmpty(t, results)
	found := false
	for _, r := range results {
		if r.ID == "id_alice" {
			found = true
			assert.Equal(t, "alice@example.com", r.Email, "admins see emails for prefix matches")
		}
	}
	assert.True(t, found, "the admin's own prefix search must find the account")
}

// TestFindAccountsNeverCreatesAccounts covers M2-04's pitfall at the lookup
// level: searching for an unknown address returns nothing and adds no row.
func TestFindAccountsNeverCreatesAccounts(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	addTestAccountWithRole(t, db, "id_alice", types.RoleAdmin, devCred("alice"))
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	results := callFindAccounts(t, srv, store, devCred("bob"), "nobody@example.com")
	assert.Empty(t, results)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(types.Credential{
		Type: types.EmailCredential, ScopedID: "nobody@example.com",
	})
	require.NoError(t, err)
	assert.Empty(t, accountID)
}
