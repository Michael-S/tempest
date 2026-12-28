package servermain

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/logging"
)

// staticLogSource is a systemLogSource with fixed output, so tests never touch
// journald or the host's filesystem.
type staticLogSource struct {
	data []byte
	err  error
}

func (s staticLogSource) Read(context.Context) ([]byte, error) {
	return s.data, s.err
}

// mintLogToken posts /admin/logs/token as an admin and returns the minted
// token extracted from the redirect's Location.
func mintLogToken(t *testing.T, srv *server, cookie *http.Cookie) string {
	t.Helper()
	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/logs/token", url.Values{}, cookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	loc := rec.Header().Get("Location")
	const prefix = "/admin/logs/download/"
	require.True(t, strings.HasPrefix(loc, prefix), "unexpected Location %q", loc)
	return strings.TrimPrefix(loc, prefix)
}

// TestAdminLogTokenSingleUseAndExpires covers R2's core token rules: a minted
// token downloads once, a second use is refused, an expired token is refused,
// and a token is bound to the admin session that minted it.
func TestAdminLogTokenSingleUseAndExpires(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	srv.logSource = staticLogSource{data: []byte("2026-01-02 server started\n")}

	token := mintLogToken(t, srv, adminCookie)
	rec := withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "server started")

	// Single use: the same URL is dead after one request.
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// A second admin session cannot use a token minted by another session.
	addNamedAccount(t, db, "id_other", types.RoleAdmin, "Other Admin", "other")
	otherCookie, _ := loginDev(t, srv, "other", "")
	token = mintLogToken(t, srv, adminCookie)
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, otherCookie)
	assert.Equal(t, http.StatusNotFound, rec.Code, "a token is bound to its session")
	// Presenting it consumed it even for the rightful session.
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Expiry: advance the registry clock past the TTL before the download.
	base := time.Now()
	srv.logTokens.now = func() time.Time { return base }
	token = mintLogToken(t, srv, adminCookie)
	srv.logTokens.now = func() time.Time { return base.Add(systemLogTokenTTL + time.Second) }
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestAdminLogTokenRequiresAdminAndCSRF covers R2/R3: non-admins are refused
// every log route, the token mint requires a CSRF token, and the page warns
// that the log may contain sensitive data.
func TestAdminLogTokenRequiresAdminAndCSRF(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	srv.logSource = staticLogSource{data: []byte("log line\n")}

	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	visitorCookie, _ := loginDev(t, srv, "visitor", "")

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
	}{
		{"visitor", visitorCookie},
		{"user", userCookie},
	} {
		rec := withCookie(t, srv, "GET", "/admin/logs", tc.cookie)
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s GET /admin/logs", tc.name)
		rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/logs/token", url.Values{}, tc.cookie))
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s POST /admin/logs/token", tc.name)
		rec = withCookie(t, srv, "GET", "/admin/logs/download/sometoken", tc.cookie)
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s download", tc.name)
	}

	// Unauthenticated download is refused too.
	rec := withCookie(t, srv, "GET", "/admin/logs/download/sometoken", nil)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// Admin without a CSRF token is refused and no token is minted/audited.
	rec = serveHTTP(t, srv, formRequest(t, "/admin/logs/token", url.Values{}, adminCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, auditRows(t, db), "a CSRF refusal must not mint or audit a token")

	// The page renders the warning, the form and the CSRF field.
	rec = withCookie(t, srv, "GET", "/admin/logs", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "sensitive operational data")
	assert.Contains(t, body, `action="/admin/logs/token"`)
	assert.Contains(t, body, `name="csrf"`)

	// And the admin home page links to it.
	rec = withCookie(t, srv, "GET", "/admin", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `href="/admin/logs"`)
}

// TestAdminLogDownloadBoundedAndAttachment covers R1/R2: the download is a
// plain-text attachment with nosniff, the handler bounds size and line count
// even when the source returns more, and a read failure still consumes the
// token.
func TestAdminLogDownloadBoundedAndAttachment(t *testing.T) {
	_, srv, adminCookie := newAdminServer(t)

	// Size bound: a source returning more than the cap is trimmed to the tail.
	big := bytes.Repeat([]byte("a"), maxSystemLogBytes+1234)
	big = append(big, []byte("newest line\n")...)
	srv.logSource = staticLogSource{data: big}
	token := mintLogToken(t, srv, adminCookie)
	rec := withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.Bytes()
	assert.LessOrEqual(t, len(body), maxSystemLogBytes+len("newest line\n"))
	assert.NotContains(t, string(body), "\n\n", "the tail cut must start at a line boundary")
	assert.True(t, strings.HasSuffix(string(body), "newest line\n"))
	assert.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, `attachment; filename="tempest.log"`, rec.Header().Get("Content-Disposition"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	// Line bound: a source returning more lines than the cap is trimmed.
	var many strings.Builder
	for i := 0; i < maxSystemLogLines+50; i++ {
		many.WriteString("line\n")
	}
	many.WriteString("last line\n")
	srv.logSource = staticLogSource{data: []byte(many.String())}
	token = mintLogToken(t, srv, adminCookie)
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	lines := strings.Split(strings.TrimRight(rec.Body.String(), "\n"), "\n")
	assert.Len(t, lines, maxSystemLogLines)
	assert.Equal(t, "last line", lines[len(lines)-1])

	// A source error is a 503 and still consumes the token.
	srv.logSource = staticLogSource{err: errors.New("boom")}
	token = mintLogToken(t, srv, adminCookie)
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestAdminLogTokenNotLoggedAndAuditRecorded covers R3/R4: mint and download
// each write an audit row naming the admin, the token value never appears in
// the audit log or the server log, and minting is rate limited per admin.
func TestAdminLogTokenNotLoggedAndAuditRecorded(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	srv.logSource = staticLogSource{data: []byte("2026-01-02 secret-free log line\n")}
	var logBuf bytes.Buffer
	srv.log = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	token := mintLogToken(t, srv, adminCookie)
	rec := withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)

	assert.NotContains(t, logBuf.String(), token, "the server log must never contain the token")

	rows := auditRows(t, db)
	require.Len(t, rows, 2, "mint and download are each audited")
	actions := map[string]bool{}
	for _, row := range rows {
		actions[row.Action] = true
		assert.Equal(t, types.AccountID("id_root"), row.Actor)
		assert.NotContains(t, row.Detail, token)
		assert.NotContains(t, row.Target, token)
	}
	assert.True(t, actions[auditActionLogToken])
	assert.True(t, actions[auditActionLogDownload])

	// Minting is rate limited per admin. Reset the limiter so the one mint
	// above does not count against the window under test.
	srv.logMintLimiter = newRateLimiter(systemLogMintLimit, systemLogMintWindow)
	okCount := 0
	for i := 0; i < systemLogMintLimit+3; i++ {
		rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/logs/token", url.Values{}, adminCookie))
		switch rec.Code {
		case http.StatusSeeOther:
			okCount++
		case http.StatusTooManyRequests:
			// expected once the limit is hit
		default:
			t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
		}
	}
	assert.Equal(t, systemLogMintLimit, okCount)
}

// TestAdminLogFallbackWithoutSystemd covers R1/R4: journald is preferred, and
// when journalctl fails or is missing the download falls back to the server's
// stdout ring; with neither source it reports unavailable rather than
// reading any file.
func TestAdminLogFallbackWithoutSystemd(t *testing.T) {
	ring := logging.NewRing(maxSystemLogLines)
	_, _ = ring.WriteStream("stdout", []byte("ring fallback line\n"))

	// journald wins when it succeeds.
	src := &systemLogReader{
		journal:  func(context.Context) ([]byte, error) { return []byte("journal line\n"), nil },
		fallback: ringLogSource{ring: ring},
	}
	data, err := src.Read(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "journal line\n", string(data))

	// A failing journalctl falls back to the ring.
	src.journal = func(context.Context) ([]byte, error) { return nil, errors.New("journalctl: not found") }
	data, err = src.Read(context.Background())
	require.NoError(t, err)
	assert.Contains(t, string(data), "ring fallback line")

	// An empty journal also falls back.
	src.journal = func(context.Context) ([]byte, error) { return []byte("  \n"), nil }
	data, err = src.Read(context.Background())
	require.NoError(t, err)
	assert.Contains(t, string(data), "ring fallback line")

	// No journal and no ring is a clean "unavailable", never a file read.
	_, err = (&systemLogReader{}).Read(context.Background())
	assert.ErrorIs(t, err, errSystemLogUnavailable)
	_, err = (ringLogSource{}).Read(context.Background())
	assert.ErrorIs(t, err, errSystemLogUnavailable)

	// Through the HTTP handler, the fallback streams the ring content.
	_, srv, adminCookie := newAdminServer(t)
	srv.logSource = src
	token := mintLogToken(t, srv, adminCookie)
	rec := withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "ring fallback line")

	// A nil log source is unavailable, not a panic.
	srv.logSource = nil
	token = mintLogToken(t, srv, adminCookie)
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

// TestAdminLogDownloadConcurrencyCap covers R4: simultaneous downloads are
// capped; the refusal does not consume the token.
func TestAdminLogDownloadConcurrencyCap(t *testing.T) {
	_, srv, adminCookie := newAdminServer(t)
	srv.logSource = staticLogSource{data: []byte("line\n")}
	token := mintLogToken(t, srv, adminCookie)

	for i := 0; i < maxConcurrentSystemLogDownloads; i++ {
		srv.logDownloadSlots <- struct{}{}
	}
	rec := withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)

	// Free a slot: the same token still works because the refusal did not
	// consume it.
	<-srv.logDownloadSlots
	rec = withCookie(t, srv, "GET", "/admin/logs/download/"+token, adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "line\n", rec.Body.String())
}
