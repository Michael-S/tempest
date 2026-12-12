package servermain

import (
	"context"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"log/slog"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/util/orerr"
	"zenhack.net/go/util/thunk"
)

// restartController builds a controller for grain123 owned by cred. The grain
// and the credential must already be committed.
func restartController(t *testing.T, db database.DB, srv *server, cred types.Credential) uiViewControllerImpl {
	t.Helper()
	return uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		DB:      db,
		Server:  srv,
	}
}

func TestRestartKillsContainer(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	view := &fakeMainView{permissionCount: 1}
	boot := capnp.Client(grain.MainView_ServerToClient(view))
	var ctr container.Container
	srv.state.With(func(st *serverState) {
		ctr = container.NewTestContainer(boot)
		st.containers.containersByGrainID["grain123"] = ctr
	})
	require.True(t, ctr.Bootstrap.IsValid())

	ctrl := restartController(t, db, srv, cred)
	require.NoError(t, ctrl.Restart(context.Background(), external.UiView_Controller_restart{}))

	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.False(t, ok, "restart must remove the container from the set")
	})
	assert.False(t, ctr.Bootstrap.IsValid(),
		"restart must release (kill) the old container's bootstrap client")
}

func TestRestartDropsSessions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	// Two real sessions for grain123, plus a ready stand-in for another
	// grain, so the test also proves the per-grain key is respected.
	first := openGrainSession(t, srv, testTabIDA)
	first.Release()
	second := openGrainSession(t, srv, testTabIDB)
	second.Release()
	srv.state.With(func(st *serverState) {
		st.grainSessions[grainSessionKey{
			userSessionID: "sid-other",
			grainID:       "grain999",
		}] = grainSession{
			webSession: thunk.Ready(orerr.New(websession.WebSession{}, nil)),
		}
	})
	require.Equal(t, 3, grainSessionCount(srv))

	tx := beginTestTx(t, db)
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())
	ctrl := restartController(t, db, srv, cred)
	require.NoError(t, ctrl.Restart(context.Background(), external.UiView_Controller_restart{}))

	srv.state.With(func(st *serverState) {
		assert.Equal(t, 1, len(st.grainSessions),
			"only the other grain's session may survive")
		for k := range st.grainSessions {
			assert.Equal(t, types.GrainID("grain999"), k.grainID,
				"restart must not touch other grains' sessions")
		}
	})
}

func TestRestartSpawnsOnNextRequest(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	view := &fakeMainView{permissionCount: 1}
	spawns := 0
	srv.state.With(func(st *serverState) {
		st.newContainer = func(
			context.Context, *slog.Logger, database.DB, types.GrainID,
		) (container.Container, error) {
			spawns++
			return container.NewTestContainer(
				capnp.Client(grain.MainView_ServerToClient(view)),
			), nil
		}
	})

	wsp := webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"}
	gs := session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid"),
		AccountID: "id_alice",
	}
	ws, err := srv.getWebSession(context.Background(), wsp, gs)
	require.NoError(t, err)
	ws.Release()
	require.Equal(t, 1, spawns)

	tx := beginTestTx(t, db)
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())
	ctrl := restartController(t, db, srv, cred)
	require.NoError(t, ctrl.Restart(context.Background(), external.UiView_Controller_restart{}))
	assert.Equal(t, 0, grainSessionCount(srv), "restart must drop the cached session")

	ws, err = srv.getWebSession(context.Background(), wsp, gs)
	require.NoError(t, err)
	ws.Release()
	assert.Equal(t, 2, spawns, "the request after a restart must start a fresh container")
	assert.Equal(t, 1, grainSessionCount(srv))
}

func TestRestartTrashedGrainFails(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	spawns := 0
	srv.state.With(func(st *serverState) {
		st.newContainer = func(
			context.Context, *slog.Logger, database.DB, types.GrainID,
		) (container.Container, error) {
			spawns++
			return container.Container{}, nil
		}
	})

	ctrl := restartController(t, db, srv, cred)
	err := ctrl.Restart(context.Background(), external.UiView_Controller_restart{})
	assert.ErrorIs(t, err, ErrGrainTrashed,
		"a trashed grain must fail like any other request for it (410)")
	assert.Equal(t, 0, spawns, "restarting a trashed grain must not spawn a container")
	assert.Equal(t, 0, grainSessionCount(srv))
}
