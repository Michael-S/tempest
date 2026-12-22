package servermain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

func TestRequestLocale(t *testing.T) {
	req := httptest.NewRequest("GET", "http://example.com/", nil)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if got := requestLocale(req); got != "en" {
		t.Fatalf("requestLocale header = %q, want en", got)
	}
	req.Header.Set("Accept-Language", "de-DE,de;q=0.9")
	if got := requestLocale(req); got != "en" {
		t.Fatalf("requestLocale unknown header fallback = %q, want en", got)
	}
	req.AddCookie(&http.Cookie{Name: langCookieName, Value: "en"}) //nolint:gosec // test request cookie
	if got := requestLocale(req); got != "en" {
		t.Fatalf("requestLocale cookie = %q, want en", got)
	}
	req.Header.Del("Accept-Language")
	if got := requestLocale(req); got != "en" {
		t.Fatalf("requestLocale empty = %q, want en", got)
	}
}

func TestLanguageOverride(t *testing.T) {
	srv := &server{cfg: Config{HTTP: HTTPConfig{RootDomain: "example.com"}}}
	next := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := srv.languageOverride(next)

	// ?lang=en sets the cookie (validated locale) and strips the query.
	req := httptest.NewRequest("GET", "http://example.com/?lang=en&x=1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/?x=1" {
		t.Fatalf("Location = %q, want /?x=1", got)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != langCookieName || cookies[0].Value != "en" {
		t.Fatalf("cookies = %v, want lang=en", cookies)
	}

	// An unsupported locale still strips the parameter but sets no cookie.
	req = httptest.NewRequest("GET", "http://example.com/?lang=zz", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("unsupported status = %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/" {
		t.Fatalf("unsupported Location = %q, want /", got)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("unsupported locale set cookies: %v", rec.Result().Cookies())
	}

	// Without ?lang the next handler runs untouched.
	req = httptest.NewRequest("GET", "http://example.com/admin", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("plain request status = %d, want 204", rec.Code)
	}

	// Another host never gets redirected for ?lang.
	req = httptest.NewRequest("GET", "http://ui-abc.example.com/?lang=zz", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("subdomain request status = %d, want 204", rec.Code)
	}

	// A protocol-relative path must never become the Location value
	// (M13-05): it collapses to a single-slash same-origin path.
	redirectCases := []struct {
		name, reqURL, wantLocation string
		wantCookie                 bool
	}{
		{"protocol-relative", "http://example.com//evil.example?lang=en", "/evil.example", true},
		{"triple-slash-with-query", "http://example.com///evil.example?lang=en&x=1", "/evil.example?x=1", true},
		{"bare-double-slash", "http://example.com//?lang=en", "/", true},
		{"ordinary-path", "http://example.com/admin?lang=en", "/admin", true},
		{"backslash", "http://example.com/\\\\evil.example?lang=en", "/", true},
	}
	for _, tc := range redirectCases {
		req = httptest.NewRequest("GET", tc.reqURL, nil)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("%s: status = %d, want 302", tc.name, rec.Code)
		}
		got := rec.Header().Get("Location")
		if strings.HasPrefix(got, "//") {
			t.Fatalf("%s: Location %q is protocol-relative", tc.name, got)
		}
		if got != tc.wantLocation {
			t.Fatalf("%s: Location = %q, want %q", tc.name, got, tc.wantLocation)
		}
		cookies := rec.Result().Cookies()
		if tc.wantCookie && (len(cookies) != 1 || cookies[0].Name != langCookieName || cookies[0].Value != "en") {
			t.Fatalf("%s: cookies = %v, want lang=en", tc.name, cookies)
		}
	}
}

func TestGetSessionsReportsLocale(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addTestAccountWithRole(t, db, "id_loc", types.RoleUser, devCred("loc"))

	api := external.ExternalApi_ServerToClient(externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: devCred("loc"), SessionID: []byte("sid")},
		sessionStore: store,
		locale:       "en",
	})
	defer api.Release()
	fut, rel := api.GetSessions(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		t.Fatal(err)
	}
	got, err := res.Locale()
	if err != nil {
		t.Fatal(err)
	}
	if got != "en" {
		t.Fatalf("Sessions.locale = %q, want en", got)
	}
}
