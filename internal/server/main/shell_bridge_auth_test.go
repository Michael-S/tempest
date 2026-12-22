package servermain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// shellLocaleGet builds a GET /shell/api/locale/{locale} request.
func shellLocaleGet(locale string, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet,
		"http://example.com/shell/api/locale/"+locale, nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

// TestShellLocaleEndpoint covers M12-03 R1: a live (user or guest) session
// gets the matched catalog in the catalog file's JSON shape; an unknown locale
// falls back to English; no session is 401 JSON.
func TestShellLocaleEndpoint(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))

	type localeResponse struct {
		Locale   string         `json:"locale"`
		Messages map[string]any `json:"messages"`
	}

	for _, tc := range []struct {
		name   string
		locale string
		want   string
	}{
		{name: "known locale", locale: "en", want: "en"},
		{name: "primary subtag", locale: "en-US", want: "en"},
		{name: "unknown fallback", locale: "zz-ZZ", want: "en"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveHTTP(t, srv, shellLocaleGet(tc.locale, cookie))
			require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
			assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

			var body localeResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body),
				"body: %s", rec.Body.String())
			assert.Equal(t, tc.want, body.Locale)
			assert.Equal(t, "Loading...", body.Messages["common.loading"])

			// Plural messages keep their object shape, not a flattened string.
			plural, ok := body.Messages["share.permission_count"].(map[string]any)
			require.True(t, ok, "plural message is not an object: %#v",
				body.Messages["share.permission_count"])
			one, _ := plural["one"].(string)
			other, _ := plural["other"].(string)
			assert.NotEmpty(t, one)
			assert.NotEmpty(t, other)
		})
	}

	// A guest session is a live session and may read the catalog.
	guestRec := serveHTTP(t, srv, shellBootstrapRequest("192.0.2.10:5555"))
	require.Equal(t, http.StatusOK, guestRec.Code)
	guestCookie := sessionCookieFrom(guestRec, (session.UserSession{}).CookieName())
	require.NotNil(t, guestCookie)
	guestLocale := serveHTTP(t, srv, shellLocaleGet("en", guestCookie))
	assert.Equal(t, http.StatusOK, guestLocale.Code)

	// No live session: 401 JSON, never a catalog.
	assertJSONError(t, serveHTTP(t, srv, shellLocaleGet("en", nil)), http.StatusUnauthorized)
}

// TestShellLoginEmailSendsToken covers M12-03 R2: the JSON bridge sends the
// same login-token mail as the capnp method, requires the CSRF header, and
// rejects an invalid address with 400 without sending.
func TestShellLoginEmailSendsToken(t *testing.T) {
	t.Setenv("DEMO_MODE", "")
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))

	var sent []sentEmail
	srv.smtpSend = func(cfg SMTPConfig, to []string, raw []byte) error {
		sent = append(sent, sentEmail{cfg: cfg, envelope: to, raw: raw})
		return nil
	}
	csrf := csrfFor(t, srv, cookie)

	post := func(body string, header string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost,
			"http://example.com/shell/api/login/email", strings.NewReader(body))
		req.Host = "example.com"
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set("X-Tempest-CSRF", header)
		}
		return serveHTTP(t, srv, req)
	}

	// Missing CSRF is refused before anything is sent.
	assertJSONError(t, post(`{"address":"alice@example.com"}`, ""), http.StatusForbidden)
	assert.Empty(t, sent)

	// Invalid address: 400 with the validation message, nothing sent.
	badRec := post(`{"address":"not an address"}`, csrf)
	assertJSONError(t, badRec, http.StatusBadRequest)
	var badBody map[string]string
	require.NoError(t, json.Unmarshal(badRec.Body.Bytes(), &badBody))
	assert.Equal(t, "invalid email address", badBody["error"])
	assert.Empty(t, sent)

	// A valid request sends one mail to the address with a login link.
	rec := post(`{"address":"alice@example.com"}`, csrf)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Empty(t, rec.Result().Cookies(), "sending a token must not change the session")
	var okBody map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &okBody))
	assert.Empty(t, okBody)

	require.Len(t, sent, 1)
	assert.Equal(t, []string{"alice@example.com"}, sent[0].envelope)
	raw := string(sent[0].raw)
	assert.Contains(t, raw, "To: alice@example.com")
	assert.Contains(t, raw, "Subject: Email Login Token")
	assert.Contains(t, raw, "Login in as alice@example.com by visiting:")
	assert.Contains(t, raw, "http://example.com/login/email/")
}

// TestShellLoginEmailDemoRefused covers M12-03 R2: demo mode disables token
// email on the bridge too, with 403 and no SMTP send.
func TestShellLoginEmailDemoRefused(t *testing.T) {
	t.Setenv("DEMO_MODE", "true")
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))

	var sent []sentEmail
	srv.smtpSend = func(cfg SMTPConfig, to []string, raw []byte) error {
		sent = append(sent, sentEmail{cfg: cfg, envelope: to, raw: raw})
		return nil
	}
	csrf := csrfFor(t, srv, cookie)

	req := httptest.NewRequest(http.MethodPost,
		"http://example.com/shell/api/login/email",
		strings.NewReader(`{"address":"alice@example.com"}`))
	req.Host = "example.com"
	req.AddCookie(cookie)
	req.Header.Set("X-Tempest-CSRF", csrf)
	rec := serveHTTP(t, srv, req)
	assertJSONError(t, rec, http.StatusForbidden)
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Contains(t, body["error"], "email sending is disabled in demo mode")
	assert.Empty(t, sent)
}

// shellLoginEmailPost sends a POST /shell/api/login/email for address from
// the session behind cookie.
func shellLoginEmailPost(t *testing.T, srv *server, cookie *http.Cookie, csrf, address string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost,
		"http://example.com/shell/api/login/email",
		strings.NewReader(`{"address":`+strconv.Quote(address)+`}`))
	req.Host = "example.com"
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tempest-CSRF", csrf)
	return serveHTTP(t, srv, req)
}

// recordingSMTP installs an smtpSend fake on srv and returns a pointer to the
// captured sends.
func recordingSMTP(srv *server) *[]sentEmail {
	sent := &[]sentEmail{}
	srv.smtpSend = func(cfg SMTPConfig, to []string, raw []byte) error {
		*sent = append(*sent, sentEmail{cfg: cfg, envelope: to, raw: raw})
		return nil
	}
	return sent
}

// TestShellLoginEmailRateLimitedByAddress covers M13-04 R1/R2: five sends to
// one normalized address per window succeed, the sixth (even in different
// case) is 429 JSON and sends nothing, and another session can still mail a
// different address.
func TestShellLoginEmailRateLimitedByAddress(t *testing.T) {
	t.Setenv("DEMO_MODE", "")
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	otherCookie := addLiveSession(t, srv, store, devCred("bob"))
	sent := recordingSMTP(srv)
	csrf := csrfFor(t, srv, cookie)
	otherCSRF := csrfFor(t, srv, otherCookie)

	for i := 0; i < 5; i++ {
		rec := shellLoginEmailPost(t, srv, cookie, csrf, "alice@example.com")
		require.Equal(t, http.StatusOK, rec.Code, "attempt %d: %s", i+1, rec.Body.String())
	}
	require.Len(t, *sent, 5)

	// Case-variant of the same address shares the quota and is refused
	// without consuming the mail relay.
	rec := shellLoginEmailPost(t, srv, cookie, csrf, "ALICE@Example.com")
	assertJSONError(t, rec, http.StatusTooManyRequests)
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Contains(t, body["error"], "too many login email requests")
	assert.Len(t, *sent, 5, "a rate-limited request must not send mail")

	// A different session mailing a different address is unaffected.
	rec = shellLoginEmailPost(t, srv, otherCookie, otherCSRF, "bob@example.com")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Len(t, *sent, 6)
}

// TestShellLoginEmailRateLimitedBySession covers M13-04 R1/R2: one session
// may mail ten distinct addresses per hour; the eleventh is refused and does
// not charge that address's quota, and another session can still send to it.
func TestShellLoginEmailRateLimitedBySession(t *testing.T) {
	t.Setenv("DEMO_MODE", "")
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	otherCookie := addLiveSession(t, srv, store, devCred("bob"))
	sent := recordingSMTP(srv)
	csrf := csrfFor(t, srv, cookie)
	otherCSRF := csrfFor(t, srv, otherCookie)

	for i := 0; i < loginEmailSourceLimit; i++ {
		rec := shellLoginEmailPost(t, srv, cookie, csrf,
			"recipient"+strconv.Itoa(i)+"@example.com")
		require.Equal(t, http.StatusOK, rec.Code, "attempt %d: %s", i+1, rec.Body.String())
	}
	require.Len(t, *sent, loginEmailSourceLimit)

	elevated := "recipient" + strconv.Itoa(loginEmailSourceLimit) + "@example.com"
	rec := shellLoginEmailPost(t, srv, cookie, csrf, elevated)
	assertJSONError(t, rec, http.StatusTooManyRequests)
	assert.Len(t, *sent, loginEmailSourceLimit, "a refused source must not send mail")

	// The refused source attempt did not consume the target address's quota:
	// another session still gets the full address allowance for that address.
	for i := 0; i < loginEmailAddressLimit; i++ {
		rec := shellLoginEmailPost(t, srv, otherCookie, otherCSRF, elevated)
		require.Equal(t, http.StatusOK, rec.Code, "other session attempt %d: %s", i+1, rec.Body.String())
	}
	assert.Len(t, *sent, loginEmailSourceLimit+loginEmailAddressLimit)
}

// TestShellLoginEmailInvalidAddressNotCounted covers M13-04 R2: address
// validation runs before the limiters, so invalid addresses consume neither
// the source nor the address quota.
func TestShellLoginEmailInvalidAddressNotCounted(t *testing.T) {
	t.Setenv("DEMO_MODE", "")
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	sent := recordingSMTP(srv)
	csrf := csrfFor(t, srv, cookie)

	for i := 0; i < loginEmailSourceLimit+2; i++ {
		rec := shellLoginEmailPost(t, srv, cookie, csrf, "not an address")
		assertJSONError(t, rec, http.StatusBadRequest)
	}
	assert.Empty(t, *sent)

	for i := 0; i < loginEmailAddressLimit; i++ {
		rec := shellLoginEmailPost(t, srv, cookie, csrf, "alice@example.com")
		require.Equal(t, http.StatusOK, rec.Code, "attempt %d: %s", i+1, rec.Body.String())
	}
	assert.Len(t, *sent, loginEmailAddressLimit)
}

// TestShellLoginEmailUnauthenticatedUnaffected covers M13-04 R2/R5: no
// session is 401 before any limiter check, and a session with no id maps to
// the shared "unknown" rate key without panicking.
func TestShellLoginEmailUnauthenticatedUnaffected(t *testing.T) {
	t.Setenv("DEMO_MODE", "")
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	req := httptest.NewRequest(http.MethodPost,
		"http://example.com/shell/api/login/email",
		strings.NewReader(`{"address":"alice@example.com"}`))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tempest-CSRF", "anything")
	assertJSONError(t, serveHTTP(t, srv, req), http.StatusUnauthorized)

	assert.Equal(t, "unknown", sessionRateKey(session.UserSession{}))
	// "MySid" in base64url.
	assert.Equal(t, "TXlTaWQ", sessionRateKey(session.UserSession{SessionID: []byte("MySid")}))
}
