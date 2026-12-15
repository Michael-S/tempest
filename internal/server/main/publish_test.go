package servermain

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// publishFixture seeds Alice owning grain123 with a credential and a live
// session, redirects grainsDir to a temp tree, and returns the pieces. The
// public host tests write files under <grainsDir>/grain123/sandbox/www.
func publishFixture(t *testing.T) (
	srv *server,
	db database.DB,
	grainsDirPath string,
	cred types.Credential,
	cookie *http.Cookie,
) {
	t.Helper()
	db = openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	cred = addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	grainsDirPath = redirectGrainsDir(t)
	cookie = addLiveSession(t, srv, store, cred)
	return srv, db, grainsDirPath, cred, cookie
}

// writeSiteFile writes a file under the grain's sandbox/www directory.
func writeSiteFile(t *testing.T, grainsDirPath, name, content string) {
	t.Helper()
	full := filepath.Join(grainsDirPath, "grain123", "sandbox", "www", filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
}

// callGetPublicId drives HackSessionContext.getPublicId through a real
// client, so results are allocated the way an app's call allocates them.
func callGetPublicId(t *testing.T, srv *server) (publicID, hostname, autoURL string, isDemo bool) {
	t.Helper()
	impl := sessionCtxImpl{
		server:    srv,
		grainID:   "grain123",
		accountID: "id_alice",
	}
	client := hacksession.HackSessionContext_ServerToClient(impl)
	t.Cleanup(client.Release)
	fut, rel := client.GetPublicId(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	publicID, err = res.PublicId()
	require.NoError(t, err)
	hostname, err = res.Hostname()
	require.NoError(t, err)
	autoURL, err = res.AutoUrl()
	require.NoError(t, err)
	return publicID, hostname, autoURL, res.IsDemoUser()
}

// publishJSONPost sends a same-origin JSON POST with the given session cookie.
func publishJSONPost(
	t *testing.T,
	srv *server,
	cookie *http.Cookie,
	path string,
	body any,
) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest("POST", "http://example.com"+path, bytes.NewReader(raw))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// getPublished fetches a path from a public host. remoteAddr may be empty for
// the default httptest address.
func getPublished(t *testing.T, srv *server, publicID, path string) *httptest.ResponseRecorder {
	t.Helper()
	return publicRequest(t, srv, "GET", publicID, path, nil, "")
}

func publicRequest(
	t *testing.T,
	srv *server,
	method, publicID, path string,
	headers map[string]string,
	remoteAddr string,
) *httptest.ResponseRecorder {
	t.Helper()
	host := publicID + ".example.com"
	req := httptest.NewRequest(method, "http://"+host+path, nil)
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// publishGrain publishes grain123 as Alice through the real HTTP endpoint and
// returns the public id.
func publishGrain(t *testing.T, srv *server, cookie *http.Cookie, allowScripts bool) string {
	t.Helper()
	rec := publishJSONPost(t, srv, cookie, "/account/published-sites/publish", map[string]any{
		"grainId":      "grain123",
		"allowScripts": allowScripts,
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var payload publishedSiteJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	require.Len(t, payload.PublicID, 22)
	return payload.PublicID
}

func TestPublishCreatesSiteAndServes(t *testing.T) {
	srv, _, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "<h1>hello</h1>")
	writeSiteFile(t, dir, "sub/page.txt", "nested")

	publicID, hostname, autoURL, isDemo := callGetPublicId(t, srv)
	assert.Len(t, publicID, 22)
	assert.Equal(t, publicID+".example.com", hostname)
	assert.Equal(t, "http://"+publicID+".example.com", autoURL)
	assert.False(t, isDemo)

	// Stable across calls.
	again, _, _, _ := callGetPublicId(t, srv)
	assert.Equal(t, publicID, again)

	// The app asked for the id, but the owner has not published: 404.
	assert.Equal(t, http.StatusNotFound, getPublished(t, srv, publicID, "/").Code)

	// Publishing through the owner endpoint makes the site visible.
	publishedID := publishGrain(t, srv, cookie, false)
	assert.Equal(t, publicID, publishedID)

	rec := getPublished(t, srv, publicID, "/")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "<h1>hello</h1>", rec.Body.String())

	rec = getPublished(t, srv, publicID, "/sub/page.txt")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "nested", rec.Body.String())

	rec = getPublished(t, srv, publicID, "/sub/")
	require.Equal(t, http.StatusNotFound, rec.Code, "no directory listing or index in sub/")

	head := publicRequest(t, srv, "HEAD", publicID, "/", nil, "")
	assert.Equal(t, http.StatusOK, head.Code)
	assert.Empty(t, head.Body.String())
}

func TestPublicHostStripsCookies(t *testing.T) {
	srv, _, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	publicID := publishGrain(t, srv, cookie, false)

	rec := publicRequest(t, srv, "GET", publicID, "/", map[string]string{
		"Cookie": "sandstorm-grain-session=sealed-secret; sandstorm-session=user-cookie",
	}, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get("Set-Cookie"), "the public host must never set a cookie")
	for name := range rec.Header() {
		assert.False(t, strings.HasPrefix(strings.ToLower(name), "x-sandstorm-"),
			"the public host must not forward X-Sandstorm-* headers")
	}
	assert.Equal(t, "ok", rec.Body.String())
}

func TestPublicHostRejectsPost(t *testing.T) {
	srv, _, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	publicID := publishGrain(t, srv, cookie, false)

	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		rec := publicRequest(t, srv, method, publicID, "/", nil, "")
		assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, method)
		assert.Equal(t, "GET, HEAD", rec.Header().Get("Allow"), method)
	}
}

func TestRevokedSiteIs404(t *testing.T) {
	srv, db, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	publicID := publishGrain(t, srv, cookie, false)
	require.Equal(t, http.StatusOK, getPublished(t, srv, publicID, "/").Code)

	rec := publishJSONPost(t, srv, cookie, "/account/published-sites/"+publicID+"/unpublish", map[string]any{})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, http.StatusNotFound, getPublished(t, srv, publicID, "/").Code)

	// The row is kept with revokedAt set, then the purge deletes it after 30
	// days (R6).
	tx := beginTestTx(t, db)
	site, err := tx.PublishedSiteForGrainPath("grain123", "")
	require.NoError(t, err)
	require.NotNil(t, site.RevokedAt)
	assert.False(t, site.Published)
	require.NoError(t, tx.Rollback())

	// Purge at a simulated time 31 days later: cutoff is now - 30 days,
	// which is after revokedAt, so the row is deleted.
	srv.purgePublishedSitesBefore(time.Now().Add(31 * 24 * time.Hour).Add(-publishedSiteRetention))
	tx = beginTestTx(t, db)
	_, err = tx.PublishedSiteForGrainPath("grain123", "")
	assert.ErrorIs(t, err, database.ErrNoSuchPublishedSite)
}

func TestUnknownPublicId404(t *testing.T) {
	srv, _, _, _, _ := publishFixture(t)
	// A well-shaped but unknown public id.
	assert.Equal(t, http.StatusNotFound,
		getPublished(t, srv, "abcdefghijklmnopqrstuv", "/").Code)
	assert.Equal(t, http.StatusNotFound,
		getPublished(t, srv, "abcdefghijklmnopqrstuv", "/anything").Code)
}

func TestCSPHeadersSet(t *testing.T) {
	srv, _, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	publicID := publishGrain(t, srv, cookie, false)

	rec := getPublished(t, srv, publicID, "/")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "public, max-age=60", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
	csp := rec.Header().Get("Content-Security-Policy")
	assert.Contains(t, csp, "script-src 'none'")
	assert.Contains(t, csp, "default-src 'none'")

	// Republishing with allowScripts permits same-origin scripts only.
	require.Equal(t, http.StatusOK,
		publishJSONPost(t, srv, cookie, "/account/published-sites/publish", map[string]any{
			"grainId":      "grain123",
			"allowScripts": true,
		}).Code)
	csp = getPublished(t, srv, publicID, "/").Header().Get("Content-Security-Policy")
	assert.Contains(t, csp, "script-src 'self'")
}

func TestPublicHostRateLimit(t *testing.T) {
	srv, _, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	publicID := publishGrain(t, srv, cookie, false)

	const ip = "198.51.100.7:4000"
	for i := 0; i < publicIPPerMinuteLimit; i++ {
		rec := publicRequest(t, srv, "GET", publicID, "/", nil, ip)
		require.Equal(t, http.StatusOK, rec.Code, "request %d", i)
	}
	rec := publicRequest(t, srv, "GET", publicID, "/", nil, ip)
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)

	// Another client address is unaffected by this IP's limit.
	rec = publicRequest(t, srv, "GET", publicID, "/", nil, "203.0.113.9:4000")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestPublicHostRejectsSymlinkEscape(t *testing.T) {
	srv, _, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	secret := filepath.Join(dir, "grain123", "sandbox", "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("private"), 0o600))
	require.NoError(t, os.Symlink(secret, filepath.Join(dir, "grain123", "sandbox", "www", "leak.txt")))
	publicID := publishGrain(t, srv, cookie, false)

	assert.Equal(t, http.StatusNotFound, getPublished(t, srv, publicID, "/leak.txt").Code)

	// Path traversal is rejected by resolvePublicFile directly as well as
	// through the HTTP layer.
	wwwDir := filepath.Join(dir, "grain123", "sandbox", "www")
	for _, p := range []string{"/../secret.txt", "/..%2fsecret.txt", "/sub/../../secret.txt"} {
		_, ok := resolvePublicFile(wwwDir, p)
		assert.False(t, ok, p)
	}
}

func TestPublishSiteRequiresOwner(t *testing.T) {
	srv, db, dir, _, aliceCookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.Commit())
	_, store := srv, srv.sessionStore
	bobCookie := addLiveSession(t, srv, store, bobCred)

	// Bob does not own grain123: publish is refused.
	rec := publishJSONPost(t, srv, bobCookie, "/account/published-sites/publish", map[string]any{
		"grainId": "grain123",
	})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Bob's list contains no grain or site of Alice's.
	req := httptest.NewRequest("GET", "http://example.com/account/published-sites", nil)
	req.Host = "example.com"
	req.AddCookie(bobCookie)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var list publishedSitesResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	assert.Empty(t, list.Sites)
	assert.Empty(t, list.Grains)

	// Alice publishes; Bob cannot unpublish her site.
	publicID := publishGrain(t, srv, aliceCookie, false)
	rec = publishJSONPost(t, srv, bobCookie, "/account/published-sites/"+publicID+"/unpublish", map[string]any{})
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, http.StatusOK, getPublished(t, srv, publicID, "/").Code)

	// The owner routes require a session.
	req = httptest.NewRequest("GET", "http://example.com/account/published-sites", nil)
	req.Host = "example.com"
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestPublishedSiteListShowsOwnedGrains(t *testing.T) {
	srv, _, _, _, cookie := publishFixture(t)
	req := httptest.NewRequest("GET", "http://example.com/account/published-sites", nil)
	req.Host = "example.com"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var list publishedSitesResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Grains, 1)
	assert.Equal(t, "grain123", list.Grains[0].ID)
	assert.Empty(t, list.Sites)
}

func TestTrashedGrainPublicSiteIs404(t *testing.T) {
	srv, db, dir, _, cookie := publishFixture(t)
	writeSiteFile(t, dir, "index.html", "ok")
	publicID := publishGrain(t, srv, cookie, false)
	require.Equal(t, http.StatusOK, getPublished(t, srv, publicID, "/").Code)

	// Trash the grain: the public URL stops serving (the sandbox is gone
	// anyway, but the lookup must not serve a trashed grain).
	tx := beginTestTx(t, db)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())
	assert.Equal(t, http.StatusNotFound, getPublished(t, srv, publicID, "/").Code)
}

// Compile-time check that the session context still implements the full
// HackSessionContext interface with the real getPublicId.
var _ hacksession.HackSessionContext_Server = sessionCtxImpl{}

// Keep capnp imported for the message builder used in test helpers elsewhere.
var _ = capnp.Struct{}
