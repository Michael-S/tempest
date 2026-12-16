package servermain

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// csrfFor returns the CSRF token of the session behind cookie, generating it
// the same way a GET of an admin page does. Admin form posts must carry it.
func csrfFor(t *testing.T, srv *server, cookie *http.Cookie) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	var sess session.UserSession
	require.NoError(t, session.ReadCookie(srv.sessionStore, req, &sess))
	token, err := srv.csrfToken(sess)
	require.NoError(t, err)
	return token
}

// addLiveSession records a sessions row for cred's account and returns a sealed
// cookie for it. Authenticated routes check the row, not just the sealed
// cookie, so tests that exercise them need this rather than a bare Seal.
func addLiveSession(t *testing.T, srv *server, store session.Store, cred types.Credential) *http.Cookie {
	t.Helper()
	tx, err := srv.db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	accountID, err := tx.CredentialAccount(cred)
	require.NoError(t, err)

	sess := session.UserSession{
		SessionID:  session.GenSessionID(),
		Credential: cred,
	}
	now := time.Now()
	require.NoError(t, tx.CreateSession(database.Session{
		ID:         session.IDKey(sess.SessionID),
		AccountID:  accountID,
		CreatedAt:  now,
		LastSeenAt: now,
		UserAgent:  "test-agent",
		RemoteAddr: "192.0.2.10:5555",
	}))
	require.NoError(t, tx.Commit())

	token, err := sess.Seal(store)
	require.NoError(t, err)
	return &http.Cookie{Name: sess.CookieName(), Value: token} //nolint:gosec // test helper cookie
}
