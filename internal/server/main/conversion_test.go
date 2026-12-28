package servermain

import (
	"database/sql"
	"encoding/json"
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

// conversionGuest mints a guest through the shell bootstrap and returns its
// session cookie, CSRF token, account id and sealed session payload.
func conversionGuest(t *testing.T, srv *server) (*http.Cookie, string, types.AccountID, session.UserSession) {
	t.Helper()
	rec := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555"))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := decodeBootstrap(t, rec)
	cookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
	require.NotNil(t, cookie)
	csrf, _ := body["csrf"].(string)
	require.NotEmpty(t, csrf)
	sess := decodeSession(t, srv, cookie)
	accountID := conversionCredentialAccountID(t, srv, sess.Credential)
	require.NotEmpty(t, accountID)
	return cookie, csrf, accountID, sess
}

// conversionCredentialAccountID resolves cred's account in its own short-lived
// read transaction, so no transaction is left open for later requests.
func conversionCredentialAccountID(
	t *testing.T,
	srv *server,
	cred types.Credential,
) types.AccountID {
	t.Helper()
	tx, err := srv.db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	return accountID
}

func conversionRequest(
	t *testing.T,
	srv *server,
	method, path string,
	cookies []*http.Cookie,
	csrf, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	var req *http.Request
	if reader != nil {
		req = httptest.NewRequest(method, "http://example.com"+path, reader)
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, "http://example.com"+path, nil)
	}
	req.Host = "example.com"
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	if csrf != "" {
		req.Header.Set("X-Tempest-CSRF", csrf)
	}
	return serveHTTP(t, srv, req)
}

func decodeConvertIntent(t *testing.T, srv *server, cookie *http.Cookie) session.ConvertIntent {
	t.Helper()
	var intent session.ConvertIntent
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	require.NoError(t, session.ReadCookie(srv.sessionStore, req, &intent))
	return intent
}

func decodePendingConversion(t *testing.T, srv *server, cookie *http.Cookie) session.PendingConversion {
	t.Helper()
	var pending session.PendingConversion
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	require.NoError(t, session.ReadCookie(srv.sessionStore, req, &pending))
	return pending
}

func issueConvertIntent(
	t *testing.T,
	srv *server,
	guestCookie *http.Cookie,
	guestCSRF string,
) *http.Cookie {
	t.Helper()
	rec := conversionRequest(t, srv, http.MethodPost, "/account/convert-intent",
		[]*http.Cookie{guestCookie}, guestCSRF, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	cookie := findResponseCookie(rec, (session.ConvertIntent{}).CookieName())
	require.NotNil(t, cookie, "convert-intent must set the intent cookie")
	assert.Equal(t, int(session.ConversionIntentTTL.Seconds()), cookie.MaxAge)
	assert.True(t, cookie.HttpOnly)
	assert.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
	assert.Equal(t, "/", cookie.Path)
	return cookie
}

func devLoginWithCookies(
	t *testing.T,
	srv *server,
	name string,
	cookies ...*http.Cookie,
) *httptest.ResponseRecorder {
	t.Helper()
	req := devLoginRequest(name, "")
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	return serveHTTP(t, srv, req)
}

func mintPendingCookie(t *testing.T, store session.Store, p session.PendingConversion) *http.Cookie {
	t.Helper()
	value, err := p.Seal(store)
	require.NoError(t, err)
	return &http.Cookie{
		Name:  p.CookieName(),
		Value: value,
	}
}

type conversionPreviewJSON struct {
	Mode   string `json:"mode"`
	Counts struct {
		Grains               int `json:"grains"`
		KeyringEntries       int `json:"keyringEntries"`
		Grants               int `json:"grants"`
		OrgMembers           int `json:"orgMembers"`
		Packages             int `json:"packages"`
		APITokens            int `json:"apiTokens"`
		Activity             int `json:"activity"`
		OngoingNotifications int `json:"ongoingNotifications"`
		PublishedSites       int `json:"publishedSites"`
		Transfers            int `json:"transfers"`
	} `json:"counts"`
	Conflicts []database.MergeConflict `json:"conflicts"`
}

func TestGuestConversionPreservesOwnedGrainAndShare(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_other", types.RoleUser, "Other", "other")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, guestCSRF, guestID, guestSess := conversionGuest(t, srv)

	orgID := "org1"
	now := time.Now()
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain_guest", guestID)
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID:     "grain_guest",
		GranteeID:   "id_other",
		GrantorID:   guestID,
		Permissions: []bool{true, false},
		Note:        "shared by guest",
		CreatedAt:   now,
	}))
	require.NoError(t, tx.CreateOrg(database.Org{
		ID: orgID, Name: "Guest Org", Domain: "guest.example", CreatedAt: now,
	}))
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID: guestID,
		Login:     true,
		Credential: types.Credential{
			Type: types.EmailCredential, ScopedID: "guest@guest.example",
		},
	}))
	_, err = tx.SyncOrgMembership(guestID, "guest@guest.example", now)
	require.NoError(t, err)
	_, err = tx.EnsurePublicID("grain_guest", "", now)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	intentCookie := issueConvertIntent(t, srv, guestCookie, guestCSRF)
	rec := devLoginWithCookies(t, srv, "newbie", guestCookie, intentCookie)
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "/#/account/convert", rec.Header().Get("Location"))
	targetCookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
	require.NotNil(t, targetCookie)
	pendingCookie := findResponseCookie(rec, (session.PendingConversion{}).CookieName())
	require.NotNil(t, pendingCookie)
	assert.Equal(t, int(session.PendingConversionTTL.Seconds()), pendingCookie.MaxAge)
	assert.Equal(t, http.SameSiteStrictMode, pendingCookie.SameSite)
	clearedIntent := findResponseCookie(rec, (session.ConvertIntent{}).CookieName())
	require.NotNil(t, clearedIntent)
	assert.Less(t, clearedIntent.MaxAge, 0, "the intent cookie must be cleared")

	targetSess := decodeSession(t, srv, targetCookie)
	targetID := conversionCredentialAccountID(t, srv, targetSess.Credential)
	pending := decodePendingConversion(t, srv, pendingCookie)
	assert.Equal(t, string(guestID), pending.GuestAccountID)
	assert.Equal(t, string(targetID), pending.TargetAccountID)
	assert.True(t, pending.TargetCreated, "a fresh dev login creates the target")

	previewRec := conversionRequest(t, srv, http.MethodGet, "/account/conversion",
		[]*http.Cookie{targetCookie, pendingCookie}, "", "")
	require.Equal(t, http.StatusOK, previewRec.Code, "body: %s", previewRec.Body.String())
	var preview conversionPreviewJSON
	require.NoError(t, json.Unmarshal(previewRec.Body.Bytes(), &preview))
	assert.Equal(t, "convert", preview.Mode)
	assert.Equal(t, 1, preview.Counts.Grains)
	assert.Equal(t, 1, preview.Counts.KeyringEntries)
	assert.Equal(t, 1, preview.Counts.Grants)
	assert.Equal(t, 1, preview.Counts.OrgMembers)
	assert.Equal(t, 1, preview.Counts.PublishedSites)
	assert.Empty(t, preview.Conflicts)

	confirmRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
		[]*http.Cookie{targetCookie, pendingCookie},
		csrfFor(t, srv, targetCookie), "")
	require.Equal(t, http.StatusOK, confirmRec.Code, "body: %s", confirmRec.Body.String())
	clearedPending := findResponseCookie(confirmRec, (session.PendingConversion{}).CookieName())
	require.NotNil(t, clearedPending)
	assert.Less(t, clearedPending.MaxAge, 0)
	var confirmBody struct {
		OK   bool   `json:"ok"`
		Mode string `json:"mode"`
	}
	require.NoError(t, json.Unmarshal(confirmRec.Body.Bytes(), &confirmBody))
	assert.True(t, confirmBody.OK)
	assert.Equal(t, "convert", confirmBody.Mode)

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	owner, err := tx.GrainOwner("grain_guest")
	require.NoError(t, err)
	assert.Equal(t, targetID, owner)
	perms, err := tx.AccountGrainPermissions("id_other", "grain_guest")
	require.NoError(t, err)
	assert.Equal(t, []bool{true, false}, perms, "the guest's grant must still resolve for the other account")
	member, err := tx.IsOrgMember(orgID, targetID)
	require.NoError(t, err)
	assert.True(t, member)
	sites, err := tx.PublishedSitesForAccount(targetID)
	require.NoError(t, err)
	require.Len(t, sites, 1)
	assert.Equal(t, types.GrainID("grain_guest"), sites[0].GrainID)
	_, err = tx.AccountRole(guestID)
	assert.ErrorIs(t, err, database.ErrNoSuchAccount)
	audit, found, err := tx.LatestAuditForAction("account.convert")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, targetID, audit.Actor)
	assert.Equal(t, string(guestID), audit.Target)
	assert.Equal(t, "grains=1 keyring=1 grants=1 orgs=1 packages=0 conflicts=0", audit.Detail)
	require.NoError(t, tx.Rollback())

	// The old guest cookie is rejected and its session is no longer live.
	oldRec := withCookie(t, srv, "GET", "/account/sessions", guestCookie)
	assert.Equal(t, http.StatusUnauthorized, oldRec.Code)
	clearedGuest := findResponseCookie(oldRec, (session.UserSession{}).CookieName())
	require.NotNil(t, clearedGuest)
	assert.Less(t, clearedGuest.MaxAge, 0)
	_, live, err := srv.sessionValidator.Valid(session.IDKey(guestSess.SessionID))
	require.NoError(t, err)
	assert.False(t, live)
}

func TestGuestMergeMovesGrantsWithoutDuplicates(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_target", types.RoleUser, "Target", "target")
	addNamedAccount(t, db, "id_other", types.RoleUser, "Other", "other")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, guestCSRF, guestID, _ := conversionGuest(t, srv)
	now := time.Now()
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "grain123", GranteeID: guestID, GrantorID: "id_alice",
		Permissions: []bool{true, false}, Note: "guest note", CreatedAt: now,
	}))
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "grain123", GranteeID: "id_target", GrantorID: "id_alice",
		Permissions: []bool{false, true}, Note: "target note", CreatedAt: now.Add(time.Hour),
	}))
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "grain123", GranteeID: "id_other", GrantorID: guestID,
		Permissions: []bool{true}, Note: "guest outgoing", CreatedAt: now,
	}))
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "grain123", GranteeID: "id_target", GrantorID: guestID,
		Permissions: []bool{true}, Note: "self grant", CreatedAt: now,
	}))
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "grain123", GranteeID: guestID, GrantorID: guestID,
		Permissions: []bool{true}, Note: "both guest", CreatedAt: now,
	}))
	require.NoError(t, tx.Commit())

	intentCookie := issueConvertIntent(t, srv, guestCookie, guestCSRF)
	rec := devLoginWithCookies(t, srv, "target", guestCookie, intentCookie)
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "/#/account/convert", rec.Header().Get("Location"))
	targetCookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
	pendingCookie := findResponseCookie(rec, (session.PendingConversion{}).CookieName())
	require.NotNil(t, targetCookie)
	require.NotNil(t, pendingCookie)
	pending := decodePendingConversion(t, srv, pendingCookie)
	assert.False(t, pending.TargetCreated, "the target account pre-existed")

	previewRec := conversionRequest(t, srv, http.MethodGet, "/account/conversion",
		[]*http.Cookie{targetCookie, pendingCookie}, "", "")
	require.Equal(t, http.StatusOK, previewRec.Code)
	var preview conversionPreviewJSON
	require.NoError(t, json.Unmarshal(previewRec.Body.Bytes(), &preview))
	assert.Equal(t, "merge", preview.Mode)
	assert.Equal(t, 1, preview.Counts.Grants)
	require.Len(t, preview.Conflicts, 1)
	assert.Equal(t, types.GrainID("grain123"), preview.Conflicts[0].GrainID)
	assert.Equal(t, []string{"grant"}, preview.Conflicts[0].Kinds)

	confirmRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
		[]*http.Cookie{targetCookie, pendingCookie},
		csrfFor(t, srv, targetCookie), "")
	require.Equal(t, http.StatusOK, confirmRec.Code, "body: %s", confirmRec.Body.String())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	grants, err := tx.GrantsForGrain("grain123")
	require.NoError(t, err)
	require.Len(t, grants, 2, "duplicates and self-grants must be gone")
	var unionGrant, movedGrant *database.Grant
	for i := range grants {
		g := &grants[i]
		if g.GranteeID == "id_target" && g.GrantorID == "id_alice" {
			unionGrant = g
		}
		if g.GranteeID == "id_other" && g.GrantorID == "id_target" {
			movedGrant = g
		}
		assert.NotEqual(t, guestID, g.GranteeID)
		assert.NotEqual(t, guestID, g.GrantorID)
	}
	require.NotNil(t, unionGrant, "the colliding grant must remain for the target")
	assert.Equal(t, []bool{true, true}, unionGrant.Permissions)
	assert.Equal(t, "target note", unionGrant.Note)
	assert.Equal(t, now.Add(time.Hour).Unix(), unionGrant.CreatedAt.Unix())
	require.NotNil(t, movedGrant, "the guest-granted row must move to the target")
	assert.Equal(t, []bool{true}, movedGrant.Permissions)
	role, err := tx.AccountRole("id_target")
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role)
	audit, found, err := tx.LatestAuditForAction("account.merge")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, types.AccountID("id_target"), audit.Actor)
	assert.Equal(t, string(guestID), audit.Target)
	assert.Contains(t, audit.Detail, "grants=1")
}

func TestGuestConversionRequiresAuthenticatedTarget(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_target", types.RoleUser, "Target", "target")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, guestCSRF, guestID, _ := conversionGuest(t, srv)
	targetCookie, _ := loginDev(t, srv, "target", "")
	targetID := conversionCredentialAccountID(t, srv,
		decodeSession(t, srv, targetCookie).Credential)
	require.Equal(t, types.AccountID("id_target"), targetID)

	// No live session: 401.
	rec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm", nil, "", "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// Pending cookie bound to another account is rejected.
	wrongPending := mintPendingCookie(t, srv.sessionStore, session.PendingConversion{
		GuestAccountID:  string(guestID),
		TargetAccountID: "id_other",
		IssuedAt:        time.Now().Unix(),
	})
	rec = conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
		[]*http.Cookie{targetCookie, wrongPending}, csrfFor(t, srv, targetCookie), "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = conversionRequest(t, srv, http.MethodGet, "/account/conversion",
		[]*http.Cookie{targetCookie, wrongPending}, "", "")
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// A non-guest session cannot record an intent, even with a body naming ids.
	rec = conversionRequest(t, srv, http.MethodPost, "/account/convert-intent",
		[]*http.Cookie{targetCookie}, csrfFor(t, srv, targetCookie),
		`{"guestAccountId":"forged","targetAccountId":"forged"}`)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	var errBody map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Equal(t, "only guest sessions can be converted", errBody["error"])
	assert.Nil(t, findResponseCookie(rec, (session.ConvertIntent{}).CookieName()))

	// A guest's intent never trusts a client-supplied guest id.
	rec = conversionRequest(t, srv, http.MethodPost, "/account/convert-intent",
		[]*http.Cookie{guestCookie}, guestCSRF,
		`{"guestAccountId":"forged","targetAccountId":"forged"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	intentCookie := findResponseCookie(rec, (session.ConvertIntent{}).CookieName())
	require.NotNil(t, intentCookie)
	intent := decodeConvertIntent(t, srv, intentCookie)
	assert.Equal(t, string(guestID), intent.GuestAccountID)
	assert.NotEqual(t, "forged", intent.GuestAccountID)
}

func TestGuestMergeCannotEscalateRole(t *testing.T) {
	for _, role := range []types.Role{types.RoleUser, types.RoleAdmin} {
		t.Run(string(role), func(t *testing.T) {
			db := openTestDB(t)
			addNamedAccount(t, db, "id_target", role, "Target", "target")
			srv, _ := newTestServer(t, db)
			t.Cleanup(srv.Release)

			guestCookie, guestCSRF, _, _ := conversionGuest(t, srv)
			intentCookie := issueConvertIntent(t, srv, guestCookie, guestCSRF)
			rec := devLoginWithCookies(t, srv, "target", guestCookie, intentCookie)
			require.Equal(t, http.StatusSeeOther, rec.Code)
			targetCookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
			pendingCookie := findResponseCookie(rec, (session.PendingConversion{}).CookieName())
			require.NotNil(t, targetCookie)
			require.NotNil(t, pendingCookie)
			confirmRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
				[]*http.Cookie{targetCookie, pendingCookie},
				csrfFor(t, srv, targetCookie), "")
			require.Equal(t, http.StatusOK, confirmRec.Code, "body: %s", confirmRec.Body.String())

			tx, err := db.Begin()
			require.NoError(t, err)
			defer tx.Rollback()
			got, err := tx.AccountRole("id_target")
			require.NoError(t, err)
			assert.Equal(t, role, got, "merging must never change the target's role")
		})
	}

	t.Run("invite account keeps invite role", func(t *testing.T) {
		db := openTestDB(t)
		srv, _ := newTestServer(t, db)
		t.Cleanup(srv.Release)
		guestCookie, _, guestID, _ := conversionGuest(t, srv)
		token := createInviteForTest(t, db, types.RoleAdmin, time.Time{})

		rec := formRequest(t, "/signup/"+token,
			url.Values{"name": {"invitee"}, "convert": {"1"}}, guestCookie)
		rec2 := serveHTTP(t, srv, rec)
		require.Equal(t, http.StatusSeeOther, rec2.Code, "body: %s", rec2.Body.String())
		targetCookie := sessionCookieFrom(rec2, (session.UserSession{}).CookieName())
		pendingCookie := findResponseCookie(rec2, (session.PendingConversion{}).CookieName())
		require.NotNil(t, targetCookie)
		require.NotNil(t, pendingCookie)
		targetID := conversionCredentialAccountID(t, srv,
			decodeSession(t, srv, targetCookie).Credential)
		tx, err := db.Begin()
		require.NoError(t, err)
		role, err := tx.AccountRole(targetID)
		require.NoError(t, err)
		assert.Equal(t, types.RoleAdmin, role)
		require.NoError(t, tx.Rollback())

		confirmRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
			[]*http.Cookie{targetCookie, pendingCookie},
			csrfFor(t, srv, targetCookie), "")
		require.Equal(t, http.StatusOK, confirmRec.Code)
		tx, err = db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		role, err = tx.AccountRole(targetID)
		require.NoError(t, err)
		assert.Equal(t, types.RoleAdmin, role, "conversion must not change the invite role")
		_, err = tx.AccountRole(guestID)
		assert.ErrorIs(t, err, database.ErrNoSuchAccount)
	})

	t.Run("provider account gets visitor role", func(t *testing.T) {
		db := openTestDB(t)
		srv, _ := newTestServer(t, db)
		t.Cleanup(srv.Release)
		p := &fakeAuthProvider{typ: "fake", result: auth.Result{
			Credential:  types.Credential{Type: "fake", ScopedID: "sub-1"},
			DisplayName: "Fake User",
		}}
		srv.authRegistry.Register(p)
		guestCookie, guestCSRF, guestID, _ := conversionGuest(t, srv)
		intentCookie := issueConvertIntent(t, srv, guestCookie, guestCSRF)

		begin := httptest.NewRequest("GET", "http://example.com/login/fake", nil)
		begin.Host = "example.com"
		begin.AddCookie(guestCookie)
		begin.AddCookie(intentCookie)
		beginRec := serveHTTP(t, srv, begin)
		require.Equal(t, http.StatusFound, beginRec.Code)
		stateCookie := findResponseCookie(beginRec, "tempest-auth-state-fake")
		require.NotNil(t, stateCookie)
		var st session.AuthState
		st.ProviderType = "fake"
		readReq := httptest.NewRequest("GET", "/", nil)
		readReq.AddCookie(stateCookie)
		require.NoError(t, session.ReadCookie(srv.sessionStore, readReq, &st))
		cbRec := serveHTTP(t, srv, callbackReq("fake", st.State, stateCookie))
		require.Equal(t, http.StatusSeeOther, cbRec.Code, "body: %s", cbRec.Body.String())
		assert.Equal(t, "/#/account/convert", cbRec.Header().Get("Location"))
		pendingCookie := findResponseCookie(cbRec, (session.PendingConversion{}).CookieName())
		require.NotNil(t, pendingCookie)
		pending := decodePendingConversion(t, srv, pendingCookie)
		assert.Equal(t, string(guestID), pending.GuestAccountID)
		assert.True(t, pending.TargetCreated)
		targetID := conversionCredentialAccountID(t, srv,
			types.Credential{Type: "fake", ScopedID: "sub-1"})
		require.NotEmpty(t, targetID)
		tx, err := db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		role, err := tx.AccountRole(targetID)
		require.NoError(t, err)
		assert.Equal(t, types.RoleVisitor, role)
	})

	t.Run("plain login without intent leaves guest untouched", func(t *testing.T) {
		db := openTestDB(t)
		srv, _ := newTestServer(t, db)
		t.Cleanup(srv.Release)
		guestCookie, _, guestID, _ := conversionGuest(t, srv)
		tx, err := db.Begin()
		require.NoError(t, err)
		addTestGrain(t, tx, "grain_guest", guestID)
		require.NoError(t, tx.Commit())

		rec := devLoginWithCookies(t, srv, "plain", guestCookie)
		require.Equal(t, http.StatusSeeOther, rec.Code)
		assert.Equal(t, "/", rec.Header().Get("Location"))
		assert.Nil(t, findResponseCookie(rec, (session.PendingConversion{}).CookieName()))
		targetCookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
		targetID := conversionCredentialAccountID(t, srv,
			decodeSession(t, srv, targetCookie).Credential)

		tx, err = db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		owner, err := tx.GrainOwner("grain_guest")
		require.NoError(t, err)
		assert.Equal(t, guestID, owner, "no implicit merge without the CTA/intent")
		assert.NotEqual(t, targetID, owner)
		anon, err := tx.AccountIsAnonymous(guestID)
		require.NoError(t, err)
		assert.True(t, anon)
	})
}

func TestGuestConversionSwitchesSessionAndRejectsOldDesktopSession(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, guestCSRF, guestID, guestSess := conversionGuest(t, srv)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain_guest", guestID)
	require.NoError(t, tx.Commit())

	released := false
	lifecycle := srv.trackCapability(
		capKeys{sessionID: session.IDKey(guestSess.SessionID)},
		"test-guest-session",
		func() { released = true },
	)

	intentCookie := issueConvertIntent(t, srv, guestCookie, guestCSRF)
	rec := devLoginWithCookies(t, srv, "newuser", guestCookie, intentCookie)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	targetCookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
	pendingCookie := findResponseCookie(rec, (session.PendingConversion{}).CookieName())
	require.NotNil(t, targetCookie)
	require.NotNil(t, pendingCookie)

	confirmRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
		[]*http.Cookie{targetCookie, pendingCookie},
		csrfFor(t, srv, targetCookie), "")
	require.Equal(t, http.StatusOK, confirmRec.Code, "body: %s", confirmRec.Body.String())

	// The target cookie reaches authenticated endpoints and sees the moved grain.
	require.Equal(t, http.StatusOK, withCookie(t, srv, "GET", "/account/sessions", targetCookie).Code)
	grainsRec := withCookie(t, srv, "GET", "/shell/api/grains", targetCookie)
	require.Equal(t, http.StatusOK, grainsRec.Code, "body: %s", grainsRec.Body.String())
	assert.Contains(t, grainsRec.Body.String(), "grain_guest")

	// The old guest cookie is rejected and its session/capabilities are gone.
	oldRec := withCookie(t, srv, "GET", "/shell/api/grains", guestCookie)
	assert.Equal(t, http.StatusUnauthorized, oldRec.Code)
	_, live, err := srv.sessionValidator.Valid(session.IDKey(guestSess.SessionID))
	require.NoError(t, err)
	assert.False(t, live)
	assert.True(t, lifecycle.isRevoked(), "guest session capabilities must be revoked")
	assert.True(t, released)
}

func openConversionTriggerDB(t *testing.T) (database.DB, *sql.DB) {
	t.Helper()
	sqlDB, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "conversion.sqlite3"))
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db, sqlDB
}

func TestGuestMergeConflictReportedWithoutPartialCommit(t *testing.T) {
	db, sqlDB := openConversionTriggerDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_target", types.RoleUser, "Target", "target")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, guestCSRF, guestID, _ := conversionGuest(t, srv)
	now := time.Now()
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain_guest", guestID)
	require.NoError(t, tx.AccountKeyring("id_target").AttachGrain("grain_guest", []bool{true, false}))
	require.NoError(t, tx.AccountKeyring(guestID).AttachGrain("grain_guest", []bool{false, true}))
	addTestGrain(t, tx, "grain_alice", "id_alice")
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "grain_alice", GranteeID: guestID, GrantorID: "id_alice",
		Permissions: []bool{true}, Note: "guest", CreatedAt: now,
	}))
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "grain_alice", GranteeID: "id_target", GrantorID: "id_alice",
		Permissions: []bool{false, true}, Note: "target", CreatedAt: now,
	}))
	orgID := "org1"
	require.NoError(t, tx.CreateOrg(database.Org{
		ID: orgID, Name: "Shared Org", Domain: "shared.example", CreatedAt: now,
	}))
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID: guestID, Login: true,
		Credential: types.Credential{Type: types.EmailCredential, ScopedID: "guest@shared.example"},
	}))
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID: "id_target", Login: true,
		Credential: types.Credential{Type: types.EmailCredential, ScopedID: "target@shared.example"},
	}))
	_, err = tx.SyncOrgMembership(guestID, "guest@shared.example", now)
	require.NoError(t, err)
	_, err = tx.SyncOrgMembership("id_target", "target@shared.example", now)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	intentCookie := issueConvertIntent(t, srv, guestCookie, guestCSRF)
	rec := devLoginWithCookies(t, srv, "target", guestCookie, intentCookie)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	targetCookie := sessionCookieFrom(rec, (session.UserSession{}).CookieName())
	pendingCookie := findResponseCookie(rec, (session.PendingConversion{}).CookieName())
	require.NotNil(t, targetCookie)
	require.NotNil(t, pendingCookie)
	csrf := csrfFor(t, srv, targetCookie)

	previewRec := conversionRequest(t, srv, http.MethodGet, "/account/conversion",
		[]*http.Cookie{targetCookie, pendingCookie}, "", "")
	require.Equal(t, http.StatusOK, previewRec.Code, "body: %s", previewRec.Body.String())
	var preview conversionPreviewJSON
	require.NoError(t, json.Unmarshal(previewRec.Body.Bytes(), &preview))
	assert.Equal(t, "merge", preview.Mode)
	kindsByGrain := map[types.GrainID]map[string]bool{}
	orgConflict := false
	for _, c := range preview.Conflicts {
		if c.GrainID == "" {
			if strings.Contains(c.Title, "Shared Org") && len(c.Kinds) == 1 && c.Kinds[0] == "org" {
				orgConflict = true
			}
			continue
		}
		kindsByGrain[c.GrainID] = map[string]bool{}
		for _, k := range c.Kinds {
			kindsByGrain[c.GrainID][k] = true
		}
	}
	assert.True(t, kindsByGrain["grain_guest"]["keyring"], "keyring conflict must be reported")
	assert.True(t, kindsByGrain["grain_alice"]["grant"], "grant conflict must be reported")
	assert.True(t, orgConflict, "org conflict must be reported")

	// Force the DELETE FROM accounts at the end of the transaction to fail.
	_, err = sqlDB.Exec(`CREATE TRIGGER block_account_delete
		BEFORE DELETE ON accounts BEGIN
			SELECT RAISE(ABORT, 'forced failure');
		END`)
	require.NoError(t, err)

	failedRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
		[]*http.Cookie{targetCookie, pendingCookie}, csrf, "")
	assert.Equal(t, http.StatusInternalServerError, failedRec.Code)
	var errBody map[string]string
	require.NoError(t, json.Unmarshal(failedRec.Body.Bytes(), &errBody))
	assert.Equal(t, "could not convert your guest account", errBody["error"])

	// Everything rolled back: both accounts and the rows are intact.
	tx, err = db.Begin()
	require.NoError(t, err)
	_, err = tx.AccountRole(guestID)
	require.NoError(t, err, "the guest must still exist after the failed confirm")
	owner, err := tx.GrainOwner("grain_guest")
	require.NoError(t, err)
	assert.Equal(t, guestID, owner)
	perms, err := tx.AccountGrainPermissions(guestID, "grain_guest")
	require.NoError(t, err)
	assert.Equal(t, []bool{false, true}, perms)
	_, found, err := tx.LatestAuditForAction("account.merge")
	require.NoError(t, err)
	assert.False(t, found, "no audit row may survive a rolled-back confirm")
	require.NoError(t, tx.Rollback())

	_, err = sqlDB.Exec(`DROP TRIGGER block_account_delete`)
	require.NoError(t, err)

	okRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
		[]*http.Cookie{targetCookie, pendingCookie}, csrf, "")
	require.Equal(t, http.StatusOK, okRec.Code, "body: %s", okRec.Body.String())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.AccountRole(guestID)
	assert.ErrorIs(t, err, database.ErrNoSuchAccount)
	owner, err = tx.GrainOwner("grain_guest")
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_target"), owner)
	audit, found, err := tx.LatestAuditForAction("account.merge")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, types.AccountID("id_target"), audit.Actor)
	assert.Equal(t, string(guestID), audit.Target)
	assert.Contains(t, audit.Detail, "conflicts=3")
}

func TestConversionPendingCookieValidation(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_target", types.RoleUser, "Target", "target")
	addNamedAccount(t, db, "id_other", types.RoleUser, "Other", "other")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, _, guestID, _ := conversionGuest(t, srv)
	targetCookie, _ := loginDev(t, srv, "target", "")
	targetID := conversionCredentialAccountID(t, srv,
		decodeSession(t, srv, targetCookie).Credential)
	csrf := csrfFor(t, srv, targetCookie)

	expired := mintPendingCookie(t, srv.sessionStore, session.PendingConversion{
		GuestAccountID:  string(guestID),
		TargetAccountID: string(targetID),
		IssuedAt:        time.Now().Add(-16 * time.Minute).Unix(),
	})
	mismatched := mintPendingCookie(t, srv.sessionStore, session.PendingConversion{
		GuestAccountID:  string(guestID),
		TargetAccountID: "id_other",
		IssuedAt:        time.Now().Unix(),
	})
	notAnonymous := mintPendingCookie(t, srv.sessionStore, session.PendingConversion{
		GuestAccountID:  "id_other",
		TargetAccountID: string(targetID),
		IssuedAt:        time.Now().Unix(),
	})

	for name, cookie := range map[string]*http.Cookie{
		"expired": expired, "mismatched": mismatched, "not anonymous": notAnonymous,
	} {
		t.Run(name+" preview is 404", func(t *testing.T) {
			rec := conversionRequest(t, srv, http.MethodGet, "/account/conversion",
				[]*http.Cookie{targetCookie, cookie}, "", "")
			assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
		})
	}
	for name, cookie := range map[string]*http.Cookie{"expired": expired, "mismatched": mismatched} {
		t.Run(name+" confirm is 404", func(t *testing.T) {
			rec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
				[]*http.Cookie{targetCookie, cookie}, csrf, "")
			assert.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
		})
	}
	t.Run("guest no longer anonymous confirm is 409", func(t *testing.T) {
		rec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
			[]*http.Cookie{targetCookie, notAnonymous}, csrf, "")
		assert.Equal(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
		var body map[string]string
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, "guest account can no longer be converted", body["error"])
	})

	t.Run("disabled target is 403", func(t *testing.T) {
		tx, err := db.Begin()
		require.NoError(t, err)
		require.NoError(t, tx.SetAccountDisabled(targetID, true, time.Now()))
		require.NoError(t, tx.Commit())
		valid := mintPendingCookie(t, srv.sessionStore, session.PendingConversion{
			GuestAccountID:  string(guestID),
			TargetAccountID: string(targetID),
			IssuedAt:        time.Now().Unix(),
		})
		rec := conversionRequest(t, srv, http.MethodGet, "/account/conversion",
			[]*http.Cookie{targetCookie, valid}, "", "")
		assert.Equal(t, http.StatusForbidden, rec.Code)
		rec = conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
			[]*http.Cookie{targetCookie, valid}, csrf, "")
		assert.Equal(t, http.StatusForbidden, rec.Code)
		_ = guestCookie
	})
}

func TestConversionIntentRequiresLiveGuestSession(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_target", types.RoleUser, "Target", "target")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, guestCSRF, guestID, _ := conversionGuest(t, srv)
	otherGuestCookie, _, otherGuestID, _ := conversionGuest(t, srv)
	targetCookie, _ := loginDev(t, srv, "target", "")

	// No session at all: 401.
	rec := conversionRequest(t, srv, http.MethodPost, "/account/convert-intent", nil, "", "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// A sealed intent for another guest does not match the live session.
	otherIntentValue, err := session.ConvertIntent{
		GuestAccountID: string(otherGuestID),
		IssuedAt:       time.Now().Unix(),
	}.Seal(srv.sessionStore)
	require.NoError(t, err)
	otherIntentCookie := &http.Cookie{Name: (session.ConvertIntent{}).CookieName(), Value: otherIntentValue}

	req := httptest.NewRequest("GET", "http://example.com/", nil)
	req.Host = "example.com"
	req.AddCookie(guestCookie)
	req.AddCookie(otherIntentCookie)
	assert.Empty(t, srv.guestConversionIntent(req),
		"a conversion intent must match the live guest session")

	// A valid intent does match.
	goodIntent := issueConvertIntent(t, srv, guestCookie, guestCSRF)
	req = httptest.NewRequest("GET", "http://example.com/", nil)
	req.Host = "example.com"
	req.AddCookie(guestCookie)
	req.AddCookie(goodIntent)
	assert.Equal(t, string(guestID), srv.guestConversionIntent(req))

	// Without the live guest cookie, the sealed intent alone is not enough.
	req = httptest.NewRequest("GET", "http://example.com/", nil)
	req.Host = "example.com"
	req.AddCookie(goodIntent)
	assert.Empty(t, srv.guestConversionIntent(req))

	// A cross-account intent cookie at login is ignored: normal login, no
	// pending conversion, guest untouched.
	loginRec := devLoginWithCookies(t, srv, "fresh", guestCookie, otherIntentCookie)
	require.Equal(t, http.StatusSeeOther, loginRec.Code)
	assert.Equal(t, "/", loginRec.Header().Get("Location"))
	assert.Nil(t, findResponseCookie(loginRec, (session.PendingConversion{}).CookieName()))
	_ = otherGuestCookie
	_ = targetCookie
}

func TestProviderConversionCarriesGuestIDInState(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	p := &fakeAuthProvider{typ: "fake", result: auth.Result{
		Credential: types.Credential{Type: "fake", ScopedID: "sub-1"},
	}}
	srv.authRegistry.Register(p)

	guestCookie, guestCSRF, guestID, _ := conversionGuest(t, srv)
	intentCookie := issueConvertIntent(t, srv, guestCookie, guestCSRF)

	start := func(cookies ...*http.Cookie) (*http.Cookie, session.AuthState) {
		t.Helper()
		req := httptest.NewRequest("GET", "http://example.com/login/fake", nil)
		req.Host = "example.com"
		for _, c := range cookies {
			if c != nil {
				req.AddCookie(c)
			}
		}
		rec := serveHTTP(t, srv, req)
		require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())
		sc := findResponseCookie(rec, "tempest-auth-state-fake")
		require.NotNil(t, sc)
		var payload session.AuthState
		payload.ProviderType = "fake"
		readReq := httptest.NewRequest("GET", "/", nil)
		readReq.AddCookie(sc)
		require.NoError(t, session.ReadCookie(srv.sessionStore, readReq, &payload))
		return sc, payload
	}

	// With the conversion intent, the guest id travels in the sealed state.
	_, payload := start(guestCookie, intentCookie)
	assert.Equal(t, string(guestID), payload.GuestAccountID)

	// Without intent, or without a live guest session: empty.
	_, payload = start(guestCookie)
	assert.Empty(t, payload.GuestAccountID)
	_, payload = start()
	assert.Empty(t, payload.GuestAccountID)

	// ?convert=1 is a hint backed by the live guest cookie only.
	req := httptest.NewRequest("GET", "http://example.com/login/fake?convert=1", nil)
	req.Host = "example.com"
	req.AddCookie(guestCookie)
	rec := serveHTTP(t, srv, req)
	require.Equal(t, http.StatusFound, rec.Code)
	sc := findResponseCookie(rec, "tempest-auth-state-fake")
	require.NotNil(t, sc)
	var hinted session.AuthState
	hinted.ProviderType = "fake"
	readReq := httptest.NewRequest("GET", "/", nil)
	readReq.AddCookie(sc)
	require.NoError(t, session.ReadCookie(srv.sessionStore, readReq, &hinted))
	assert.Equal(t, string(guestID), hinted.GuestAccountID)

	// The callback uses the state's guest id even though the Strict guest
	// cookie is not sent on a cross-site redirect.
	stateCookie, statePayload := start(guestCookie, intentCookie)
	cbRec := serveHTTP(t, srv, callbackReq("fake", statePayload.State, stateCookie))
	require.Equal(t, http.StatusSeeOther, cbRec.Code, "body: %s", cbRec.Body.String())
	assert.Equal(t, "/#/account/convert", cbRec.Header().Get("Location"))
	pendingCookie := findResponseCookie(cbRec, (session.PendingConversion{}).CookieName())
	require.NotNil(t, pendingCookie)
	pending := decodePendingConversion(t, srv, pendingCookie)
	assert.Equal(t, string(guestID), pending.GuestAccountID)
	assert.NotEmpty(t, pending.TargetAccountID)
	assert.True(t, pending.TargetCreated)
}

func TestSignupConvertCheckbox(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	token := createInviteForTest(t, db, types.RoleUser, time.Time{})

	// Without a guest session the checkbox is omitted.
	rec := withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), `name="convert"`)

	guestCookie, _, guestID, _ := conversionGuest(t, srv)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain_guest", guestID)
	require.NoError(t, tx.Commit())

	rec = withCookie(t, srv, "GET", "/signup/"+token, guestCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `name="convert"`)
	assert.Contains(t, body, `value="1"`)
	assert.Contains(t, body, "Move my guest grains and shares into this account")

	// POST with convert=1 queues the pending conversion.
	postRec := serveHTTP(t, srv, formRequest(t, "/signup/"+token,
		url.Values{"name": {"alice"}, "convert": {"1"}}, guestCookie))
	require.Equal(t, http.StatusSeeOther, postRec.Code, "body: %s", postRec.Body.String())
	assert.Equal(t, "/#/account/convert", postRec.Header().Get("Location"))
	targetCookie := sessionCookieFrom(postRec, (session.UserSession{}).CookieName())
	pendingCookie := findResponseCookie(postRec, (session.PendingConversion{}).CookieName())
	require.NotNil(t, targetCookie)
	require.NotNil(t, pendingCookie)
	pending := decodePendingConversion(t, srv, pendingCookie)
	assert.Equal(t, string(guestID), pending.GuestAccountID)
	assert.True(t, pending.TargetCreated)

	targetID := conversionCredentialAccountID(t, srv,
		decodeSession(t, srv, targetCookie).Credential)
	tx, err = db.Begin()
	require.NoError(t, err)
	role, err := tx.AccountRole(targetID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role)
	require.NoError(t, tx.Rollback())

	confirmRec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/confirm",
		[]*http.Cookie{targetCookie, pendingCookie},
		csrfFor(t, srv, targetCookie), "")
	require.Equal(t, http.StatusOK, confirmRec.Code, "body: %s", confirmRec.Body.String())
	tx, err = db.Begin()
	require.NoError(t, err)
	owner, err := tx.GrainOwner("grain_guest")
	require.NoError(t, err)
	assert.Equal(t, targetID, owner)
	require.NoError(t, tx.Rollback())

	// Without the checkbox the guest is left untouched.
	otherGuestCookie, _, otherGuestID, _ := conversionGuest(t, srv)
	tx, err = db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain_guest2", otherGuestID)
	require.NoError(t, tx.Commit())
	secondToken := createInviteForTest(t, db, types.RoleUser, time.Time{})
	plainRec := serveHTTP(t, srv, formRequest(t, "/signup/"+secondToken,
		url.Values{"name": {"bob"}}, otherGuestCookie))
	require.Equal(t, http.StatusSeeOther, plainRec.Code, "body: %s", plainRec.Body.String())
	assert.Equal(t, "/", plainRec.Header().Get("Location"))
	assert.Nil(t, findResponseCookie(plainRec, (session.PendingConversion{}).CookieName()))
	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	owner, err = tx.GrainOwner("grain_guest2")
	require.NoError(t, err)
	assert.Equal(t, otherGuestID, owner)
	anon, err := tx.AccountIsAnonymous(otherGuestID)
	require.NoError(t, err)
	assert.True(t, anon)
}

func TestConversionRoutesRequireCSRF(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_target", types.RoleUser, "Target", "target")
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	guestCookie, _, _, _ := conversionGuest(t, srv)
	targetCookie, _ := loginDev(t, srv, "target", "")

	for _, tc := range []struct {
		name   string
		method string
		path   string
		cookie *http.Cookie
		body   string
	}{
		{name: "intent", method: http.MethodPost, path: "/account/convert-intent", cookie: guestCookie},
		{name: "confirm", method: http.MethodPost, path: "/account/conversion/confirm", cookie: targetCookie},
		{name: "cancel", method: http.MethodPost, path: "/account/conversion/cancel", cookie: targetCookie},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := conversionRequest(t, srv, tc.method, tc.path,
				[]*http.Cookie{tc.cookie}, "", tc.body)
			assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
		})
	}

	// Cancel with the CSRF header succeeds idempotently.
	rec := conversionRequest(t, srv, http.MethodPost, "/account/conversion/cancel",
		[]*http.Cookie{targetCookie}, csrfFor(t, srv, targetCookie), "")
	assert.Equal(t, http.StatusOK, rec.Code)
}
