package servermain

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/session"
)

// TestIdentityIdStable opens two sessions for the same account in different
// tabs and asserts the app sees the same identity id in both.
func TestIdentityIdStable(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	open := func(tabID string) []byte {
		ws, err := srv.getWebSession(
			context.Background(),
			webSessionParams{BasePath: "http://ui-abc.example.com"},
			session.GrainSession{
				GrainID:   "grain123",
				SessionID: []byte("sid-" + tabID),
				AccountID: "id_alice",
				TabID:     tabID,
			},
		)
		require.NoError(t, err)
		ws.Release()
		return view.gotIdentityID
	}

	first := open("tab-1")
	second := open("tab-2")
	assert.Equal(t, first, second, "the identity id must not change between sessions")
	assert.Equal(t, identityIDForAccount("id_alice"), first)
	assert.Len(t, first, 32, "sandstorm-http-bridge requires a SHA-256-sized id")
	assert.NotEqual(t, []byte("id_alice"), first,
		"the account id itself must not reach the app as the identity id")
}
