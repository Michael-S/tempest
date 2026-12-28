package servermain

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// withTx runs f in a transaction that is rolled back unless f commits it. The
// in-memory test database gives each connection its own tables, so no test may
// hold a transaction open while the server opens another one.
func withTx(t *testing.T, db database.DB, f func(tx database.Tx)) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	f(tx)
}

// addTestEmailAccount creates an account with a verified login email, which is
// the source of organization membership.
func addTestEmailAccount(t *testing.T, db database.DB, id types.AccountID, email string) types.Credential {
	t.Helper()
	cred := types.Credential{Type: types.EmailCredential, ScopedID: email}
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.AddAccount(database.NewAccount{
			ID:      id,
			Role:    types.RoleUser,
			Profile: testProfile(t),
		}))
		require.NoError(t, tx.AddCredential(database.NewCredential{
			AccountID:  id,
			Login:      true,
			Credential: cred,
		}))
		require.NoError(t, tx.Commit())
	})
	return cred
}

// orgFixture seeds Alice (owner + org member), Bob (outsider) and grain123.
// policy controls whether the organization disallows outside collaboration.
func orgFixture(t *testing.T, db database.DB, policy bool) database.Org {
	t.Helper()
	org := database.Org{
		ID:                           "org1",
		Name:                         "Example Inc",
		Domain:                       "example.com",
		DisallowOutsideCollaboration: policy,
		CreatedAt:                    time.Now(),
	}
	withTx(t, db, func(tx database.Tx) {
		addTestAccount(t, tx, "id_alice")
		require.NoError(t, tx.AddCredential(database.NewCredential{
			AccountID:  "id_alice",
			Login:      true,
			Credential: types.Credential{Type: types.DevCredential, ScopedID: "alice"},
		}))
		addTestGrain(t, tx, "grain123", "id_alice")
		addTestAccount(t, tx, "id_bob")
		require.NoError(t, tx.AddCredential(database.NewCredential{
			AccountID:  "id_bob",
			Login:      true,
			Credential: types.Credential{Type: types.DevCredential, ScopedID: "bob"},
		}))
		require.NoError(t, tx.CreateOrg(org))
		// Alice joined from her verified email; Bob did not.
		_, err := tx.SyncOrgMembership("id_alice", "alice@example.com", time.Now())
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	})
	return org
}

func aliceCred() types.Credential {
	return types.Credential{Type: types.DevCredential, ScopedID: "alice"}
}

func bobCred() types.Credential {
	return types.Credential{Type: types.DevCredential, ScopedID: "bob"}
}

func isMember(t *testing.T, db database.DB, orgID string, account types.AccountID) bool {
	t.Helper()
	member := false
	withTx(t, db, func(tx database.Tx) {
		var err error
		member, err = tx.IsOrgMember(orgID, account)
		require.NoError(t, err)
	})
	return member
}

func setPolicy(t *testing.T, db database.DB, orgID string, policy bool) {
	t.Helper()
	withTx(t, db, func(tx database.Tx) {
		org, err := tx.OrgByID(orgID)
		require.NoError(t, err)
		org.DisallowOutsideCollaboration = policy
		require.NoError(t, tx.UpdateOrg(org))
		require.NoError(t, tx.Commit())
	})
}

// TestDomainAutoMembershipOnLogin covers R2 on the login path: startSession is
// the single funnel for every login and syncs membership from verified email
// credentials, so an account created before the org existed joins on its next
// login.
func TestDomainAutoMembershipOnLogin(t *testing.T) {
	db := openTestDB(t)
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.CreateOrg(database.Org{
			ID:        "org1",
			Name:      "Example Inc",
			Domain:    "example.com",
			CreatedAt: time.Now(),
		}))
		require.NoError(t, tx.Commit())
	})

	cred := addTestEmailAccount(t, db, "id_alice", "alice@example.com")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	// Not a member before logging in.
	assert.False(t, isMember(t, db, "org1", "id_alice"))

	req := httptest.NewRequest("POST", "http://example.com/login/email", nil)
	_, _, err := srv.startSession(req, cred)
	require.NoError(t, err)

	assert.True(t, isMember(t, db, "org1", "id_alice"),
		"a login at the org domain joins the org")

	// Removing the member then logging in again must not re-add them.
	withTx(t, db, func(tx database.Tx) {
		removed, err := tx.RemoveOrgMember("org1", "id_alice", time.Now())
		require.NoError(t, err)
		require.True(t, removed)
		require.NoError(t, tx.Commit())
	})

	_, _, err = srv.startSession(req, cred)
	require.NoError(t, err)
	assert.False(t, isMember(t, db, "org1", "id_alice"),
		"the next login must not undo an admin's removal")
}

// TestMembershipBackfill covers R2's startup pass: accounts that already had a
// verified email when the org was defined are members after the next start.
func TestMembershipBackfill(t *testing.T) {
	db := openTestDB(t)
	addTestEmailAccount(t, db, "id_alice", "alice@example.com")
	addTestEmailAccount(t, db, "id_bob", "bob@other.example")

	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.CreateOrg(database.Org{
			ID:        "org1",
			Name:      "Example Inc",
			Domain:    "example.com",
			CreatedAt: time.Now(),
		}))
		require.NoError(t, tx.Commit())
	})

	n, err := backfillOrgMembership(db)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	assert.True(t, isMember(t, db, "org1", "id_alice"))
	assert.False(t, isMember(t, db, "org1", "id_bob"))
}

// addGrant drives UiView.Controller.addGrant as the calling credential.
func addGrant(t *testing.T, db database.DB, cred types.Credential, grantee string) error {
	t.Helper()
	ctrl := grantsController(t, db, cred)
	defer ctrl.Release()
	fut, rel := ctrl.AddGrant(context.Background(), func(p external.UiView_Controller_addGrant_Params) error {
		if err := p.SetGrantee(grantee); err != nil {
			return err
		}
		perms, err := p.NewPermissions(1)
		if err != nil {
			return err
		}
		perms.Set(0, true)
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

// TestOutsideCollaborationBlocksGrant covers R3's CanShareWith/CanCreateGrant:
// the owner's org disallows outside collaboration and the grantee is not a
// member, so the grant is refused and nothing is stored.
func TestOutsideCollaborationBlocksGrant(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, true)

	err := addGrant(t, db, aliceCred(), "id_bob")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not allow sharing outside Example Inc")

	withTx(t, db, func(tx database.Tx) {
		grants, err := tx.GrantsForGrain("grain123")
		require.NoError(t, err)
		assert.Empty(t, grants)
	})
}

// TestOutsideCollaborationBlocksLinkCreation covers the link half of R3: a
// bearer link cannot be bounded to members, so an outside-collaboration org
// refuses to mint one at all.
func TestOutsideCollaborationBlocksLinkCreation(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, true)

	withTx(t, db, func(tx database.Tx) {
		_, err := makeSharingToken(tx, "id_alice", "grain123", []bool{true}, "leak", 0)
		require.Error(t, err)
		var outside *OutsideCollaborationError
		require.True(t, errors.As(err, &outside), "the error must be typed")
		assert.Equal(t, "Example Inc", outside.OrgName)
		assert.Contains(t, err.Error(), "does not allow sharing outside Example Inc")
	})
}

// TestOutsideCollaborationBlocksLinkRedemption covers the authoritative check
// (R3/CanRedeemLink): a link minted while the policy was off stops working when
// the policy is switched on, because Restore checks the redeemer server-side.
func TestOutsideCollaborationBlocksLinkRedemption(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, false)
	token := mintTestToken(t, db, "grain123", []bool{true}, "before the policy")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	// Turn the policy on after the link exists.
	setPolicy(t, db, "org1", true)

	err := restoreSharingToken(t, srv, store, bobCred(), token)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not allow sharing outside Example Inc")

	// Nothing was attached to Bob.
	withTx(t, db, func(tx database.Tx) {
		_, err := tx.AccountGrainPermissions("id_bob", "grain123")
		assert.ErrorIs(t, err, database.ErrNoGrant)
	})
}

// TestOutsideCollaborationBlocksAnonymous covers R4: a guest identity is never
// a member, so redemption is refused with a message that tells it to log in.
func TestOutsideCollaborationBlocksAnonymous(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, false)
	token := mintTestToken(t, db, "grain123", []bool{true}, "before the policy")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	anonCred := types.Credential{Type: types.AnonymousCredential, ScopedID: tokenutil.Gen128Base64()}
	withTx(t, db, func(tx database.Tx) {
		org, err := tx.OrgByID("org1")
		require.NoError(t, err)
		org.DisallowOutsideCollaboration = true
		require.NoError(t, tx.UpdateOrg(org))
		require.NoError(t, tx.AddAnonymousAccount("id_guest", testProfile(t), anonCred))
		require.NoError(t, tx.Commit())
	})

	err := restoreSharingToken(t, srv, store, anonCred, token)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not allow sharing outside Example Inc")
	assert.Contains(t, err.Error(), "log in to continue")
}

// TestSameOrgSharingAllowed covers the positive side of the policy: members of
// the same org may grant and may redeem a link that predates the policy.
// Minting a new link stays refused, because a link has no bounded recipient.
func TestSameOrgSharingAllowed(t *testing.T) {
	db := openTestDB(t)
	orgFixture(t, db, false)
	token := mintTestToken(t, db, "grain123", []bool{true}, "inside the org")

	withTx(t, db, func(tx database.Tx) {
		_, err := tx.SyncOrgMembership("id_bob", "bob@example.com", time.Now())
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	})
	setPolicy(t, db, "org1", true)

	require.NoError(t, addGrant(t, db, aliceCred(), "id_bob"))

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	require.NoError(t, restoreSharingToken(t, srv, store, bobCred(), token))

	withTx(t, db, func(tx database.Tx) {
		perms, err := tx.AccountGrainPermissions("id_bob", "grain123")
		require.NoError(t, err)
		assert.Equal(t, []bool{true}, perms)
	})
}

// TestBrandingServed covers R5's routes: /org/logo and /org/splash are public,
// resolve the org by id or domain, and serve the stored PNG; a missing image
// or unknown org is 404.
func TestBrandingServed(t *testing.T) {
	oldDir := orgsDir
	orgsDir = t.TempDir()
	t.Cleanup(func() { orgsDir = oldDir })

	db := openTestDB(t)
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.CreateOrg(database.Org{
			ID:        "org1",
			Name:      "Example Inc",
			Domain:    "example.com",
			CreatedAt: time.Now(),
		}))
		require.NoError(t, tx.Commit())
	})

	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := 0; x < 4; x++ {
		for y := 0; y < 4; y++ {
			img.Set(x, y, color.RGBA{R: 200, A: 255})
		}
	}
	require.NoError(t, writeOrgImage("org1/logo.png", fitImage(img, orgLogoMaxW, orgLogoMaxH)))
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.SetOrgLogo("org1", "org1/logo.png"))
		require.NoError(t, tx.Commit())
	})

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	for _, path := range []string{
		"/org/logo?org=org1",
		"/org/logo?org=Example.com",
	} {
		rec := withCookie(t, srv, "GET", path, nil)
		assert.Equal(t, http.StatusOK, rec.Code, path)
		assert.Equal(t, "image/png", rec.Header().Get("Content-Type"), path)
		_, err := png.Decode(bytes.NewReader(rec.Body.Bytes()))
		assert.NoError(t, err, "the served body must be a PNG: %s", path)
	}

	// No splash uploaded.
	rec := withCookie(t, srv, "GET", "/org/splash?org=org1", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Unknown org.
	rec = withCookie(t, srv, "GET", "/org/logo?org=nope", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestAdminOrgLifecycle covers the admin surfaces end to end: create (with an
// audit row), view, update the policy, remove a member and delete. It also
// proves the routes are CSRF-protected by using the adminForm helper.
func TestAdminOrgLifecycle(t *testing.T) {
	db, srv, admin := newAdminServer(t)

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs", url.Values{
		"name":   {"Example Inc"},
		"domain": {"Example.COM"},
	}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	loc := rec.Header().Get("Location")
	require.True(t, strings.HasPrefix(loc, "/admin/orgs/"), loc)
	orgID := strings.TrimPrefix(loc, "/admin/orgs/")

	withTx(t, db, func(tx database.Tx) {
		org, err := tx.OrgByID(orgID)
		require.NoError(t, err)
		assert.Equal(t, "example.com", org.Domain)
	})

	// Give the org a member to remove.
	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.AddAccount(database.NewAccount{
			ID:      "id_member",
			Role:    types.RoleUser,
			Profile: testProfile(t),
		}))
		require.NoError(t, tx.AddCredential(database.NewCredential{
			AccountID: "id_member",
			Login:     true,
			Credential: types.Credential{
				Type:     types.EmailCredential,
				ScopedID: "member@example.com",
			},
		}))
		_, err := tx.SyncOrgMembership("id_member", "member@example.com", time.Now())
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	})

	rec = withCookie(t, srv, "GET", "/admin/orgs/"+orgID, admin)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Example Inc")
	assert.Contains(t, rec.Body.String(), "member@example.com")

	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs/"+orgID, url.Values{
		"name":                         {"Example Corp"},
		"domain":                       {"example.com"},
		"tosUrl":                       {"https://example.com/tos"},
		"privacyUrl":                   {"https://example.com/privacy"},
		"disallowOutsideCollaboration": {"on"},
	}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	withTx(t, db, func(tx database.Tx) {
		org, err := tx.OrgByID(orgID)
		require.NoError(t, err)
		assert.Equal(t, "Example Corp", org.Name)
		assert.True(t, org.DisallowOutsideCollaboration)
		assert.Equal(t, "https://example.com/tos", org.TOSURL)
	})

	rec = serveHTTP(t, srv, adminForm(t, srv,
		"/admin/orgs/"+orgID+"/members/id_member/remove", url.Values{}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.False(t, isMember(t, db, orgID, "id_member"))

	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/orgs/"+orgID+"/delete",
		url.Values{}, admin))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	withTx(t, db, func(tx database.Tx) {
		_, err := tx.OrgByID(orgID)
		assert.ErrorIs(t, err, database.ErrNoSuchOrg)
	})

	actions := map[string]bool{}
	for _, row := range auditRows(t, db) {
		actions[row.Action] = true
	}
	for _, want := range []string{
		auditActionOrgCreate, auditActionOrgUpdate,
		auditActionOrgMemberRemove, auditActionOrgDelete,
	} {
		assert.True(t, actions[want], "missing audit action %s", want)
	}
}

// TestOrgRoutesRequireAdmin keeps the new admin surfaces behind requireAdmin.
func TestOrgRoutesRequireAdmin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	userCookie, _ := loginDev(t, srv, "plainuser", "")

	for _, tc := range []struct {
		method, path string
	}{
		{"GET", "/admin/orgs"},
		{"POST", "/admin/orgs"},
		{"GET", "/admin/orgs/org1"},
		{"POST", "/admin/orgs/org1/delete"},
	} {
		rec := withCookie(t, srv, tc.method, tc.path, userCookie)
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s %s", tc.method, tc.path)
	}
}

// TestSignupPageShowsBranding covers the R5 signup surface: an invite addressed
// to an org domain renders the org name, logo and terms links.
func TestSignupPageShowsBranding(t *testing.T) {
	oldDir := orgsDir
	orgsDir = t.TempDir()
	t.Cleanup(func() { orgsDir = oldDir })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	withTx(t, db, func(tx database.Tx) {
		require.NoError(t, tx.CreateOrg(database.Org{
			ID:         "org1",
			Name:       "Example Inc",
			Domain:     "example.com",
			TOSURL:     "https://example.com/tos",
			PrivacyURL: "https://example.com/privacy",
			CreatedAt:  time.Now(),
		}))
		require.NoError(t, tx.SetOrgLogo("org1", "org1/logo.png"))
		require.NoError(t, tx.CreateInvite(database.Invite{
			TokenHash: tokenutil.HashToken("tok"),
			Role:      types.RoleUser,
			Email:     "newcomer@example.com",
			CreatedAt: time.Now(),
		}))
		require.NoError(t, tx.Commit())
	})
	require.NoError(t, writeOrgImage("org1/logo.png", image.NewRGBA(image.Rect(0, 0, 2, 2))))

	rec := withCookie(t, srv, "GET", "/signup/tok", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Example Inc")
	assert.Contains(t, body, "/org/logo?org=org1")
	assert.Contains(t, body, "https://example.com/tos")
	assert.Contains(t, body, "https://example.com/privacy")
}
