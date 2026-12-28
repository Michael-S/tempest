package servermain

import (
	"bytes"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// createTestOrg inserts one organization in its own transaction.
func createTestOrg(t *testing.T, db database.DB, id, name, domain string) {
	t.Helper()
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.CreateOrg(database.Org{
			ID:        id,
			Name:      name,
			Domain:    domain,
			CreatedAt: time.Now(),
		}))
		require.NoError(t, tx.Commit())
	})
}

// makeOrgAdmin creates a role-user account and designates it as an org admin
// for orgID. The returned name is its dev-login name.
func makeOrgAdmin(t *testing.T, db database.DB, orgID, id, name, displayName string) string {
	t.Helper()
	addNamedAccount(t, db, types.AccountID(id), types.RoleUser, displayName, name)
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.AddOrgAdmin(orgID, types.AccountID(id), time.Now()))
		require.NoError(t, tx.Commit())
	})
	return name
}

// orgBrandingForm builds a multipart POST carrying a tiny PNG and the session
// CSRF token, as the logo/splash upload form does.
func orgBrandingForm(t *testing.T, srv *server, path string, cookie *http.Cookie) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	require.NoError(t, mw.WriteField("csrf", csrfFor(t, srv, cookie)))
	fw, err := mw.CreateFormFile("image", "logo.png")
	require.NoError(t, err)
	require.NoError(t, png.Encode(fw, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	require.NoError(t, mw.Close())
	req := httptest.NewRequest("POST", "http://example.com"+path, &body)
	req.Host = "example.com"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(cookie)
	return req
}

// TestOrgAdminCanEditOnlyOwnOrgBrandingAndPolicy covers M17-25 R2/R3 for the
// positive half: an org admin can edit the policy, terms links and branding of
// their organization, but name/domain changes are ignored for them.
func TestOrgAdminCanEditOnlyOwnOrgBrandingAndPolicy(t *testing.T) {
	oldDir := orgsDir
	orgsDir = t.TempDir()
	t.Cleanup(func() { orgsDir = oldDir })

	db := openTestDB(t)
	orgFixture(t, db, false)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	name := makeOrgAdmin(t, db, "org1", "id_olga", "olga", "Olga")
	cookie, _ := loginDev(t, srv, name, "")

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs/org1", url.Values{
		"name":                         {"Hacked Name"},
		"domain":                       {"hacked.example"},
		"tosUrl":                       {"https://example.com/new-tos"},
		"privacyUrl":                   {"https://example.com/new-privacy"},
		"disallowOutsideCollaboration": {"on"},
	}, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)

	withTx(t, db, func(tx database.Tx) {
		org, err := tx.OrgByID("org1")
		require.NoError(t, err)
		assert.Equal(t, "Example Inc", org.Name, "an org admin cannot rename the organization")
		assert.Equal(t, "example.com", org.Domain, "an org admin cannot change the domain")
		assert.Equal(t, "https://example.com/new-tos", org.TOSURL)
		assert.Equal(t, "https://example.com/new-privacy", org.PrivacyURL)
		assert.True(t, org.DisallowOutsideCollaboration)
	})

	rec = serveHTTP(t, srv, orgBrandingForm(t, srv, "/admin/orgs/org1/logo", cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	withTx(t, db, func(tx database.Tx) {
		org, err := tx.OrgByID("org1")
		require.NoError(t, err)
		assert.NotEmpty(t, org.LogoPath, "an org admin may upload branding")
	})
}

// TestOrgAdminCannotChangeServerRoleOrOtherOrg covers M17-25 R2/R3's negative
// half: an org admin cannot touch another organization, create/delete
// organizations, designate org admins, change server roles, or view audit
// entries outside their organization.
func TestOrgAdminCannotChangeServerRoleOrOtherOrg(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, false)
	createTestOrg(t, db, "org2", "Other Org", "other.example")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	name := makeOrgAdmin(t, db, "org1", "id_olga", "olga", "Olga")
	cookie, _ := loginDev(t, srv, name, "")
	addNamedAccount(t, db, "id_target", types.RoleUser, "Target", "target")

	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/admin/orgs/org2", http.StatusForbidden},
		{"POST", "/admin/orgs/org2", http.StatusForbidden},
		{"POST", "/admin/orgs/org2/delete", http.StatusForbidden},
		{"POST", "/admin/orgs", http.StatusForbidden},
		{"POST", "/admin/orgs/org1/delete", http.StatusForbidden},
		{"POST", "/admin/orgs/org1/admins", http.StatusForbidden},
		{"POST", "/admin/orgs/org1/admins/id_target/remove", http.StatusForbidden},
		{"POST", "/admin/users/id_target/role", http.StatusForbidden},
		{"POST", "/admin/users/id_target/disable", http.StatusForbidden},
		{"GET", "/admin/settings", http.StatusForbidden},
		{"POST", "/admin/apps/install-url", http.StatusForbidden},
	} {
		var rec *httptest.ResponseRecorder
		if tc.method == "POST" {
			rec = serveHTTP(t, srv, adminForm(t, srv, tc.path,
				url.Values{"role": {"admin"}}, cookie))
		} else {
			rec = withCookie(t, srv, tc.method, tc.path, cookie)
		}
		assert.Equal(t, tc.want, rec.Code, "%s %s", tc.method, tc.path)
	}

	// Their own organization page is available and their own org is listed,
	// but another org is not.
	rec := withCookie(t, srv, "GET", "/admin/orgs", cookie)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Example Inc")
	assert.NotContains(t, body, "Other Org")

	// Audit rows scoped to another organization are hidden from the org
	// admin's audit view, while their own org's rows appear.
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.WriteAudit(database.AuditEntry{
			At: time.Now(), Action: auditActionOrgUpdate, OrgID: "org1",
			Target: "org1", Detail: "own org row",
		}))
		require.NoError(t, tx.WriteAudit(database.AuditEntry{
			At: time.Now(), Action: auditActionOrgUpdate, OrgID: "org2",
			Target: "org2", Detail: "other org row",
		}))
		require.NoError(t, tx.Commit())
	})
	rec = withCookie(t, srv, "GET", "/admin/audit", cookie)
	require.Equal(t, http.StatusOK, rec.Code)
	auditBody := rec.Body.String()
	assert.Contains(t, auditBody, "own org row")
	assert.NotContains(t, auditBody, "other org row")

	// The server role of the org admin is unchanged.
	withTx(t, db, func(tx database.Tx) {
		role, err := tx.AccountRole("id_olga")
		require.NoError(t, err)
		assert.Equal(t, types.RoleUser, role)
	})
}

// TestOrgAdminMembershipRemovalAndReaddition covers M17-25 R3/R4: an org
// admin can remove a member and re-add a removed member whose verified email
// still matches the org domain, and re-adding restores membership without
// touching grains or accounts.
func TestOrgAdminMembershipRemovalAndReaddition(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, false)
	addTestEmailAccount(t, db, "id_dave", "dave@example.com")
	withTx(t, db, func(tx database.Tx) {
		_, err := tx.SyncOrgMembership("id_dave", "dave@example.com", time.Now())
		require.NoError(t, err)
		addTestGrain(t, tx, "grain_dave", "id_dave")
		require.NoError(t, tx.Commit())
	})
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	name := makeOrgAdmin(t, db, "org1", "id_olga", "olga", "Olga")
	cookie, _ := loginDev(t, srv, name, "")
	require.True(t, isMember(t, db, "org1", "id_dave"))

	rec := serveHTTP(t, srv, adminForm(t, srv,
		"/admin/orgs/org1/members/id_dave/remove", url.Values{}, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.False(t, isMember(t, db, "org1", "id_dave"))

	rec = serveHTTP(t, srv, adminForm(t, srv,
		"/admin/orgs/org1/members/id_dave/readd", url.Values{}, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.True(t, isMember(t, db, "org1", "id_dave"))

	withTx(t, db, func(tx database.Tx) {
		grains, err := tx.GrainsOwnedBy("id_dave")
		require.NoError(t, err)
		assert.Len(t, grains, 1, "membership changes must not delete grains")
	})
}

// TestServerAdminRetainsFullOrgAccess covers M17-25 R1/R3: a server admin can
// see and edit every organization, designate and remove org admins, and
// delete organizations even when org admins exist.
func TestServerAdminRetainsFullOrgAccess(t *testing.T) {
	db, srv, admin := newAdminServer(t)
	orgFixture(t, db, false)
	createTestOrg(t, db, "org2", "Other Org", "other.example")
	addNamedAccount(t, db, "id_olga", types.RoleUser, "Olga", "olga")

	rec := withCookie(t, srv, "GET", "/admin/orgs", admin)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Example Inc")
	assert.Contains(t, body, "Other Org")

	// Designate an org admin, then confirm the designation exists.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs/org1/admins",
		url.Values{"accountId": {"id_olga"}}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	withTx(t, db, func(tx database.Tx) {
		ok, err := tx.IsOrgAdmin("org1", "id_olga")
		require.NoError(t, err)
		assert.True(t, ok)
	})

	// Server admin can edit another organization's identity fields.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs/org2", url.Values{
		"name":   {"Renamed Org"},
		"domain": {"other.example"},
	}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	withTx(t, db, func(tx database.Tx) {
		org, err := tx.OrgByID("org2")
		require.NoError(t, err)
		assert.Equal(t, "Renamed Org", org.Name)
	})

	// Removing the designation leaves the account intact.
	rec = serveHTTP(t, srv, adminForm(t, srv,
		"/admin/orgs/org1/admins/id_olga/remove", url.Values{}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	withTx(t, db, func(tx database.Tx) {
		ok, err := tx.IsOrgAdmin("org1", "id_olga")
		require.NoError(t, err)
		assert.False(t, ok)
		_, err = tx.AccountByID("id_olga")
		require.NoError(t, err)
	})

	// Server admin can still delete an organization.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs/org2/delete",
		url.Values{}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	withTx(t, db, func(tx database.Tx) {
		_, err := tx.OrgByID("org2")
		assert.ErrorIs(t, err, database.ErrNoSuchOrg)
	})
}

// TestOrgAdminMutationsAuditedWithScope covers M17-25 R2's audit rule: every
// org mutation records the acting account, the organization id (in
// auditLog.orgId and the detail) and the action.
func TestOrgAdminMutationsAuditedWithScope(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, false)
	addTestEmailAccount(t, db, "id_dave", "dave@example.com")
	withTx(t, db, func(tx database.Tx) {
		_, err := tx.SyncOrgMembership("id_dave", "dave@example.com", time.Now())
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	})
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	name := makeOrgAdmin(t, db, "org1", "id_olga", "olga", "Olga")
	cookie, _ := loginDev(t, srv, name, "")

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs/org1", url.Values{
		"tosUrl":                       {"https://example.com/tos"},
		"disallowOutsideCollaboration": {"on"},
	}, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	rec = serveHTTP(t, srv, adminForm(t, srv,
		"/admin/orgs/org1/members/id_dave/remove", url.Values{}, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	rec = serveHTTP(t, srv, adminForm(t, srv,
		"/admin/orgs/org1/members/id_dave/readd", url.Values{}, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)

	seen := map[string]bool{}
	for _, row := range auditRows(t, db) {
		if row.OrgID == "org1" {
			assert.Equal(t, types.AccountID("id_olga"), row.Actor,
				"org mutation %s must record the org admin as actor", row.Action)
			assert.Contains(t, row.Detail, "org=org1",
				"org mutation %s must record the org in its detail", row.Action)
			seen[row.Action] = true
		}
	}
	for _, want := range []string{
		auditActionOrgUpdate, auditActionOrgMemberRemove, auditActionOrgMemberReadd,
	} {
		assert.True(t, seen[want], "missing org-scoped audit action %s", want)
	}
}
