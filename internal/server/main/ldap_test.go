package servermain

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

type fakeLDAPDir struct {
	calls    int
	username string
	password string
	user     auth.LDAPUser
	err      error
}

func (f *fakeLDAPDir) Authenticate(_ context.Context, username, password string) (auth.LDAPUser, error) {
	f.calls++
	f.username = username
	f.password = password
	if f.err != nil {
		return auth.LDAPUser{}, f.err
	}
	return f.user, nil
}

// newLDAPTestServer builds a test server with a fake LDAP provider registered
// before the first request (routes are installed when Handler() first runs).
func newLDAPTestServer(t *testing.T, db database.DB, dir *fakeLDAPDir) *server {
	t.Helper()
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	p, err := auth.NewLDAPProvider(auth.LDAPConfig{
		URL:       "ldaps://ldap.example:636",
		BaseDN:    "ou=people,dc=example,dc=com",
		Directory: dir,
	})
	require.NoError(t, err)
	srv.authRegistry.Register(p)
	return srv
}

// ldapBeginForm GETs /login/ldap and returns the state cookie plus the state
// value rendered into the form.
func ldapBeginForm(t *testing.T, srv *server, inviteToken string) (*http.Cookie, string) {
	t.Helper()
	path := "/login/ldap"
	if inviteToken != "" {
		path += "?invite=" + url.QueryEscape(inviteToken)
	}
	rec := withCookie(t, srv, "GET", path, nil)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, `action="/login/ldap"`)
	assert.Contains(t, body, `name="username"`)
	assert.Contains(t, body, `name="password"`)
	assert.Contains(t, body, `type="password"`)
	cookie := findResponseCookie(rec, "tempest-auth-state-ldap")
	require.NotNil(t, cookie, "GET /login/ldap must set the sealed state cookie")
	assert.Equal(t, "/login/ldap", cookie.Path)

	var payload session.AuthState
	payload.ProviderType = "ldap"
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	require.NoError(t, session.ReadCookie(srv.sessionStore, req, &payload))
	require.NotEmpty(t, payload.State)
	assert.Contains(t, body, `value="`+payload.State+`"`, "the form must echo the state value")
	return cookie, payload.State
}

// ldapPostForm posts the login form with the given state cookie.
func ldapPostForm(t *testing.T, srv *server, cookie *http.Cookie, state, username, password string) *httptest.ResponseRecorder {
	t.Helper()
	values := url.Values{}
	values.Set("state", state)
	values.Set("username", username)
	values.Set("password", password)
	req := httptest.NewRequest("POST", "http://example.com/login/ldap", strings.NewReader(values.Encode()))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return serveHTTP(t, srv, req)
}

func testLDAPUser(dn string, groups ...string) auth.LDAPUser {
	return auth.LDAPUser{
		DN:          dn,
		DisplayName: "Alice Example",
		Email:       "alice@example.com",
		Groups:      groups,
	}
}

// TestLDAPStoresCredentialNotPassword covers M17-02 R2/R3: a successful form
// login stores type='ldap' scoped to the DN, never the password, and the
// password does not appear in the database schema, logs, or responses.
func TestLDAPStoresCredentialNotPassword(t *testing.T) {
	const dn = "uid=alice,ou=people,dc=example,dc=com"
	const password = "s3cret-Pa55word!"
	sqlDB, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "test.sqlite3"))
	require.NoError(t, err)
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	dir := &fakeLDAPDir{user: testLDAPUser(dn)}
	srv := newLDAPTestServer(t, db, dir)
	var logBuf bytes.Buffer
	srv.log = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	cookie, state := ldapBeginForm(t, srv, "")
	rec := ldapPostForm(t, srv, cookie, state, "alice", password)
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))
	assert.Equal(t, "/", rec.Header().Get("Location"))
	assert.Equal(t, 1, dir.calls)
	assert.Equal(t, "alice", dir.username)
	assert.Equal(t, password, dir.password, "the submitted password reaches the bind")
	assert.NotContains(t, rec.Body.String(), password)
	assert.NotContains(t, logBuf.String(), password, "the password must never be logged")

	cred := types.Credential{Type: types.LDAPCredential, ScopedID: dn}
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	require.NotEmpty(t, accountID, "the ldap credential must be linked to an account")
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleVisitor, role)

	// No table has a password column.
	rows, err := sqlDB.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	require.NoError(t, err)
	var tables []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		tables = append(tables, name)
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())
	for _, table := range tables {
		trows, err := sqlDB.Query(`PRAGMA table_info("` + strings.ReplaceAll(table, `"`, `""`) + `")`)
		require.NoError(t, err)
		for trows.Next() {
			var cid int
			var name, typ string
			var notNull, pk int
			var dflt any
			require.NoError(t, trows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk))
			assert.NotContains(t, strings.ToLower(name), "password",
				"table %s must not have a password column", table)
		}
		require.NoError(t, trows.Err())
		require.NoError(t, trows.Close())
	}

	// The stored credential carries only type and scoped id.
	creds, err := tx.LoginCredentials(accountID)
	require.NoError(t, err)
	assert.Equal(t, []types.Credential{cred}, creds)
}

// TestLDAPGroupRolePrecedence covers M17-02 R5/R6: highest matching role wins,
// an unconfirmed admin mapping is not effective, confirming it makes it
// effective, and a login with no effective mapping demotes the account.
func TestLDAPGroupRolePrecedence(t *testing.T) {
	const dn = "uid=alice,ou=people,dc=example,dc=com"
	db := openTestDB(t)
	// A second admin exists so alice (an admin later) is never the last admin.
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))
	addTestAccountWithRole(t, db, "id_alice", types.RoleVisitor,
		types.Credential{Type: types.LDAPCredential, ScopedID: dn})

	tx, err := db.Begin()
	require.NoError(t, err)
	_, err = tx.AddGroupRoleMapping("staff", types.RoleUser)
	require.NoError(t, err)
	_, err = tx.AddGroupRoleMapping("ops", types.RoleVisitor)
	require.NoError(t, err)
	_, err = tx.AddGroupRoleMapping("ops", types.RoleAdmin)
	require.NoError(t, err)
	confirmed, err := tx.ConfirmGroupRoleMapping("ops", types.RoleAdmin, "id_root", time.Now())
	require.NoError(t, err)
	require.True(t, confirmed)
	_, err = tx.AddGroupRoleMapping("admins", types.RoleAdmin) // stays unconfirmed
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	dir := &fakeLDAPDir{user: testLDAPUser(dn, "staff", "ops")}
	srv := newLDAPTestServer(t, db, dir)

	cookie, state := ldapBeginForm(t, srv, "")
	rec := ldapPostForm(t, srv, cookie, state, "alice", "pw")
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	roleOf := func() types.Role {
		tx, err := db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		role, err := tx.AccountRole("id_alice")
		require.NoError(t, err)
		return role
	}
	assert.Equal(t, types.RoleAdmin, roleOf(), "highest matching role (confirmed admin) must win")

	// Only an unconfirmed admin mapping matches: it is not effective, so the
	// role refreshes to visitor.
	dir.user = testLDAPUser(dn, "admins")
	cookie, state = ldapBeginForm(t, srv, "")
	rec = ldapPostForm(t, srv, cookie, state, "alice", "pw")
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, types.RoleVisitor, roleOf(), "an unconfirmed admin mapping must not promote")

	// Confirming the mapping makes it effective on the next login.
	tx2, err := db.Begin()
	require.NoError(t, err)
	confirmed, err = tx2.ConfirmGroupRoleMapping("admins", types.RoleAdmin, "id_root", time.Now())
	require.NoError(t, err)
	require.True(t, confirmed)
	require.NoError(t, tx2.Commit())

	cookie, state = ldapBeginForm(t, srv, "")
	rec = ldapPostForm(t, srv, cookie, state, "alice", "pw")
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, types.RoleAdmin, roleOf(), "confirmed admin mapping must promote")

	// Every change wrote an ldap.role audit row.
	var roleChanges int
	for _, row := range auditRows(t, db) {
		if row.Action == auditActionLDAPRole && row.Target == "id_alice" {
			roleChanges++
		}
	}
	assert.GreaterOrEqual(t, roleChanges, 3, "each role change must be audited")
}

// TestLDAPLastAdminGuard covers M17-02 R6: the only enabled admin is never
// demoted by a directory role refresh; a second admin makes demotion possible.
func TestLDAPLastAdminGuard(t *testing.T) {
	const dn = "uid=root,ou=people,dc=example,dc=com"
	db := openTestDB(t)
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin,
		types.Credential{Type: types.LDAPCredential, ScopedID: dn})
	dir := &fakeLDAPDir{user: testLDAPUser(dn)} // no groups -> no mapping
	srv := newLDAPTestServer(t, db, dir)

	cookie, state := ldapBeginForm(t, srv, "")
	rec := ldapPostForm(t, srv, cookie, state, "root", "pw")
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err := db.Begin()
	require.NoError(t, err)
	role, err := tx.AccountRole("id_root")
	require.NoError(t, err)
	assert.Equal(t, types.RoleAdmin, role, "the last admin must keep the admin role")
	require.NoError(t, tx.Rollback())

	var kept bool
	for _, row := range auditRows(t, db) {
		if row.Action == auditActionLDAPRole && row.Target == "id_root" &&
			strings.Contains(row.Detail, "reason=last-admin") {
			kept = true
		}
	}
	assert.True(t, kept, "the last-admin override must be audited")

	// With another enabled admin present, the same login demotes.
	addTestAccountWithRole(t, db, "id_other", types.RoleAdmin, devCred("other"))
	cookie, state = ldapBeginForm(t, srv, "")
	rec = ldapPostForm(t, srv, cookie, state, "root", "pw")
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err = db.Begin()
	require.NoError(t, err)
	role, err = tx.AccountRole("id_root")
	require.NoError(t, err)
	assert.Equal(t, types.RoleVisitor, role, "a non-last admin is demoted to visitor")
	require.NoError(t, tx.Rollback())
}

// TestLDAPInviteRoleOnCreation covers M17-02 R4: an invite supplies the role
// of a newly created LDAP account when no directory mapping applies.
func TestLDAPInviteRoleOnCreation(t *testing.T) {
	const dn = "uid=newbie,ou=people,dc=example,dc=com"
	db := openTestDB(t)
	dir := &fakeLDAPDir{user: testLDAPUser(dn)}
	srv := newLDAPTestServer(t, db, dir)
	token := createInviteForTest(t, db, types.RoleUser, time.Time{})

	cookie, state := ldapBeginForm(t, srv, token)
	rec := ldapPostForm(t, srv, cookie, state, "newbie", "pw")
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(types.Credential{
		Type: types.LDAPCredential, ScopedID: dn,
	})
	require.NoError(t, err)
	require.NotEmpty(t, accountID)
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "the invite supplies the role on creation")
	invites, err := tx.ListInvites()
	require.NoError(t, err)
	require.Len(t, invites, 1)
	assert.Equal(t, accountID, invites[0].UsedBy)
}

// TestLDAPLoginRespNotLeakingDirectoryErrors covers M17-02 R5's error rule:
// the response shows a generic directory/credentials message and never the
// directory's own error text, and a missing or wrong state is refused before
// any bind.
func TestLDAPLoginRespNotLeakingDirectoryErrors(t *testing.T) {
	const secretDetail = "secret-directory-error-42"
	db := openTestDB(t)
	dir := &fakeLDAPDir{err: errors.New("ldap: " + secretDetail)}
	srv := newLDAPTestServer(t, db, dir)

	// Missing state cookie: 400, no directory call.
	rec := ldapPostForm(t, srv, nil, "whatever", "alice", "pw")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, 0, dir.calls)

	// Wrong state value: 400, no directory call.
	cookie, _ := ldapBeginForm(t, srv, "")
	rec = ldapPostForm(t, srv, cookie, "not-the-state", "alice", "pw")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, 0, dir.calls)

	// Empty password: generic credentials message, no directory call.
	cookie, state := ldapBeginForm(t, srv, "")
	rec = ldapPostForm(t, srv, cookie, state, "alice", "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, 0, dir.calls)
	assert.Contains(t, rec.Body.String(), "invalid username or password")
	assert.NotContains(t, rec.Body.String(), secretDetail)
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))

	// Directory outage: generic message, no directory text, no session.
	cookie, state = ldapBeginForm(t, srv, "")
	rec = ldapPostForm(t, srv, cookie, state, "alice", "pw")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Contains(t, rec.Body.String(), "login directory is unavailable")
	assert.NotContains(t, rec.Body.String(), secretDetail)
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))
	assert.Equal(t, 1, dir.calls)
}

// TestLDAPProviderListedOnLoginAndSignup covers Step 5's button surface: a
// registered LDAP provider appears in the shell bootstrap provider list and
// on the invite signup page with its LDAP label and /login/ldap link (the
// shell renders these generically from bootstrap.providers).
func TestLDAPProviderListedOnLoginAndSignup(t *testing.T) {
	db := openTestDB(t)
	dir := &fakeLDAPDir{user: testLDAPUser("uid=alice,ou=people,dc=example,dc=com")}
	srv := newLDAPTestServer(t, db, dir)
	token := createInviteForTest(t, db, types.RoleUser, time.Time{})

	rec := withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "Continue with LDAP")
	assert.Contains(t, body, `href="/login/ldap?invite=`+token+`"`)

	boot := decodeBootstrap(t, serveHTTP(t, srv, shellBootstrapRequest("192.0.2.20:5555")))
	providers, ok := boot["providers"].([]any)
	require.True(t, ok, "bootstrap must carry a providers array: %v", boot["providers"])
	require.Len(t, providers, 1)
	entry, ok := providers[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "ldap", entry["type"])
	assert.Equal(t, "LDAP", entry["label"])
}

// TestLDAPAdminMappingUI covers M17-02 R5's admin surface: add, confirm and
// remove mappings through /admin/ldap, with audit rows, CSRF enforcement and
// admin-only access.
func TestLDAPAdminMappingUI(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)

	// A non-admin cannot view or mutate the page.
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	rec := withCookie(t, srv, "GET", "/admin/ldap", userCookie)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/ldap/mappings",
		url.Values{"group": {"staff"}, "role": {"user"}}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, auditRows(t, db))

	// CSRF is required.
	rec = serveHTTP(t, srv, formRequest(t, "/admin/ldap/mappings",
		url.Values{"group": {"staff"}, "role": {"user"}}, adminCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, auditRows(t, db))

	// Add a user mapping and an admin mapping.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/ldap/mappings",
		url.Values{"group": {"staff"}, "role": {"user"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/ldap/mappings",
		url.Values{"group": {"cn=ops,ou=groups,dc=example,dc=com"}, "role": {"admin"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	// The page lists both; the admin row is pending and offers confirmation.
	rec = withCookie(t, srv, "GET", "/admin/ldap", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "staff")
	assert.Contains(t, body, "cn=ops,ou=groups,dc=example,dc=com")
	assert.Contains(t, body, "pending confirmation")
	assert.Contains(t, body, "/admin/ldap/mappings/confirm")

	// Confirming the admin mapping records confirmedBy/At and audits it.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/ldap/mappings/confirm",
		url.Values{"group": {"cn=ops,ou=groups,dc=example,dc=com"}, "role": {"admin"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	tx, err := db.Begin()
	require.NoError(t, err)
	mappings, err := tx.GroupRoleMappings()
	require.NoError(t, err)
	require.Len(t, mappings, 2)
	foundConfirmed := false
	for _, m := range mappings {
		if m.Group == "cn=ops,ou=groups,dc=example,dc=com" && m.Role == types.RoleAdmin {
			foundConfirmed = m.ConfirmedAt != nil && m.ConfirmedBy == "id_root"
		}
	}
	require.NoError(t, tx.Rollback())
	assert.True(t, foundConfirmed, "confirmation must record time and admin")

	// Confirming a non-admin mapping is refused.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/ldap/mappings/confirm",
		url.Values{"group": {"staff"}, "role": {"user"}}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Removing a mapping deletes only that pair and audits it.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/ldap/mappings/delete",
		url.Values{"group": {"staff"}, "role": {"user"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err = db.Begin()
	require.NoError(t, err)
	mappings, err = tx.GroupRoleMappings()
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.Len(t, mappings, 1)

	actions := map[string]int{}
	for _, row := range auditRows(t, db) {
		actions[row.Action]++
	}
	assert.Equal(t, 2, actions[auditActionLDAPMappingAdd])
	assert.Equal(t, 1, actions[auditActionLDAPMappingConfirm])
	assert.Equal(t, 1, actions[auditActionLDAPMappingRemove])
}
