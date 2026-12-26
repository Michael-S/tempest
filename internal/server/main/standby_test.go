package servermain

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// fakeStandbyClock is the injectable clock for the standby sweep (M17-10).
type fakeStandbyClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeStandbyClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeStandbyClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newStandbyClock() *fakeStandbyClock {
	return &fakeStandbyClock{now: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
}

// newStandbyTestServer builds a file-backed server with grain123 owned by
// id_alice and a fake clock for the standby sweep. The file-backed database is
// required because the sweep runs its own transaction while the request path
// may hold another connection.
func newStandbyTestServer(t *testing.T, clock *fakeStandbyClock, accounts ...types.AccountID) (*server, database.DB) {
	t.Helper()
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })
	if len(accounts) == 0 {
		accounts = []types.AccountID{"id_alice"}
	}
	seedGrain(t, db, accounts...)
	srv, _ := newTestServer(t, db)
	srv.standby.now = clock.Now
	return srv, db
}

// installStandbyContainer records a test container for grain123 and marks the
// grain active at the clock's current time.
func installStandbyContainer(srv *server, view *fakeMainView) container.Container {
	boot := capnp.Client(grain.MainView_ServerToClient(view))
	ctr := container.NewTestContainer(boot)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = ctr
	})
	srv.markGrainRunning("grain123")
	return ctr
}

func standbyContainerPresent(srv *server) bool {
	present := false
	srv.state.With(func(st *serverState) {
		_, present = st.containers.containersByGrainID["grain123"]
	})
	return present
}

func TestStandbySweepSuspendsIdleGrainAndReleasesContainer(t *testing.T) {
	clock := newStandbyClock()
	srv, db := newStandbyTestServer(t, clock)
	ctr := installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

	// A second sweep after the timeout suspends the grain; the clock starts
	// at the grain's last activity.
	clock.Advance(31 * time.Minute)
	srv.sweepStandbyOnce()

	assert.False(t, standbyContainerPresent(srv),
		"an idle grain's container must be removed from the set")
	assert.False(t, ctr.Bootstrap.IsValid(),
		"suspension must release (kill) the container's bootstrap client")
	assert.True(t, srv.standby.isSleeping("grain123"),
		"the grain must be recorded as asleep")
	stats := srv.StandbyStats()
	assert.Equal(t, 0, stats.Running)
	assert.Equal(t, 1, stats.Sleeping)
	assert.Equal(t, 1, stats.LastSuspended)
	assert.False(t, stats.LastSweep.IsZero())

	// The database row and the grain's data stay intact.
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	owner, err := tx.GrainOwner("grain123")
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_alice"), owner)
}

func TestStandbyKeepsStayAwakeGrain(t *testing.T) {
	clock := newStandbyClock()
	srv, _ := newStandbyTestServer(t, clock)
	installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

	var handle string
	var err error
	srv.state.With(func(st *serverState) {
		handle, err = st.containers.Acquire("grain123")
	})
	require.NoError(t, err)

	clock.Advance(2 * time.Hour)
	srv.sweepStandbyOnce()
	assert.True(t, standbyContainerPresent(srv),
		"a grain holding a stayAwake lease must not be suspended")
	assert.False(t, srv.standby.isSleeping("grain123"))

	// When the lease ends, the grain is idle (its last activity is older than
	// the timeout) and the next sweep suspends it.
	srv.state.With(func(st *serverState) {
		st.containers.ReleaseKeepalive(handle)
	})
	srv.sweepStandbyOnce()
	assert.False(t, standbyContainerPresent(srv),
		"a grain whose stayAwake lease expired must be suspended")
	assert.True(t, srv.standby.isSleeping("grain123"))
}

func TestStandbyWakesOnNextAuthorizedRequest(t *testing.T) {
	clock := newStandbyClock()
	srv, _ := newStandbyTestServer(t, clock)
	installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

	clock.Advance(31 * time.Minute)
	srv.sweepStandbyOnce()
	require.True(t, srv.standby.isSleeping("grain123"))
	require.False(t, standbyContainerPresent(srv))

	// The next authorized web request starts a fresh container.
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
		TabID:     "standby-tab",
	}
	ws, err := srv.getWebSession(context.Background(), wsp, gs)
	require.NoError(t, err)
	ws.Release()

	assert.Equal(t, 1, spawns, "the request must wake the grain with one new container")
	assert.False(t, srv.standby.isSleeping("grain123"))
	assert.True(t, standbyContainerPresent(srv))
	stats := srv.StandbyStats()
	assert.Equal(t, 1, stats.Running)
	assert.Equal(t, 0, stats.Sleeping)

	// A repeat request reuses the woken container and its session rather than
	// starting a duplicate (R4).
	ws2, err := srv.getWebSession(context.Background(), wsp, gs)
	require.NoError(t, err)
	ws2.Release()
	assert.Equal(t, 1, spawns, "a woken grain must not get a duplicate container")
}

func TestStandbySkipsActiveRequestAndBusyOperation(t *testing.T) {
	t.Run("idle open tab does not block suspension", func(t *testing.T) {
		clock := newStandbyClock()
		srv, _ := newStandbyTestServer(t, clock)
		view := &fakeMainView{permissionCount: 1}
		installStandbyContainer(srv, view)

		// An idle open tab (an existing web session with no request in flight)
		// does not defer standby.
		wsp := webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"}
		gs := session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_alice",
			TabID:     "standby-tab",
		}
		ws, err := srv.getWebSession(context.Background(), wsp, gs)
		require.NoError(t, err)
		defer ws.Release()

		clock.Advance(31 * time.Minute)
		srv.sweepStandbyOnce()
		assert.False(t, standbyContainerPresent(srv),
			"an idle open tab must not block suspension for a grain with no request in flight")
	})

	t.Run("in-flight request defers suspension", func(t *testing.T) {
		clock := newStandbyClock()
		srv, _ := newStandbyTestServer(t, clock)
		installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

		// A request or busy operation holds the grain awake.
		end := srv.beginGrainActivity("grain123")
		clock.Advance(2 * time.Hour)
		srv.sweepStandbyOnce()
		assert.True(t, standbyContainerPresent(srv),
			"an in-flight request or busy operation must defer standby")
		assert.False(t, srv.standby.isSleeping("grain123"))

		end()
		clock.Advance(31 * time.Minute)
		srv.sweepStandbyOnce()
		assert.False(t, standbyContainerPresent(srv),
			"after the request ends and the timeout passes, the grain suspends")
		assert.True(t, srv.standby.isSleeping("grain123"))
	})
}

func TestStandbyTimeoutOverrideAndDisable(t *testing.T) {
	t.Run("per-grain timeout", func(t *testing.T) {
		clock := newStandbyClock()
		srv, db := newStandbyTestServer(t, clock)
		installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

		twoHours := int64(7200)
		tx, err := db.Begin()
		require.NoError(t, err)
		require.NoError(t, tx.SetGrainStandby("grain123", database.GrainStandbyOverride{
			TimeoutSeconds: &twoHours,
		}))
		require.NoError(t, tx.Commit())

		clock.Advance(31 * time.Minute)
		srv.sweepStandbyOnce()
		assert.True(t, standbyContainerPresent(srv),
			"the default 30m timeout must not apply when the grain overrides it")

		clock.Advance(90 * time.Minute)
		srv.sweepStandbyOnce()
		assert.False(t, standbyContainerPresent(srv),
			"the grain suspends after its 2h override")
	})

	t.Run("per-grain disabled", func(t *testing.T) {
		clock := newStandbyClock()
		srv, db := newStandbyTestServer(t, clock)
		installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

		disabled := true
		tx, err := db.Begin()
		require.NoError(t, err)
		require.NoError(t, tx.SetGrainStandby("grain123", database.GrainStandbyOverride{
			Disabled: &disabled,
		}))
		require.NoError(t, tx.Commit())

		clock.Advance(10 * time.Hour)
		srv.sweepStandbyOnce()
		assert.True(t, standbyContainerPresent(srv),
			"a grain with standbyDisabled must never be suspended")
		assert.False(t, srv.standby.isSleeping("grain123"))
	})

	t.Run("server disabled", func(t *testing.T) {
		t.Setenv("GRAIN_STANDBY_ENABLED", "false")
		clock := newStandbyClock()
		srv, _ := newStandbyTestServer(t, clock)
		installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

		clock.Advance(10 * time.Hour)
		srv.sweepStandbyOnce()
		assert.True(t, standbyContainerPresent(srv),
			"GRAIN_STANDBY_ENABLED=false must disable suspension")
	})

	t.Run("server timeout setting", func(t *testing.T) {
		t.Setenv("GRAIN_STANDBY_TIMEOUT", "5m")
		clock := newStandbyClock()
		srv, _ := newStandbyTestServer(t, clock)
		installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

		clock.Advance(6 * time.Minute)
		srv.sweepStandbyOnce()
		assert.False(t, standbyContainerPresent(srv),
			"GRAIN_STANDBY_TIMEOUT must control the idle duration")
	})
}

func TestStandbySweepDoesNotHoldStateLockWhileKill(t *testing.T) {
	clock := newStandbyClock()
	srv, _ := newStandbyTestServer(t, clock)

	view := &fakeMainView{permissionCount: 1}
	boot := capnp.Client(grain.MainView_ServerToClient(view))
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	boot.AttachReleaser(func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	})
	ctr := container.NewTestContainer(boot)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = ctr
	})
	srv.markGrainRunning("grain123")
	clock.Advance(31 * time.Minute)

	done := make(chan struct{})
	go func() {
		srv.sweepStandbyOnce()
		close(done)
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("sweep never reached Kill")
	}

	// While the container's Kill is blocked, the server state lock must be
	// free for other goroutines.
	lockAcquired := make(chan struct{})
	go func() {
		srv.state.With(func(*serverState) {})
		close(lockAcquired)
	}()
	select {
	case <-lockAcquired:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("the sweep held the server state lock while killing the container")
	}
	close(release)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sweep did not finish after Kill was released")
	}
	assert.False(t, standbyContainerPresent(srv))
	assert.True(t, srv.standby.isSleeping("grain123"))
}

// TestStandbyRequestSweepRace exercises concurrent requests and sweeps; run
// under -race it checks that standbyState's maps are safe.
func TestStandbyRequestSweepRace(t *testing.T) {
	clock := newStandbyClock()
	srv, _ := newStandbyTestServer(t, clock)
	installStandbyContainer(srv, &fakeMainView{permissionCount: 1})

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			end := srv.beginGrainActivity("grain123")
			end()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			srv.sweepStandbyOnce()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			clock.Advance(5 * time.Minute)
			time.Sleep(time.Millisecond)
		}
	}()
	wg.Wait()

	// The state must stay consistent: a grain is either running or asleep.
	stats := srv.StandbyStats()
	assert.LessOrEqual(t, stats.Running, 1)
	assert.LessOrEqual(t, stats.Sleeping, 1)
	present := standbyContainerPresent(srv)
	if srv.standby.isSleeping("grain123") {
		assert.False(t, present, "a sleeping grain must not still have a container")
	}
}
