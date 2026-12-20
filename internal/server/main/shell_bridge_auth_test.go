package servermain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
