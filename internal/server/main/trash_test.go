package servermain

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/server/session"
)

func TestTrashStopsContainer(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ctrl := uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		DB:      db,
		Server:  srv,
	}
	require.NoError(t, ctrl.Trash(context.Background(), external.UiView_Controller_trash{}))

	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.False(t, ok, "trash must remove the container from the set")
	})

	// The row is trashed as well; the two changes belong together.
	trashTx, err := db.Begin()
	require.NoError(t, err)
	defer trashTx.Rollback()
	trashed, err := trashTx.GrainTrashed("grain123")
	require.NoError(t, err)
	assert.True(t, trashed)
}

func TestTrashedGrainSessionIs410(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	rec := serveGrainRequest(t, srv, store, session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid"),
		AccountID: "id_alice",
	})
	assert.Equal(t, http.StatusGone, rec.Code,
		"a trashed grain must answer 410, not 403 or 500")
}

// TestRestoreThenOpen proves the whole server seam: restore the row and the
// next getWebSession starts a session again instead of returning 410.
func TestRestoreThenOpen(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ctrl := uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		DB:      db,
		Server:  srv,
	}
	require.NoError(t, ctrl.Restore(context.Background(), external.UiView_Controller_restore{}))

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_alice",
		},
	)
	require.NoError(t, err)
	ws.Release()
	assert.Equal(t, []bool{true}, view.gotPermissions,
		"the app was not asked to open a session after restore")
}
