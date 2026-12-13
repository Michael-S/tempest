package servermain

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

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
	return &http.Cookie{Name: sess.CookieName(), Value: token}
}
