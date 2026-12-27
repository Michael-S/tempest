package servermain

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// apiTokenTestWebSession is a minimal app WebSession for serving tests. Get
// returns a fixed body and records the cookies the app was given; Post can
// emulate an app refusing a write when the session lacks the write
// permission. setCookie makes every response try to set a cookie, so the
// tests can assert the platform strips it.
type apiTokenTestWebSession struct {
	unimplementedWebSession

	view         *fakeMainView
	body         string
	setCookie    bool
	requireWrite bool

	mu         sync.Mutex
	gotCookies []string
	gotPath    string

	// shutdown is set when the server drops the session capability, so
	// teardown tests can assert the WebSession is released.
	shutdown atomic.Bool
}

func (w *apiTokenTestWebSession) Shutdown() { w.shutdown.Store(true) }

func (w *apiTokenTestWebSession) Get(ctx context.Context, p websession.WebSession_get) error {
	wsCtx, err := p.Args().Context()
	if err != nil {
		return err
	}
	cookies, err := wsCtx.Cookies()
	if err != nil {
		return err
	}
	path, _ := p.Args().Path()
	w.mu.Lock()
	w.gotCookies = w.gotCookies[:0]
	w.gotPath = path
	for i := 0; i < cookies.Len(); i++ {
		key, err := cookies.At(i).Key()
		if err != nil {
			w.mu.Unlock()
			return err
		}
		w.gotCookies = append(w.gotCookies, key.Text())
	}
	w.mu.Unlock()
	return w.writeResponse(p.AllocResults, false)
}

func (w *apiTokenTestWebSession) Post(ctx context.Context, p websession.WebSession_post) error {
	forbidden := false
	if w.requireWrite {
		w.mu.Lock()
		perms := append([]bool(nil), w.view.gotPermissions...)
		w.mu.Unlock()
		forbidden = len(perms) < 2 || !perms[1]
	}
	return w.writeResponse(p.AllocResults, forbidden)
}

func (w *apiTokenTestWebSession) writeResponse(
	alloc func() (websession.Response, error),
	forbidden bool,
) error {
	response, err := alloc()
	if err != nil {
		return err
	}
	if forbidden {
		response.SetClientError()
		ce := response.ClientError()
		ce.SetStatusCode(websession.ClientErrorCode_forbidden)
		return ce.SetDescriptionHtml("forbidden by app")
	}
	response.SetContent()
	content := response.Content()
	content.SetStatusCode(websession.SuccessCode_ok)
	_ = content.SetMimeType("text/plain")
	if err := content.Body().SetBytes([]byte(w.body)); err != nil {
		return err
	}
	if w.setCookie {
		cookies, err := response.NewSetCookies(1)
		if err != nil {
			return err
		}
		c := cookies.At(0)
		if err := c.SetName("appcookie"); err != nil {
			return err
		}
		if err := c.SetValue("must-not-reach-client"); err != nil {
			return err
		}
		if err := c.SetPath("/"); err != nil {
			return err
		}
	}
	return nil
}

type apiTokenServeFixture struct {
	*apiTokenFixture
	view *fakeMainView
	ws   *apiTokenTestWebSession
}

func newAPITokenServeFixture(t *testing.T) *apiTokenServeFixture {
	t.Helper()
	f := newAPITokenFixture(t)
	ws := &apiTokenTestWebSession{body: "hello from app"}
	view := &fakeMainView{
		permissionCount:  3,
		permissionNames:  []string{"read", "write", "admin"},
		webSessionServer: ws,
	}
	ws.view = view
	installFakeContainer(f.srv, view)
	return &apiTokenServeFixture{apiTokenFixture: f, view: view, ws: ws}
}

func apiTokenHostFor(token string) string {
	return token + ".example.com"
}

// tokenHostRequest sends one request to <token>.<root>.
func tokenHostRequest(
	t *testing.T,
	srv *server,
	method, token, path string,
	headers map[string]string,
) *httptest.ResponseRecorder {
	t.Helper()
	host := apiTokenHostFor(token)
	req := httptest.NewRequest(method, path, nil)
	req.Host = host
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
		req.Header.Set("Content-Length", "0")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// bearerRequest sends one request to the root host with Authorization: Bearer.
func bearerRequest(
	t *testing.T,
	srv *server,
	method, path, token string,
	headers map[string]string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Host = "example.com"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// TestTokenHostServesGrain covers R1: <token>.<root> reaches the grain's
// WebSession with the token's permissions (and the identity headers' source
// data, M4-01), and records the token's last use (R8).
func TestTokenHostServesGrain(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "host token",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/hello", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "hello from app", rec.Body.String())
	assert.Equal(t, []bool{true, false, false}, f.view.gotPermissions)
	assert.Equal(t, identityIDForAccount("id_alice"), f.view.gotIdentityID)
	require.True(t, f.view.gotContext.IsValid())
	assert.Equal(t, []bool{true, false, false},
		readSharedPermissions(context.Background(), t, f.view.gotContext))

	row := apiTokenRow(t, f.db, apiTokenHash(created.Token))
	require.NotNil(t, row.LastUsedAt)
}

// TestBearerTokenServesGrain covers R2: Authorization: Bearer on the root
// host serves the grain, and a token in the wrong delivery form is refused
// (not retried in the other form).
func TestBearerTokenServesGrain(t *testing.T) {
	f := newAPITokenServeFixture(t)
	bearerTok := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "bearer token",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "bearer",
	})
	hostTok := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "host token",
		"grainId":     "grain123",
		"permissions": []bool{true, true, false},
		"delivery":    "host",
	})

	rec := bearerRequest(t, f.srv, http.MethodGet, "/hello", bearerTok.Token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "hello from app", rec.Body.String())
	assert.Equal(t, []bool{true, false, false}, f.view.gotPermissions)

	// The bearer token presented as a host label is refused.
	hostForm := tokenHostRequest(t, f.srv, http.MethodGet, bearerTok.Token, "/hello", nil)
	assert.Equal(t, http.StatusForbidden, hostForm.Code)

	// The host token presented as a bearer credential is refused.
	wrongBearer := bearerRequest(t, f.srv, http.MethodGet, "/hello", hostTok.Token, nil)
	assert.Equal(t, http.StatusForbidden, wrongBearer.Code)

	// An unknown bearer token fails closed.
	unknown := bearerRequest(t, f.srv, http.MethodGet, "/hello", strings.Repeat("A", 43), nil)
	assert.Equal(t, http.StatusForbidden, unknown.Code)
}

// TestRevokedToken403 covers revocation failing closed on both deliveries.
func TestRevokedToken403(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "revoke me",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	require.Equal(t, http.StatusOK,
		tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil).Code)

	revoke := apiTokenRequest(t, f.srv, http.MethodPost,
		"/account/api-tokens/"+created.ID+"/revoke", f.cookie, nil)
	require.Equal(t, http.StatusOK, revoke.Code, revoke.Body.String())

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotContains(t, rec.Body.String(), created.Token,
		"the 403 must not echo the token")
}

// TestExpiredToken403 covers an expired token failing closed.
func TestExpiredToken403(t *testing.T) {
	f := newAPITokenServeFixture(t)
	plain := base64.RawURLEncoding.EncodeToString(tokenutil.GenToken())
	hash := apiTokenHash(plain)
	now := time.Now()
	past := now.Add(-time.Hour)
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddAPIToken(database.APIToken{
		TokenHash:   hash,
		AccountID:   types.AccountID("id_alice"),
		GrainID:     types.GrainID("grain123"),
		Label:       "expired",
		Permissions: []bool{true, false, false},
		Delivery:    database.APITokenDeliveryHost,
		CreatedAt:   now.Add(-2 * time.Hour),
		ExpiresAt:   &past,
	}))
	require.NoError(t, tx.Commit())

	rec := tokenHostRequest(t, f.srv, http.MethodGet, plain, "/", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestDisabledAccountToken403 covers the Pitfall's disabled-account check.
func TestDisabledAccountToken403(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "disabled account",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetAccountDisabled("id_alice", true, time.Now()))
	require.NoError(t, tx.Commit())

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestAPITokenLastUsedThrottled covers R8: lastUsedAt is written once per
// minute, not on every request.
func TestAPITokenLastUsedThrottled(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "last used",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	require.Equal(t, http.StatusOK,
		tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil).Code)
	first := apiTokenRow(t, f.db, apiTokenHash(created.Token)).LastUsedAt
	require.NotNil(t, first)

	// Wait past the one-second timestamp resolution, then send another
	// request inside the one-minute window: the row must not change.
	time.Sleep(1100 * time.Millisecond)
	require.Equal(t, http.StatusOK,
		tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil).Code)
	still := apiTokenRow(t, f.db, apiTokenHash(created.Token)).LastUsedAt
	require.NotNil(t, still)
	assert.True(t, first.Equal(*still), "a request inside the window must not touch lastUsedAt")

	// Past the window a new request updates it again.
	f.srv.apiTokenTouchLimiter.SetClock(func() time.Time {
		return time.Now().Add(2 * time.Minute)
	})
	require.Equal(t, http.StatusOK,
		tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil).Code)
	later := apiTokenRow(t, f.db, apiTokenHash(created.Token)).LastUsedAt
	require.NotNil(t, later)
	assert.True(t, later.After(*first))
}

// TestTokenPermissionsEnforced covers R1/R5's permission authority: a
// read-only token reaches the app with only the read permission, so an app
// that requires write refuses POST, while a token holding write succeeds.
func TestTokenPermissionsEnforced(t *testing.T) {
	f := newAPITokenServeFixture(t)
	f.ws.requireWrite = true

	readOnly := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "read only",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	get := tokenHostRequest(t, f.srv, http.MethodGet, readOnly.Token, "/", nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	assert.Equal(t, []bool{true, false, false}, f.view.gotPermissions)
	post := tokenHostRequest(t, f.srv, http.MethodPost, readOnly.Token, "/", nil)
	assert.Equal(t, http.StatusForbidden, post.Code,
		"a read-only token must not be able to POST")

	writable := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "read write",
		"grainId":     "grain123",
		"permissions": []bool{true, true, false},
		"delivery":    "host",
	})
	postWritable := tokenHostRequest(t, f.srv, http.MethodPost, writable.Token, "/", nil)
	require.Equal(t, http.StatusOK, postWritable.Code, postWritable.Body.String())
}

// TestNoCookiesInTokenResponses covers R1/R5: a token request carries no
// cookie into the app and a Set-Cookie from the app never reaches the client.
func TestNoCookiesInTokenResponses(t *testing.T) {
	f := newAPITokenServeFixture(t)
	f.ws.setCookie = true
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "cookies",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", map[string]string{
		"Cookie": "sandstorm-grain-session=should-be-stripped; other=value",
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Result().Cookies(), "no Set-Cookie may reach the client")
	assert.Empty(t, rec.Header().Get("Set-Cookie"))
	assert.Empty(t, f.ws.gotCookies, "the app must not see the browser's cookies")
}

// TestCORSHeaders covers R4: a preflight on a token host gets the wildcard
// origin and the allowed headers; the actual token-host response also carries
// the wildcard origin, while a bearer response on the root host does not.
func TestCORSHeaders(t *testing.T) {
	f := newAPITokenServeFixture(t)
	hostTok := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "cors host",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	bearerTok := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "cors bearer",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "bearer",
	})

	preflight := tokenHostRequest(t, f.srv, http.MethodOptions, hostTok.Token, "/api", map[string]string{
		"Origin":                        "https://caller.example",
		"Access-Control-Request-Method": "POST",
	})
	assert.Equal(t, http.StatusNoContent, preflight.Code)
	assert.Equal(t, "*", preflight.Header().Get("Access-Control-Allow-Origin"))
	allowHeaders := preflight.Header().Get("Access-Control-Allow-Headers")
	assert.Contains(t, allowHeaders, "Authorization")
	assert.Contains(t, allowHeaders, "Content-Type")
	assert.Equal(t, "600", preflight.Header().Get("Access-Control-Max-Age"))

	get := tokenHostRequest(t, f.srv, http.MethodGet, hostTok.Token, "/", nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	assert.Equal(t, "*", get.Header().Get("Access-Control-Allow-Origin"))

	bearer := bearerRequest(t, f.srv, http.MethodGet, "/", bearerTok.Token, nil)
	require.Equal(t, http.StatusOK, bearer.Code, bearer.Body.String())
	assert.Empty(t, bearer.Header().Get("Access-Control-Allow-Origin"),
		"the root host carries cookies; it must not get a wildcard origin")
}

// TestAPITokenRateLimit covers R7: 600 requests/minute per token, then 429.
func TestAPITokenRateLimit(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "limit",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	for i := 0; i < apiTokenPerMinuteLimit; i++ {
		rec := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil)
		require.Equal(t, http.StatusOK, rec.Code, "request %d: %s", i, rec.Body.String())
	}
	over := tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/", nil)
	assert.Equal(t, http.StatusTooManyRequests, over.Code)

	// A second token has its own bucket.
	other := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "limit other",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	require.Equal(t, http.StatusOK,
		tokenHostRequest(t, f.srv, http.MethodGet, other.Token, "/", nil).Code)
}

// TestAPITokenAuditSampling covers R6: one audit row per 100 requests for a
// token, naming the hash and never the token.
func TestAPITokenAuditSampling(t *testing.T) {
	f := newAPITokenServeFixture(t)
	created := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "audit sampling",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})

	countUseRows := func() []database.AuditEntry {
		t.Helper()
		tx, err := f.db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		rows, err := tx.ListAudit(1000)
		require.NoError(t, err)
		var out []database.AuditEntry
		for _, row := range rows {
			if row.Action == auditActionAPITokenUse {
				out = append(out, row)
			}
		}
		return out
	}

	for i := 1; i <= 99; i++ {
		require.Equal(t, http.StatusOK,
			tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/x", nil).Code)
	}
	assert.Empty(t, countUseRows(), "no audit row before the 100th request")

	require.Equal(t, http.StatusOK,
		tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/x", nil).Code)
	rows := countUseRows()
	require.Len(t, rows, 1, "exactly one audit row at the 100th request")
	assert.Equal(t, created.ID, rows[0].Target)
	assert.Equal(t, types.AccountID("id_alice"), rows[0].Actor)
	assert.Contains(t, rows[0].Detail, "GET /x")
	assert.NotContains(t, rows[0].Detail, created.Token)

	for i := 1; i <= 99; i++ {
		require.Equal(t, http.StatusOK,
			tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/x", nil).Code)
	}
	assert.Len(t, countUseRows(), 1, "still one row at the 199th request")
	require.Equal(t, http.StatusOK,
		tokenHostRequest(t, f.srv, http.MethodGet, created.Token, "/x", nil).Code)
	assert.Len(t, countUseRows(), 2, "a second row at the 200th request")
}

// TestTokenHostCannotReachCapnpApi covers the Pitfall: neither the token host
// nor a bearer request on the root host can open the shell's capnp websocket.
func TestTokenHostCannotReachCapnpApi(t *testing.T) {
	f := newAPITokenServeFixture(t)
	hostTok := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "capnp host",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "host",
	})
	bearerTok := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "capnp bearer",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "bearer",
	})

	hostReq := capnpAPIRequest(t, apiTokenHostFor(hostTok.Token), "")
	hostRec := serveHTTP(t, f.srv, hostReq)
	assert.Equal(t, http.StatusNotFound, hostRec.Code)
	assert.NotEmpty(t, hostRec.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, hostRec.Result().Cookies())

	bearerReq := capnpAPIRequest(t, "example.com", "")
	bearerReq.Header.Set("Authorization", "Bearer "+bearerTok.Token)
	bearerRec := serveHTTP(t, f.srv, bearerReq)
	assert.Equal(t, http.StatusNotFound, bearerRec.Code)
	assert.NotEqual(t, http.StatusSwitchingProtocols, bearerRec.Code)
}

// TestAccountWideTokenChecksPerGrainPermissions covers R3: an account-wide
// token names its grain with X-Tempest-Grain and re-resolves the account's
// live permissions on every request.
func TestAccountWideTokenChecksPerGrainPermissions(t *testing.T) {
	f := newAPITokenServeFixture(t)
	wide := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":    "account wide",
		"delivery": "bearer",
	})
	require.True(t, wide.AccountWide)
	require.Empty(t, wide.Permissions)

	// The owner gets every permission on the named grain.
	rec := bearerRequest(t, f.srv, http.MethodGet, "/", wide.Token,
		map[string]string{apiTokenGrainHeader: "grain123"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []bool{true, true, true}, f.view.gotPermissions)

	// Without the grain header an account-wide token cannot pick a grain.
	noGrain := bearerRequest(t, f.srv, http.MethodGet, "/", wide.Token, nil)
	assert.Equal(t, http.StatusForbidden, noGrain.Code)
	unknownGrain := bearerRequest(t, f.srv, http.MethodGet, "/", wide.Token,
		map[string]string{apiTokenGrainHeader: "grain404"})
	assert.Equal(t, http.StatusForbidden, unknownGrain.Code)

	// A named token refuses a header naming another grain.
	named := createAPIToken(t, f.apiTokenFixture, f.cookie, map[string]any{
		"label":       "named",
		"grainId":     "grain123",
		"permissions": []bool{true, false, false},
		"delivery":    "bearer",
	})
	mismatch := bearerRequest(t, f.srv, http.MethodGet, "/", named.Token,
		map[string]string{apiTokenGrainHeader: "grain404"})
	assert.Equal(t, http.StatusForbidden, mismatch.Code)

	// Bob's account-wide token follows Bob's live grant, including a change
	// and a revocation.
	bobCookie := addAPITokenSession(t, f.apiTokenFixture, "id_bob", types.RoleUser, nil)
	addBobGrant := func(perms []bool) {
		t.Helper()
		tx, err := f.db.Begin()
		require.NoError(t, err)
		require.NoError(t, tx.AddGrant(database.Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: perms,
			CreatedAt:   time.Now(),
		}))
		require.NoError(t, tx.Commit())
	}
	addBobGrant([]bool{true, false, false})
	bobTok := createAPIToken(t, f.apiTokenFixture, bobCookie, map[string]any{
		"label":    "bob wide",
		"delivery": "bearer",
	})
	bobRec := bearerRequest(t, f.srv, http.MethodGet, "/", bobTok.Token,
		map[string]string{apiTokenGrainHeader: "grain123"})
	require.Equal(t, http.StatusOK, bobRec.Code, bobRec.Body.String())
	assert.Equal(t, []bool{true, false, false}, f.view.gotPermissions)

	addBobGrant([]bool{true, true, false})
	bobRec = bearerRequest(t, f.srv, http.MethodGet, "/", bobTok.Token,
		map[string]string{apiTokenGrainHeader: "grain123"})
	require.Equal(t, http.StatusOK, bobRec.Code, bobRec.Body.String())
	assert.Equal(t, []bool{true, true, false}, f.view.gotPermissions)

	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.RemoveGrant("grain123", "id_bob", "id_alice"))
	require.NoError(t, tx.Commit())
	revoked := bearerRequest(t, f.srv, http.MethodGet, "/", bobTok.Token,
		map[string]string{apiTokenGrainHeader: "grain123"})
	assert.Equal(t, http.StatusForbidden, revoked.Code)

	// A trashed grain is refused even for an owner's account-wide token.
	tx, err = f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())
	trashed := bearerRequest(t, f.srv, http.MethodGet, "/", wide.Token,
		map[string]string{apiTokenGrainHeader: "grain123"})
	assert.Equal(t, http.StatusForbidden, trashed.Code)
}

// TestTieToUserCappedByTokenPermissions covers the M6-03b decision that a
// tied capability on a token session may not require a permission outside the
// token's set, even when the account's live grant is wider.
func TestTieToUserCappedByTokenPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, true, true})
	srv, _ := newTestServer(t, db)
	clock := time.Unix(1_700_000_000, 0)

	client := grain.SessionContext_ServerToClient(sessionCtxImpl{
		perms:         []bool{true, false, false},
		permissionCap: []bool{true, false, false},
		accountID:     "id_bob",
		grainID:       "grain123",
		server:        srv,
		now:           func() time.Time { return clock },
	})
	t.Cleanup(client.Release)

	// A tie requiring write is refused even though Bob's live grant has it.
	writeRes, writeRel := tieCap(t, client,
		capnp.Client(utilcp.Getter_ServerToClient(permsGetter{perms: []bool{true}})),
		[]bool{true, true})
	defer writeRel()
	writeTied := writeRes.TiedCap()
	defer writeTied.Release()
	err := callTiedGetter(t, writeTied)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission revoked")

	// A tie requiring only the token's read bit still works.
	readRes, readRel := tieCap(t, client,
		capnp.Client(utilcp.Getter_ServerToClient(permsGetter{perms: []bool{true}})),
		[]bool{true})
	defer readRel()
	readTied := readRes.TiedCap()
	defer readTied.Release()
	assert.NoError(t, callTiedGetter(t, readTied))
}
