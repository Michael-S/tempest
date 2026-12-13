package servermain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// guestRequest is one /_capnp-api request from a visitor with no login.
func guestRequest(t *testing.T, remoteAddr string) *http.Request {
	t.Helper()
	req := httptest.NewRequest("GET", "http://example.com/_capnp-api", nil)
	req.Host = "example.com"
	req.RemoteAddr = remoteAddr
	return req
}

// guestIdentity runs one /_capnp-api request without a session cookie and
// returns the response and the guest session cookie it minted. The websocket
// upgrade cannot complete against a ResponseRecorder, but the handler mints
// the identity and sets the cookie before attempting the upgrade, which is
// the part under test.
func guestIdentity(t *testing.T, srv *server) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	rec := serveHTTP(t, srv, guestRequest(t, "192.0.2.10:5555"))
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == (session.UserSession{}).CookieName() {
			cookie = c
		}
	}
	require.NotNil(t, cookie, "a guest identity must set the session cookie")
	return rec, cookie
}

// decodeSession unseals the cookie into the session it names.
func decodeSession(t *testing.T, srv *server, cookie *http.Cookie) session.UserSession {
	t.Helper()
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	var sess session.UserSession
	require.NoError(t, session.ReadCookie(srv.sessionStore, req, &sess))
	return sess
}

// TestAnonymousGetsVisitorSession is R1/R2/R8: a request without a login gets
// a guest identity (visitor role, anonymous credential, sessions row) and the
// cookie is a 30-day one. GetSessions then answers with a visitor session, no
// user session, and isAnonymous set.
func TestAnonymousGetsVisitorSession(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, cookie := guestIdentity(t, srv)
	assert.Equal(t, anonymousSessionMaxAge, cookie.MaxAge,
		"a guest identity must survive closing the browser")
	assert.True(t, cookie.HttpOnly)

	sess := decodeSession(t, srv, cookie)
	require.True(t, sess.IsAnonymous())
	assert.Equal(t, types.AnonymousCredential, sess.Credential.Type)
	assert.NotEmpty(t, sess.Credential.ScopedID)

	// The credential names a live account and the session has a row, so
	// logout and revocation work for a guest like any other session.
	// The read transaction is closed before the RPC below: the test database
	// is in-memory SQLite with one connection per open transaction.
	func() {
		tx, err := srv.db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()

		accountID, err := tx.CredentialAccountID(sess.Credential)
		require.NoError(t, err)
		require.NotEmpty(t, accountID)

		role, err := tx.AccountRole(accountID)
		require.NoError(t, err)
		assert.Equal(t, types.RoleVisitor, role)

		row, err := tx.SessionByID(session.IDKey(sess.SessionID))
		require.NoError(t, err)
		assert.Equal(t, string(accountID), string(row.AccountID))
		assert.False(t, row.Revoked())
	}()

	api := external.ExternalApi_ServerToClient(externalApiImpl{
		server:       srv,
		userSession:  sess,
		sessionStore: store,
	})
	defer api.Release()
	fut, rel := api.GetSessions(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err, "GetSessions must accept a guest credential")

	assert.True(t, res.IsAnonymous())
	assert.True(t, capnp.Client(res.Visitor()).IsValid(), "a guest gets a visitor session")
	assert.False(t, capnp.Client(res.User()).IsValid(), "a guest has no user session")
	assert.False(t, res.IsAdmin())
}

// TestAnonymousAccountHasProfile is R4: the account is not left with an empty
// profile, because apps render it. The display name is "Anonymous" plus a
// suffix of the account id; a guest has no preferred handle.
func TestAnonymousAccountHasProfile(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, cookie := guestIdentity(t, srv)
	sess := decodeSession(t, srv, cookie)

	tx := beginTestTx(t, db)
	accountID, err := tx.CredentialAccountID(sess.Credential)
	require.NoError(t, err)
	profile, err := tx.AccountProfile(accountID)
	require.NoError(t, err)

	nameStruct, err := profile.DisplayName()
	require.NoError(t, err)
	name, err := nameStruct.DefaultText()
	require.NoError(t, err)
	require.NotEmpty(t, name, "apps render the guest's display name")
	assert.Equal(t, anonymousDisplayName(accountID), name)
	assert.Regexp(t, `^Anonymous [A-Za-z0-9_-]{1,6}$`, name)

	handle, err := profile.PreferredHandle()
	require.NoError(t, err)
	assert.Empty(t, handle, "a guest must not look like a named account")
}

// TestAuthenticatedRequestDoesNotMintGuest is R1's boundary: a request with a
// live login keeps its account and no guest identity is created.
func TestAuthenticatedRequestDoesNotMintGuest(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cookie, _ := loginDev(t, srv, "alice", "Test Browser/1.0")

	req := guestRequest(t, "192.0.2.10:5555")
	req.AddCookie(cookie)
	rec := serveHTTP(t, srv, req)

	// mintAnonymousSession always sets the session cookie, so its absence is
	// the observable proof that no guest account was created.
	for _, c := range rec.Result().Cookies() {
		assert.NotEqual(t, (session.UserSession{}).CookieName(), c.Name,
			"a logged-in request must not be given a guest identity")
	}
}

// TestAnonymousCanRedeemLink is R3: Restore accepts a guest credential and
// attaches the token's permissions to the guest account, so the shared grain
// opens without a login.
func TestAnonymousCanRedeemLink(t *testing.T) {
	db := openTestDB(t)
	redeemFixture(t, db)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, cookie := guestIdentity(t, srv)
	sess := decodeSession(t, srv, cookie)

	raw := mintTestToken(t, db, "grain123", []bool{true, false}, "guest link")
	require.NoError(t, restoreSharingToken(t, srv, store, sess.Credential, raw),
		"a guest must be able to redeem a share link")

	tx := beginTestTx(t, db)
	accountID, err := tx.CredentialAccountID(sess.Credential)
	require.NoError(t, err)
	views, err := tx.AccountKeyring(accountID).AllUiViews()
	require.NoError(t, err)
	require.Len(t, views, 1)
	assert.Equal(t, types.GrainID("grain123"), views[0].Grain.ID)
	assert.Equal(t, []bool{true, false}, views[0].Permissions)
}

// TestAnonymousCannotCreateShareLink is R6: redeeming a link does not confer
// the right to mint one. A visitor-role account with permissions on the grain
// is refused by the same function the shell's dialog calls.
func TestAnonymousCannotCreateShareLink(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      "id_guest",
		Role:    types.RoleVisitor,
		Profile: testProfile(t),
	}))
	require.NoError(t, tx.AccountKeyring("id_guest").AttachGrain("grain123", []bool{true}))

	_, err := makeSharingToken(tx, "id_guest", "grain123", []bool{true}, "guest link", 0)
	assert.ErrorIs(t, err, ErrVisitorCannotShare)

	// The owner still may: the rule targets role, not the identity kind.
	_, err = makeSharingToken(tx, "id_alice", "grain123", []bool{true}, "owner link", 0)
	assert.NoError(t, err)
}

// TestAnonymousRateLimit is R7: the eleventh guest identity from one address
// in an hour is refused with 429, and the window slides on the injected clock.
func TestAnonymousRateLimit(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	now := time.Now()
	srv.anonLimiter.SetClock(func() time.Time { return now })

	for i := 0; i < anonymousAccountLimit; i++ {
		rec := serveHTTP(t, srv, guestRequest(t, "192.0.2.10:5555"))
		assert.NotEqual(t, http.StatusTooManyRequests, rec.Code,
			"guest %d of %d must be allowed", i+1, anonymousAccountLimit)
	}

	rec := serveHTTP(t, srv, guestRequest(t, "192.0.2.10:5555"))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code,
		"the limit is per IP per hour")

	// A different address is unaffected.
	rec = serveHTTP(t, srv, guestRequest(t, "192.0.2.11:5555"))
	assert.NotEqual(t, http.StatusTooManyRequests, rec.Code)

	// After the window, the same address may mint again.
	now = now.Add(anonymousAccountWindow + time.Second)
	rec = serveHTTP(t, srv, guestRequest(t, "192.0.2.10:5555"))
	assert.NotEqual(t, http.StatusTooManyRequests, rec.Code,
		"the window is a sliding hour, not a permanent ban")
}

// TestRateLimiterPrunesExpiredKeys covers the limiter's bookkeeping: an
// expired key costs nothing and does not count toward the bound.
func TestRateLimiterPrunesExpiredKeys(t *testing.T) {
	lim := newRateLimiter(1, time.Hour)
	now := time.Now()
	lim.SetClock(func() time.Time { return now })

	assert.True(t, lim.Allow("a"))
	assert.False(t, lim.Allow("a"))
	now = now.Add(2 * time.Hour)
	assert.True(t, lim.Allow("a"))
	assert.Len(t, lim.hits, 1)
}

// TestAnonymousSessionCookieLifetime pins the exact 30-day lifetime from R8;
// a login cookie must remain a browser-session cookie.
func TestAnonymousSessionCookieLifetime(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, guestCookie := guestIdentity(t, srv)
	assert.Equal(t, 30*24*60*60, guestCookie.MaxAge)

	loginCookie, _ := loginDev(t, srv, "alice", "Test Browser/1.0")
	assert.Equal(t, 0, loginCookie.MaxAge,
		"only guest identities get a persistent cookie")
}

// TestAnonymousAccountCredentialCannotLogIn is the pitfall's invariant: the
// guest's credential is not a login credential, so it is absent from the set
// a login path (or a backup) may use.
func TestAnonymousAccountCredentialCannotLogIn(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, cookie := guestIdentity(t, srv)
	sess := decodeSession(t, srv, cookie)

	tx := beginTestTx(t, db)
	accountID, err := tx.CredentialAccountID(sess.Credential)
	require.NoError(t, err)
	creds, err := tx.LoginCredentials(accountID)
	require.NoError(t, err)
	assert.Empty(t, creds, "an anonymous credential must not be usable for login")
}

// TestGuestAccountIsDeletedWithItsSessions is the M3-07b seam: deleting the
// guest account (as an admin would, e.g. from the users page) removes the
// anonymous credential too, so the cookie cannot resurrect it.
func TestGuestAccountIsDeletedWithItsSessions(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	_, cookie := guestIdentity(t, srv)
	sess := decodeSession(t, srv, cookie)

	tx := beginTestTx(t, db)
	accountID, err := tx.CredentialAccountID(sess.Credential)
	require.NoError(t, err)
	require.NoError(t, tx.DeleteAccount(accountID))
	require.NoError(t, tx.Commit())

	// Close the read transaction before the HTTP request: the test database
	// is in-memory SQLite with one connection per open transaction.
	tx = beginTestTx(t, db)
	got, err := tx.CredentialAccountID(sess.Credential)
	require.NoError(t, err)
	assert.Empty(t, got)
	require.NoError(t, tx.Rollback(), "release the connection for the request")

	// The next request with the stale cookie is treated as a new visitor,
	// not as the deleted account. (The websocket upgrade itself fails
	// against a ResponseRecorder; the mint happens first.)
	req := guestRequest(t, "192.0.2.10:5555")
	req.AddCookie(cookie)
	rec := serveHTTP(t, srv, req)
	var newCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == (session.UserSession{}).CookieName() {
			newCookie = c
		}
	}
	require.NotNil(t, newCookie)
	newSess := decodeSession(t, srv, newCookie)
	assert.NotEqual(t, sess.Credential.ScopedID, newSess.Credential.ScopedID)
	assert.NotEqual(t, session.IDKey(sess.SessionID), session.IDKey(newSess.SessionID))
}
