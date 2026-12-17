package servermain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/server/session"
)

// Two valid-looking 22-character base64url tab ids.
const (
	testTabIDA = "AAAAAAAAAAAAAAAAAAAAAA"
	testTabIDB = "BBBBBBBBBBBBBBBBBBBBBB"
)

// sandstormInit performs the shell's /_sandstorm-init request: the grain
// session token comes from the query, as does an optional tab id.
func sandstormInit(t *testing.T, srv *server, store session.Store, extraQuery string) *httptest.ResponseRecorder {
	t.Helper()
	token, err := session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid"),
		AccountID: "id_alice",
	}.Seal(store)
	require.NoError(t, err)

	req := httptest.NewRequest(
		"GET",
		"http://ui-abc.example.com/_sandstorm-init?sandstorm-sid="+
			url.QueryEscape(token)+"&path=%2F"+extraQuery,
		nil,
	)
	req.Host = "ui-abc.example.com"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// grainSessionFromResponse unseals the grain session cookie the response set.
func grainSessionFromResponse(t *testing.T, store session.Store, rec *httptest.ResponseRecorder) session.GrainSession {
	t.Helper()
	var zero session.GrainSession
	var c *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == zero.CookieName() {
			c = ck
		}
	}
	require.NotNil(t, c, "response did not set the grain session cookie")
	require.NoError(t, zero.Unseal(store, session.Payload{
		CookieName: c.Name,
		Data:       c.Value,
	}))
	return zero
}

func TestTabIDFromQueryIsStored(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)

	rec := sandstormInit(t, srv, store, "&sandstorm-tab="+testTabIDA)
	require.Equal(t, http.StatusSeeOther, rec.Code, "init must redirect")

	sess := grainSessionFromResponse(t, store, rec)
	assert.Equal(t, testTabIDA, sess.TabID)
}

func TestTabIDGeneratedWhenAbsent(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)

	rec := sandstormInit(t, srv, store, "")
	require.Equal(t, http.StatusSeeOther, rec.Code)

	sess := grainSessionFromResponse(t, store, rec)
	assert.NotEmpty(t, sess.TabID, "a missing tab id must be replaced, not stored empty")
	assert.True(t, validTabID(sess.TabID), "generated tab id %q is not base64url of sane length", sess.TabID)
}

func TestTabIDRejectsGarbage(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)

	rec := sandstormInit(t, srv, store, "&sandstorm-tab="+url.QueryEscape("<script>"))
	require.Equal(t, http.StatusSeeOther, rec.Code)

	sess := grainSessionFromResponse(t, store, rec)
	assert.NotEqual(t, "<script>", sess.TabID, "garbage from the query must not be stored")
	assert.True(t, validTabID(sess.TabID),
		"the replacement for garbage must itself be a valid id, got %q", sess.TabID)
}

// TestInitRejectsInvalidSID covers an unsealable sandstorm-sid: the handler
// must stop at the 401 instead of falling through to set a grain session
// cookie and redirect.
func TestInitRejectsInvalidSID(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	req := httptest.NewRequest(
		"GET",
		"http://ui-abc.example.com/_sandstorm-init?sandstorm-sid=not-a-valid-token&path=%2F",
		nil,
	)
	req.Host = "ui-abc.example.com"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, rec.Header().Get("Location"), "a rejected init must not redirect")

	var zero session.GrainSession
	for _, c := range rec.Result().Cookies() {
		assert.NotEqual(t, zero.CookieName(), c.Name,
			"a rejected init must not set the grain session cookie")
	}
	assert.NotContains(t, rec.Body.String(), "<a href=",
		"the body must be the 401 message, not a redirect page")
}

// TestValidTabIDRejectsNewlines locks the tab-id rule the wasm shell's
// validTabID also implements: base64.RawURLEncoding ignores CR/LF, so without
// an explicit check a newline-padded id would pass the length and decode test.
func TestValidTabIDRejectsNewlines(t *testing.T) {
	for _, id := range []string{testTabIDA, "AAAAAAAAAAAAAAAA", strings.Repeat("a", 64)} {
		assert.True(t, validTabID(id), "validTabID(%q) should accept", id)
	}
	for _, id := range []string{
		"",
		"abc",
		strings.Repeat("A", 65),
		testTabIDA + "\n",
		"\r" + testTabIDA,
		testTabIDA + "\r\n",
		testTabIDA[:21] + "=",
	} {
		assert.False(t, validTabID(id), "validTabID(%q) should reject", id)
	}
}

// openGrainSession calls getWebSession for grain123 as its owner, with the
// given tab id, using a fake container.
func openGrainSession(t *testing.T, srv *server, tabID string) capnp.Client {
	t.Helper()
	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_alice",
			TabID:     tabID,
		},
	)
	require.NoError(t, err)
	return capnp.Client(ws)
}

func grainSessionCount(srv *server) int {
	n := 0
	srv.state.With(func(state *serverState) {
		n = len(state.grainSessions)
	})
	return n
}

func TestTwoTabsTwoSessions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	wsA := openGrainSession(t, srv, testTabIDA)
	defer wsA.Release()
	wsB := openGrainSession(t, srv, testTabIDB)
	defer wsB.Release()

	assert.False(t, wsA.IsSame(wsB), "two tabs must get two WebSessions")
	assert.Equal(t, 2, grainSessionCount(srv))
	assert.Equal(t, testTabIDB, view.gotTabID, "the app must be told which tab the session is for")
}

func TestSameTabReusesSession(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	first := openGrainSession(t, srv, testTabIDA)
	defer first.Release()
	second := openGrainSession(t, srv, testTabIDA)
	defer second.Release()

	assert.True(t, first.IsSame(second), "reloading a tab must reuse its WebSession")
	assert.Equal(t, 1, grainSessionCount(srv))
	assert.Equal(t, testTabIDA, view.gotTabID)
}

// TestGeneratedTabIDReachesTheApp covers a cookie minted before tab ids
// existed: getWebSession must invent one rather than hand the app "".
func TestGeneratedTabIDReachesTheApp(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ws := openGrainSession(t, srv, "")
	defer ws.Release()

	assert.NotEmpty(t, view.gotTabID)
	assert.True(t, validTabID(view.gotTabID), "got %q", view.gotTabID)
}
