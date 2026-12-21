package servermain

import (
	"encoding/json"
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
)

// devLoginRequest builds the form post the dev login handler accepts.
func devLoginRequest(name, userAgent string) *http.Request {
	req := httptest.NewRequest("POST", "http://example.com/login/dev",
		strings.NewReader(url.Values{"name": {name}}.Encode()))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	return req
}

// loginDev performs a dev login and returns the session cookie and the sealed
// payload it carries.
func loginDev(t *testing.T, srv *server, name, userAgent string) (*http.Cookie, session.UserSession) {
	t.Helper()
	rec := serveHTTP(t, srv, devLoginRequest(name, userAgent))
	require.Equal(t, http.StatusSeeOther, rec.Code, "dev login must succeed")

	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == (session.UserSession{}).CookieName() {
			cookie = c
		}
	}
	require.NotNil(t, cookie, "login must set a session cookie")

	var sess session.UserSession
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	require.NoError(t, session.ReadCookie(srv.sessionStore, req, &sess))
	return cookie, sess
}

// withCookie runs one root-host request carrying (optionally) cookie.
func withCookie(t *testing.T, srv *server, method, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://example.com"+path, nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return serveHTTP(t, srv, req)
}

// TestDevLoginDisabledByDefault: with DEV_LOGIN_ENABLED unset, GET and POST
// /login/dev answer 404, no session cookie or account is created, and the
// shell bootstrap reports devLoginEnabled false.
func TestDevLoginDisabledByDefault(t *testing.T) {
	t.Setenv("DEV_LOGIN_ENABLED", "")
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	get := httptest.NewRequest("GET", "http://example.com/login/dev", nil)
	get.Host = "example.com"
	rec := serveHTTP(t, srv, get)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = serveHTTP(t, srv, devLoginRequest("alice", ""))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, rec.Result().Cookies(), "a refused dev login must not set a session")
	assert.Equal(t, 0, testAccountCount(t, db), "a refused dev login must not create an account")

	boot := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.11:5555"))
	require.Equal(t, http.StatusOK, boot.Code)
	assert.Equal(t, false, decodeBootstrap(t, boot)["devLoginEnabled"])
}

// TestDevLoginEnabledSetting: with DEV_LOGIN_ENABLED=true the routes work and
// bootstrap reports devLoginEnabled true.
func TestDevLoginEnabledSetting(t *testing.T) {
	t.Setenv("DEV_LOGIN_ENABLED", "true")
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	get := httptest.NewRequest("GET", "http://example.com/login/dev", nil)
	get.Host = "example.com"
	assert.Equal(t, http.StatusOK, serveHTTP(t, srv, get).Code)
	assert.Equal(t, http.StatusSeeOther, serveHTTP(t, srv, devLoginRequest("alice", "")).Code)

	boot := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.12:5555"))
	require.Equal(t, http.StatusOK, boot.Code)
	assert.Equal(t, true, decodeBootstrap(t, boot)["devLoginEnabled"])
}

// TestLoginCreatesSessionRow: the dev login path records a sessions row with
// the account it resolved, and the cookie's id is what the row is keyed by.
func TestLoginCreatesSessionRow(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cookie, sess := loginDev(t, srv, "alice", "Test Browser/1.0")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	row, err := tx.SessionByID(session.IDKey(sess.SessionID))
	require.NoError(t, err, "login must create a sessions row")
	assert.NotEmpty(t, row.AccountID)
	assert.False(t, row.Revoked())
	assert.Equal(t, "Test Browser/1.0", row.UserAgent)
	assert.False(t, row.CreatedAt.IsZero())
	assert.NotEmpty(t, cookie.Value)
}

// TestLogoutRevokesAndClearsCookie: POST /logout revokes the row, deletes the
// cookie, and the old cookie is unauthorised afterwards. No sleep: the revoke
// must beat the validator's cache.
func TestLogoutRevokesAndClearsCookie(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cookie, sess := loginDev(t, srv, "alice", "")

	// Warm the validator's cache so the test would catch a stale positive.
	assert.Equal(t, http.StatusOK,
		withCookie(t, srv, "GET", "/account/sessions", cookie).Code)

	rec := withCookie(t, srv, "POST", "/logout", cookie)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Equal(t, "/", rec.Result().Header.Get("Location"))

	var cleared *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookie.Name {
			cleared = c
		}
	}
	require.NotNil(t, cleared, "logout must send the session cookie")
	assert.Negative(t, cleared.MaxAge, "logout must expire the cookie")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	row, err := tx.SessionByID(session.IDKey(sess.SessionID))
	require.NoError(t, err)
	assert.True(t, row.Revoked(), "logout must revoke the row")

	// The browser that presents the old cookie is unauthenticated now.
	assert.Equal(t, http.StatusUnauthorized,
		withCookie(t, srv, "GET", "/account/sessions", cookie).Code)
	// ...and it is told to drop the cookie.
	rec = withCookie(t, srv, "GET", "/account/sessions", cookie)
	var dropped bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookie.Name && c.MaxAge < 0 {
			dropped = true
		}
	}
	assert.True(t, dropped, "a revoked session's cookie must be deleted")
}

// TestRevokedSessionRejectedImmediately is the cache path from R3: a revoke
// performed through the API invalidates another, cached, session at once.
func TestRevokedSessionRejectedImmediately(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	first, firstSess := loginDev(t, srv, "alice", "")
	second, _ := loginDev(t, srv, "alice", "")

	// Cache both as live.
	assert.Equal(t, http.StatusOK, withCookie(t, srv, "GET", "/account/sessions", first).Code)
	assert.Equal(t, http.StatusOK, withCookie(t, srv, "GET", "/account/sessions", second).Code)

	rec := withCookie(t, srv, "POST", "/account/sessions/"+session.IDKey(firstSess.SessionID)+"/revoke", second)
	require.Equal(t, http.StatusOK, rec.Code)

	assert.Equal(t, http.StatusUnauthorized,
		withCookie(t, srv, "GET", "/account/sessions", first).Code,
		"the revoked session must fail on its next request")
	assert.Equal(t, http.StatusOK,
		withCookie(t, srv, "GET", "/account/sessions", second).Code)
}

// TestRevokeOtherUsersSessionForbidden: a session id that belongs to someone
// else is indistinguishable from a nonexistent one (404) and stays live.
func TestRevokeOtherUsersSessionForbidden(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	aliceCookie, _ := loginDev(t, srv, "alice", "")
	bobCookie, bobSess := loginDev(t, srv, "bob", "")

	rec := withCookie(t, srv, "POST", "/account/sessions/"+session.IDKey(bobSess.SessionID)+"/revoke", aliceCookie)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	assert.Equal(t, http.StatusOK,
		withCookie(t, srv, "GET", "/account/sessions", bobCookie).Code,
		"bob's session must survive alice's attempt")
}

// TestRevokeAllKeepsCurrent: "log out everywhere" leaves the caller's session
// alone and revokes every other one, including other accounts' none.
func TestRevokeAllKeepsCurrent(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	current, _ := loginDev(t, srv, "alice", "")
	other, _ := loginDev(t, srv, "alice", "")
	bob, _ := loginDev(t, srv, "bob", "")

	rec := withCookie(t, srv, "POST", "/account/sessions/revoke-all", current)
	require.Equal(t, http.StatusOK, rec.Code)
	var body struct {
		Revoked int `json:"revoked"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, 1, body.Revoked, "only alice's second session may be revoked")

	assert.Equal(t, http.StatusOK, withCookie(t, srv, "GET", "/account/sessions", current).Code)
	assert.Equal(t, http.StatusUnauthorized, withCookie(t, srv, "GET", "/account/sessions", other).Code)
	assert.Equal(t, http.StatusOK, withCookie(t, srv, "GET", "/account/sessions", bob).Code)
}

// TestSessionListShowsMetadata: the JSON list carries the current flag, a
// display prefix, and the recorded metadata, current session first.
func TestSessionListShowsMetadata(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, _ = loginDev(t, srv, "alice", "Phone/1.0")
	current, _ := loginDev(t, srv, "alice", "Laptop/2.0")

	rec := withCookie(t, srv, "GET", "/account/sessions", current)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Result().Header.Get("Content-Type"))

	var body struct {
		Sessions []struct {
			ID         string `json:"id"`
			IDPrefix   string `json:"idPrefix"`
			Current    bool   `json:"current"`
			CreatedAt  string `json:"createdAt"`
			LastSeenAt string `json:"lastSeenAt"`
			UserAgent  string `json:"userAgent"`
			RemoteAddr string `json:"remoteAddr"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Sessions, 2)

	assert.True(t, body.Sessions[0].Current, "the current session is listed first")
	for _, s := range body.Sessions {
		assert.Len(t, s.IDPrefix, 8)
		assert.True(t, strings.HasPrefix(s.ID, s.IDPrefix))
		_, err := time.Parse(time.RFC3339, s.CreatedAt)
		assert.NoError(t, err, "createdAt is RFC3339")
		_, err = time.Parse(time.RFC3339, s.LastSeenAt)
		assert.NoError(t, err, "lastSeenAt is RFC3339")
	}
	assert.Equal(t, "Laptop/2.0", body.Sessions[0].UserAgent)
	assert.Equal(t, "Phone/1.0", body.Sessions[1].UserAgent)
	assert.NotEmpty(t, body.Sessions[0].RemoteAddr)
}

// TestAccountSessionsRequireSession: the JSON endpoints are not readable
// without a live session.
func TestAccountSessionsRequireSession(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/account/sessions"},
		{"POST", "/account/sessions/revoke-all"},
		{"POST", "/account/sessions/some-id/revoke"},
	} {
		assert.Equal(t, http.StatusUnauthorized,
			withCookie(t, srv, tc.method, tc.path, nil).Code,
			"%s %s", tc.method, tc.path)
	}
}

// TestLogoutWithoutCookieSucceeds: logout is idempotent; a visitor with no
// cookie still gets the cookie cleared and the redirect.
func TestLogoutWithoutCookieSucceeds(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := withCookie(t, srv, "POST", "/logout", nil)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
}

// TestExpiredSessionsPurged: the purge deletes rows revoked more than the
// retention period ago, and leaves live sessions alone however old they are.
func TestExpiredSessionsPurged(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	now := time.Now()
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	mk := func(id string) {
		require.NoError(t, tx.CreateSession(database.Session{
			ID: id, AccountID: "id_alice",
			CreatedAt:  now.Add(-90 * 24 * time.Hour),
			LastSeenAt: now.Add(-60 * 24 * time.Hour),
		}))
	}
	mk("sess-live")
	mk("sess-old-revoked")
	mk("sess-recent-revoked")
	_, err = tx.RevokeSession("sess-old-revoked", "id_alice", now.Add(-31*24*time.Hour))
	require.NoError(t, err)
	_, err = tx.RevokeSession("sess-recent-revoked", "id_alice", now.Add(-1*24*time.Hour))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	srv.purgeSessionsBefore(now.Add(-sessionPurgeRetention))

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.SessionByID("sess-live")
	assert.NoError(t, err, "a live session is never purged")
	_, err = tx.SessionByID("sess-recent-revoked")
	assert.NoError(t, err, "a recent revoke is kept for the audit trail")
	_, err = tx.SessionByID("sess-old-revoked")
	assert.ErrorIs(t, err, database.ErrNoSuchSession)
}

// TestLoginRecordsAccount checks that the sessions row points at the account
// the credential resolves to, so revocation can be scoped per account.
func TestLoginRecordsAccount(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, sess := loginDev(t, srv, "alice", "")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	want, err := tx.CredentialAccount(types.Credential{Type: "dev", ScopedID: "alice"})
	require.NoError(t, err)
	row, err := tx.SessionByID(session.IDKey(sess.SessionID))
	require.NoError(t, err)
	assert.Equal(t, want, row.AccountID)
}
