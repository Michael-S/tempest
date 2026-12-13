package servermain

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// createInviteForTest inserts an invite and returns its plaintext token.
func createInviteForTest(t *testing.T, db database.DB, role types.Role, expires time.Time) string {
	t.Helper()
	token := tokenutil.Gen128Base64()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.CreateInvite(database.Invite{
		TokenHash: tokenutil.HashToken(token),
		Role:      role,
		CreatedAt: time.Now(),
		ExpiresAt: expires,
	}))
	require.NoError(t, tx.Commit())
	return token
}

// adminClient adds an admin account and logs it in, returning its cookie.
func adminClient(t *testing.T, srv *server, name string) *http.Cookie {
	t.Helper()
	cred := types.Credential{Type: types.DevCredential, ScopedID: name}
	addTestAccountWithRole(t, srv.db, types.AccountID("id_"+name), types.RoleAdmin, cred)
	cookie, _ := loginDev(t, srv, name, "")
	return cookie
}

// formRequest builds a url-encoded POST with the root Host and an optional
// session cookie.
func formRequest(t *testing.T, path string, values url.Values, cookie *http.Cookie) *http.Request {
	t.Helper()
	req := httptest.NewRequest("POST", "http://example.com"+path,
		strings.NewReader(values.Encode()))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

// adminForm builds a POST that carries the calling session's CSRF token, as
// the server-rendered admin forms do (M3-07b R6).
func adminForm(t *testing.T, srv *server, path string, values url.Values, cookie *http.Cookie) *http.Request {
	t.Helper()
	values.Set("csrf", csrfFor(t, srv, cookie))
	return formRequest(t, path, values, cookie)
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	name := (session.UserSession{}).CookieName()
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("response carries no %s cookie", name)
	return nil
}

// TestInviteRedeemCreatesAccountWithRole covers M3-02 R3/R5 end to end: the
// invitee posts the signup form, the account gets the invite's role, and the
// response carries a live session.
func TestInviteRedeemCreatesAccountWithRole(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})

	rec := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"alice"}}, nil))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	cookie := sessionCookie(t, rec)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(types.Credential{
		Type:     types.DevCredential,
		ScopedID: "alice",
	})
	require.NoError(t, err)
	require.NotEmpty(t, accountID, "signup must create the dev credential")
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "the role must come from the invite")

	// The cookie is backed by a sessions row, not just a sealed blob.
	var userSess session.UserSession
	readReq := httptest.NewRequest("GET", "/", nil)
	readReq.AddCookie(cookie)
	require.NoError(t, session.ReadCookie(srv.sessionStore, readReq, &userSess))
	row, err := tx.SessionByID(session.IDKey(userSess.SessionID))
	require.NoError(t, err, "signup must create a sessions row")
	assert.False(t, row.Revoked())
	// Release the read transaction before the next request: touchSession
	// writes lastSeenAt, and an open SQLite read transaction blocks it.
	require.NoError(t, tx.Rollback())

	rec = withCookie(t, srv, "GET", "/account/sessions", cookie)
	assert.Equal(t, http.StatusOK, rec.Code)
}

// TestInviteSignupFormRenders covers R8: GET renders plain HTML with the
// role, without needing the shell bundle.
func TestInviteSignupFormRenders(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleAdmin, time.Time{})
	rec := withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "admin")
	assert.Contains(t, rec.Body.String(), `action="/signup/`+token+`"`)
}

// TestInviteSingleUse covers the manual DoD: the same URL fails the second
// time.
func TestInviteSingleUse(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})
	first := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"alice"}}, nil))
	require.Equal(t, http.StatusSeeOther, first.Code, "body: %s", first.Body.String())

	second := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"bob"}}, nil))
	assert.Equal(t, http.StatusGone, second.Code)
	assert.Contains(t, second.Body.String(), "already been used")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(types.Credential{
		Type: types.DevCredential, ScopedID: "bob",
	})
	require.NoError(t, err)
	assert.Empty(t, accountID, "a failed redemption must not create an account")
}

func TestExpiredInviteRejected(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleUser, time.Now().Add(-time.Minute))

	rec := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"alice"}}, nil))
	assert.Equal(t, http.StatusGone, rec.Code)
	assert.Contains(t, rec.Body.String(), "expired")
}

func TestInviteRevokedCannotRedeem(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})
	tx, err := db.Begin()
	require.NoError(t, err)
	deleted, err := tx.RevokeInvite(tokenutil.HashToken(token))
	require.NoError(t, err)
	require.True(t, deleted)
	require.NoError(t, tx.Commit())

	rec := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"alice"}}, nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestInviteExistingCredentialRejected covers R7: signup must not create a
// second account for a credential that already maps to one.
func TestInviteExistingCredentialRejected(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cred := types.Credential{Type: types.DevCredential, ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_existing", types.RoleUser, cred)
	token := createInviteForTest(t, db, types.RoleAdmin, time.Time{})

	rec := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"alice"}}, nil))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "log in instead")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_existing")
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "the existing account must be untouched")
}

// TestAdminInviteRequiresAdmin covers R2's authorization: a visitor/user gets
// 403 from both the page and the mutation, and an admin can create an invite.
func TestAdminInviteRequiresAdmin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	userCookie, _ := loginDev(t, srv, "bob", "") // visitor by default

	rec := withCookie(t, srv, "GET", "/admin/invites", userCookie)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = serveHTTP(t, srv, formRequest(t, "/admin/invites",
		url.Values{"role": {"user"}}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	adminCookie := adminClient(t, srv, "root")
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/invites",
		url.Values{"role": {"user"}, "note": {"for the team"}}, adminCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "http://example.com/signup/")
	assert.Contains(t, rec.Body.String(), "for the team")

	// The listing shows the new invite and its role.
	rec = withCookie(t, srv, "GET", "/admin/invites", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "live")
}

// TestAdminInviteAdminRoleRequiresConfirmation covers R5: an admin invite
// creates an admin, so the form must carry the explicit confirmation.
func TestAdminInviteAdminRoleRequiresConfirmation(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/invites",
		url.Values{"role": {"admin"}}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/invites",
		url.Values{"role": {"admin"}, "confirmAdmin": {"yes"}}, adminCookie))
	require.Equal(t, http.StatusOK, rec.Code)

	// The created invite really carries the admin role.
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	invites, err := tx.ListInvites()
	require.NoError(t, err)
	require.Len(t, invites, 1)
	assert.Equal(t, types.RoleAdmin, invites[0].Role)
}

// TestInviteEmailWithoutSMTPShowsLink covers R4's fallback: the invite is
// created, delivery is reported as unavailable, and the admin still sees the
// one-time link.
func TestInviteEmailWithoutSMTPShowsLink(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/invites",
		url.Values{"role": {"user"}, "email": {"newcomer@example.com"}}, adminCookie))
	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Body.String(), "SMTP is not configured")
	assert.Contains(t, rec.Body.String(), "http://example.com/signup/")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	invites, err := tx.ListInvites()
	require.NoError(t, err)
	require.Len(t, invites, 1)
	assert.Equal(t, "newcomer@example.com", invites[0].Email)
	assert.False(t, invites[0].Used(), "a delivery failure must not consume the invite")
}

// TestAdminRevokeInvite covers R2's revoke route.
func TestAdminRevokeInvite(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	adminCookie := adminClient(t, srv, "root")

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})
	rec := serveHTTP(t, srv, adminForm(t, srv,
		"/admin/invites/"+inviteID(tokenutil.HashToken(token))+"/revoke",
		url.Values{}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)

	signup := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"alice"}}, nil))
	assert.Equal(t, http.StatusNotFound, signup.Code)
}

// TestInviteRoleNotInURL covers the Pitfalls rule: the role is stored in the
// invite row, so changing a query parameter must not change the account's
// role.
func TestInviteRoleNotInURL(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleVisitor, time.Time{})
	rec := serveHTTP(t, srv, formRequest(t, "/signup/"+token+"?role=admin",
		url.Values{"name": {"mallory"}}, nil))
	require.Equal(t, http.StatusSeeOther, rec.Code)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(types.Credential{
		Type: types.DevCredential, ScopedID: "mallory",
	})
	require.NoError(t, err)
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleVisitor, role, "the URL must not be able to escalate the role")
}
