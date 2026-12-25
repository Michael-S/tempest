package servermain

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// fakeAuthProvider stands in for an OAuth implementation: begin writes state,
// the callback returns a fixed result or error. It records the last State it
// saw so tests can assert the PKCE verifier and invite token survived the
// redirect.
type fakeAuthProvider struct {
	typ       string
	result    auth.Result
	err       error
	lastURL   string
	lastState auth.State
	callback  int
}

func (p *fakeAuthProvider) Type() string { return p.typ }

func (p *fakeAuthProvider) LoginURL(st auth.State) (string, error) {
	p.lastURL = "https://provider.example/authorize?state=" + url.QueryEscape(st.Value) +
		"&code_challenge=" + st.PKCEChallenge()
	return p.lastURL, nil
}

func (p *fakeAuthProvider) HandleCallback(_ *http.Request, st auth.State) (auth.Result, error) {
	p.callback++
	p.lastState = st
	if p.err != nil {
		return auth.Result{}, p.err
	}
	return p.result, nil
}

func findResponseCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// beginFakeAuth runs GET /login/<type> and returns the state cookie plus the
// state payload it carries.
func beginFakeAuth(t *testing.T, srv *server, p auth.Provider, inviteToken string) (*http.Cookie, auth.State) {
	t.Helper()
	path := "/login/" + p.Type()
	if inviteToken != "" {
		path += "?invite=" + url.QueryEscape(inviteToken)
	}
	rec := withCookie(t, srv, "GET", path, nil)
	require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())

	cookie := findResponseCookie(rec, "tempest-auth-state-"+p.Type())
	require.NotNil(t, cookie, "begin must set the provider's state cookie")
	assert.Equal(t, "/login/"+p.Type(), cookie.Path, "state cookie must be scoped to the provider")
	assert.Equal(t, 300, cookie.MaxAge)
	assert.True(t, cookie.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, cookie.SameSite)

	var payload session.AuthState
	payload.ProviderType = p.Type()
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	require.NoError(t, session.ReadCookie(srv.sessionStore, req, &payload))
	require.NotEmpty(t, payload.PKCEVerifier, "begin must store a PKCE verifier")
	require.NotEmpty(t, payload.Nonce, "begin must store an OIDC nonce")
	return cookie, auth.State{
		Value:        payload.State,
		PKCEVerifier: payload.PKCEVerifier,
		InviteToken:  payload.InviteToken,
		Nonce:        payload.Nonce,
	}
}

// callbackReq builds the provider callback with the given state parameter.
func callbackReq(providerType, state string, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest("GET",
		"http://example.com/login/"+providerType+"/callback?state="+url.QueryEscape(state), nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func TestRegistryRoutesInstalled(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	p := &fakeAuthProvider{typ: "fake", result: auth.Result{
		Credential: types.Credential{Type: "fake", ScopedID: "sub-1"},
	}}
	srv.authRegistry.Register(p)

	rec := withCookie(t, srv, "GET", "/login/fake", nil)
	require.Equal(t, http.StatusFound, rec.Code)
	assert.Contains(t, rec.Header().Get("Location"), "https://provider.example/authorize")
	assert.NotEmpty(t, p.lastURL)

	// The callback route exists (it answers 400 for a missing state cookie,
	// not 404).
	rec = serveHTTP(t, srv, callbackReq("fake", "", nil))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// An unregistered type has no route at all.
	rec = withCookie(t, srv, "GET", "/login/nope", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestStateMismatchRejected(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	p := &fakeAuthProvider{typ: "fake", result: auth.Result{
		Credential: types.Credential{Type: "fake", ScopedID: "sub-1"},
	}}
	srv.authRegistry.Register(p)

	cookie, _ := beginFakeAuth(t, srv, p, "")
	rec := serveHTTP(t, srv, callbackReq("fake", "not-the-state", cookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "does not match")
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()),
		"a rejected callback must not log in")
	assert.Equal(t, 0, p.callback, "state is checked before the provider runs")
}

func TestStateExpiredRejected(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	p := &fakeAuthProvider{typ: "fake"}
	srv.authRegistry.Register(p)

	st, err := auth.NewState("")
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	require.NoError(t, auth.WriteStateCookie(store, rec, "fake", st, time.Now().Add(-6*time.Minute), false))
	cookie := findResponseCookie(rec, "tempest-auth-state-fake")
	require.NotNil(t, cookie)

	rec = serveHTTP(t, srv, callbackReq("fake", st.Value, cookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "expired")
	assert.Equal(t, 0, p.callback)
}

func TestCallbackExistingCredentialLogsIn(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cred := types.Credential{Type: "fake", ScopedID: "sub-alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)
	p := &fakeAuthProvider{typ: "fake", result: auth.Result{Credential: cred}}
	srv.authRegistry.Register(p)

	cookie, st := beginFakeAuth(t, srv, p, "")
	rec := serveHTTP(t, srv, callbackReq("fake", st.Value, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_alice"), accountID)
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role)
}

func TestCallbackUnknownCredentialCreatesVisitor(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cred := types.Credential{Type: "fake", ScopedID: "sub-new"}
	p := &fakeAuthProvider{typ: "fake", result: auth.Result{
		Credential:  cred,
		DisplayName: "New Person",
	}}
	srv.authRegistry.Register(p)

	cookie, st := beginFakeAuth(t, srv, p, "")
	rec := serveHTTP(t, srv, callbackReq("fake", st.Value, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	require.NotEmpty(t, accountID, "the login must link the provider credential")
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleVisitor, role,
		"a bare provider login creates a visitor, never a user")
}

func TestCallbackUnknownCredentialWithInviteGetsRole(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})
	cred := types.Credential{Type: "fake", ScopedID: "sub-invitee"}
	p := &fakeAuthProvider{typ: "fake", result: auth.Result{
		Credential:  cred,
		DisplayName: "Invited Person",
	}}
	srv.authRegistry.Register(p)

	cookie, st := beginFakeAuth(t, srv, p, token)
	assert.Equal(t, token, st.InviteToken, "the invite token must ride in the state cookie")

	rec := serveHTTP(t, srv, callbackReq("fake", st.Value, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "the invite supplies the role")

	invites, err := tx.ListInvites()
	require.NoError(t, err)
	require.Len(t, invites, 1)
	assert.Equal(t, accountID, invites[0].UsedBy, "the invite is redeemed in the same transaction")
}

func TestCallbackLinksVerifiedEmail(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	emailCred := types.Credential{
		Type:     types.EmailCredential,
		ScopedID: "alice@example.com",
	}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, emailCred)
	providerCred := types.Credential{Type: "fake", ScopedID: "sub-alice"}
	p := &fakeAuthProvider{typ: "fake", result: auth.Result{
		Credential:  providerCred,
		DisplayName: "Alice",
		Email:       "alice@example.com",
	}}
	srv.authRegistry.Register(p)

	cookie, st := beginFakeAuth(t, srv, p, "")
	rec := serveHTTP(t, srv, callbackReq("fake", st.Value, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(providerCred)
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_alice"), accountID,
		"a verified email match must link to the existing account")
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "linking must not change the role")
}

func TestCallbackProviderErrorRendersPage(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	p := &fakeAuthProvider{typ: "fake", err: errors.New("user denied consent")}
	srv.authRegistry.Register(p)

	cookie, st := beginFakeAuth(t, srv, p, "")
	rec := serveHTTP(t, srv, callbackReq("fake", st.Value, cookie))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Contains(t, rec.Body.String(), "user denied consent")
	assert.Contains(t, rec.Body.String(), `href="/"`)
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))
}

// seedEmailLoginToken stores a sturdy ref for addr and returns its plaintext
// token, the same shape sendEmailAuthToken writes.
func seedEmailLoginToken(t *testing.T, db database.DB, addr string) string {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := system.NewRootSystemObjectId(seg)
	require.NoError(t, err)
	require.NoError(t, oid.SetEmailLoginToken(addr))
	token := tokenutil.Gen128Base64()

	tx, err := db.Begin()
	require.NoError(t, err)
	_, err = tx.SaveSturdyRef(
		database.SturdyRefKey{
			Token:     []byte(token),
			OwnerType: "external",
			Owner:     "",
		},
		database.SturdyRefValue{
			Expires:  time.Now().Add(10 * time.Minute),
			ObjectID: capnp.Struct(oid),
		},
	)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return token
}

func emailLoginTokenPresent(t *testing.T, db database.DB, token string) bool {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.RestoreSturdyRef(database.SturdyRefKey{
		Token:     []byte(token),
		OwnerType: "external",
		Owner:     "",
	})
	return err == nil
}

func emailLoginPost(t *testing.T, srv *server, token string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "http://example.com/login/email/"+url.PathEscape(token), nil)
	req.Host = "example.com"
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	return serveHTTP(t, srv, req)
}

// TestEmailLinkStillWorks is the regression test for M13-06: the magic link
// GET renders a confirmation page (no session, token intact), and only a
// POST carrying the intent cookie consumes the token and logs in.
func TestEmailLinkStillWorks(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	const addr = "person@example.com"
	token := seedEmailLoginToken(t, db, addr)

	rec := withCookie(t, srv, "GET", "/login/email/"+url.PathEscape(token), nil)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, rec.Header().Get("Cache-Control"), "no-store")
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()),
		"a GET confirmation page must not set a session cookie")
	intent := findResponseCookie(rec, emailLoginIntentCookie)
	require.NotNil(t, intent, "a valid GET must set the intent cookie")
	assert.Equal(t, "/login/email", intent.Path)
	assert.Equal(t, 600, intent.MaxAge)
	assert.True(t, intent.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, intent.SameSite)
	assert.Contains(t, rec.Body.String(), `action="/login/email/`+token+`"`)
	assert.True(t, emailLoginTokenPresent(t, db, token), "GET must not consume the token")

	// A second GET still renders the page and leaves the token intact.
	rec = withCookie(t, srv, "GET", "/login/email/"+url.PathEscape(token), nil)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.True(t, emailLoginTokenPresent(t, db, token))

	rec = emailLoginPost(t, srv, token, intent)
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))
	assert.Equal(t, "/", rec.Header().Get("Location"))
	assert.False(t, emailLoginTokenPresent(t, db, token), "POST must consume the token")

	tx, err := db.Begin()
	require.NoError(t, err)
	accountID, err := tx.CredentialAccountID(types.Credential{
		Type:     types.EmailCredential,
		ScopedID: addr,
	})
	require.NoError(t, err)
	require.NotEmpty(t, accountID)
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleVisitor, role)
	require.NoError(t, tx.Rollback())

	// The token is single use: a reuse POST is refused.
	rec = emailLoginPost(t, srv, token, intent)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))
}

// TestEmailLinkPostWithoutIntentRejected covers login CSRF: a POST with no
// intent cookie, a foreign cookie, or a cookie sealed for a different token
// is refused, sets no session and leaves the sturdy ref restorable.
func TestEmailLinkPostWithoutIntentRejected(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	const addr = "person@example.com"
	token := seedEmailLoginToken(t, db, addr)

	otherValue, err := srv.encodeEmailLoginIntent("some-other-token")
	require.NoError(t, err)
	otherCookie := &http.Cookie{Name: emailLoginIntentCookie, Value: otherValue, Path: "/login/email"}
	foreignCookie := &http.Cookie{Name: emailLoginIntentCookie, Value: "not-a-sealed-token", Path: "/login/email"}

	for _, tc := range []struct {
		name    string
		cookies []*http.Cookie
	}{
		{"no cookie", nil},
		{"foreign cookie", []*http.Cookie{foreignCookie}},
		{"cookie for another token", []*http.Cookie{otherCookie}},
	} {
		rec := emailLoginPost(t, srv, token, tc.cookies...)
		assert.Equal(t, http.StatusBadRequest, rec.Code, tc.name)
		assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()),
			"%s must not set a session cookie", tc.name)
		assert.True(t, emailLoginTokenPresent(t, db, token),
			"%s must leave the token restorable", tc.name)
	}

	// The legitimate user can still complete the flow afterwards.
	getRec := withCookie(t, srv, "GET", "/login/email/"+url.PathEscape(token), nil)
	require.Equal(t, http.StatusOK, getRec.Code)
	intent := findResponseCookie(getRec, emailLoginIntentCookie)
	require.NotNil(t, intent)
	rec := emailLoginPost(t, srv, token, intent)
	assert.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	assert.NotNil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))
}

// TestEmailLinkCrossOriginPostRejected: a cross-origin POST never reaches the
// handler (M13-01 origin gate), even when it carries a valid intent cookie.
func TestEmailLinkCrossOriginPostRejected(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := seedEmailLoginToken(t, db, "person@example.com")
	getRec := withCookie(t, srv, "GET", "/login/email/"+url.PathEscape(token), nil)
	require.Equal(t, http.StatusOK, getRec.Code)
	intent := findResponseCookie(getRec, emailLoginIntentCookie)
	require.NotNil(t, intent)

	req := httptest.NewRequest("POST", "http://example.com/login/email/"+url.PathEscape(token), nil)
	req.Host = "example.com"
	req.Header.Set("Origin", "http://evil.example")
	req.AddCookie(intent)
	rec := serveHTTP(t, srv, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))
	assert.True(t, emailLoginTokenPresent(t, db, token))
}

// TestEmailLinkInvalidTokenConfirmedPage: an unknown token GET keeps the
// generic 400 and sets no intent or session cookie.
func TestEmailLinkInvalidTokenConfirmedPage(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := withCookie(t, srv, "GET", "/login/email/"+tokenutil.Gen128Base64(), nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "No such token (maybe expired?)")
	assert.Nil(t, findResponseCookie(rec, emailLoginIntentCookie))
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))
}

// TestEmailLinkPostSetsNoSessionOnFailure: a rejected POST writes no session
// cookie and clears the intent cookie.
func TestEmailLinkPostSetsNoSessionOnFailure(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := seedEmailLoginToken(t, db, "person@example.com")
	rec := emailLoginPost(t, srv, token)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Nil(t, findResponseCookie(rec, (session.UserSession{}).CookieName()))
	cleared := findResponseCookie(rec, emailLoginIntentCookie)
	require.NotNil(t, cleared)
	assert.Equal(t, "/login/email", cleared.Path)
	assert.Less(t, cleared.MaxAge, 0)
	assert.True(t, emailLoginTokenPresent(t, db, token))
}

// TestEmailLoginAddressValidation covers the M6-06 triage on
// SendEmailAuthToken: only a bare address without control characters is
// accepted, so a caller cannot inject a mail header or extra recipient.
func TestEmailLoginAddressValidation(t *testing.T) {
	good := []string{"person@example.com", "a.b+tag@sub.example.org"}
	for _, in := range good {
		out, err := sanitizeEmailLoginAddress(in)
		assert.NoError(t, err, "input %q should be accepted", in)
		assert.Equal(t, in, out)
	}
	bad := []string{
		"",
		"person@example.com\r\nBcc: victim@example.com",
		"person@example.com\nBcc: victim@example.com",
		"person@example.com\x00",
		"Name <person@example.com>",
		"person@example.com, victim@example.com",
		"not an address",
	}
	for _, in := range bad {
		_, err := sanitizeEmailLoginAddress(in)
		assert.Error(t, err, "input %q should be rejected", in)
	}
}
