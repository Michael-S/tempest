package servermain

import (
	"context"
	"encoding/base64"
	"sync"

	"capnproto.org/go/capnp/v3"
	"log/slog"
	"zenhack.net/go/tempest/capnp/grain"
	grainagent "zenhack.net/go/tempest/internal/capnp/grain-agent"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/util"
)

// The first argument to pass to the grain agent to start a pre-existing grain.
// We compute this once on startup.
var continueArg string

func init() {
	// Compute continueArg:
	_, seg := capnp.NewSingleSegmentMessage(nil)
	launchCmd, err := grainagent.NewRootLaunchCommand(seg)
	util.Chkfatal(err)
	launchCmd.SetContinueGrain()
	continueArg = base64.StdEncoding.EncodeToString(seg.Data())
}

type ContainerSet struct {
	// map of grain id to already-running container. TODO:
	//
	// - We really want some kind of weakmap semantics here; this doesn't
	//   give us a clear way to ever shut down containers.
	// - We need to think about detecting containers shutting down on
	//   their own.
	containersByGrainID map[types.GrainID]container.Container

	// sessions seals the tokens of grain-saved capabilities. Grain APIs
	// outlive any one user session, so the store is held here rather than
	// passed per call.
	sessions session.Store

	// views holds each running grain's MainView, keyed by grain id. The
	// SandstormApi for a container reaches its MainView through this; the
	// entry is replaced when the container restarts and cleared when it is
	// killed.
	views map[types.GrainID]*grainMainView

	// rings holds the bounded in-memory debug log of every grain whose app
	// has started since the server started. A ring outlives its container:
	// after a restart the user still wants to see the crash that preceded
	// it. It is dropped only when the grain is trashed or deleted, by
	// deleteRing. The two maps are guarded by the server's state mutex.
	rings map[types.GrainID]*logging.Ring

	// keepalive counts stayAwake handles per grain (M4-05). There is no
	// idle shutdown yet (M6-05 adds one); when there is, a grain with a
	// non-zero count must not be considered idle. The registry has its own
	// lock because the grain's RPC goroutine and the expiry sweep both use
	// it.
	keepalive *keepaliveRegistry

	// stayAwakes is the notification half of the same feature. The
	// SandstormApi built for each container reaches it through here.
	stayAwakes *stayAwakeRegistry

	// settings supplies the server-wide cgroup defaults when a container
	// starts (M6-05a). Nil falls back to the schema defaults.
	settings limitSettingsSource

	// onCgroupExit, if non-nil, is handed each container's final cgroup
	// usage just before its cgroup directory is removed (M9-03). The server
	// sets it to resourceSampler.recordFinal.
	onCgroupExit func(types.GrainID, cgroup.Usage)

	// standby tracks per-grain activity and sleeping state (M17-10). Start
	// marks a grain running here so every container start path (web session,
	// shell create, powerbox, scheduled job) wakes it from standby. It is
	// shared with the server and guarded by its own lock.
	standby *standbyState

	// server is the owning server; containers use it for cross-grain
	// SandstormApi.restore (M17-13), which needs the source grain's MainView.
	server *server
}

// Acquire increments the grain's stay-awake count and returns a handle id for
// Release (M4-05 R3).
func (cset *ContainerSet) Acquire(grainID types.GrainID) (string, error) {
	return cset.keepalive.acquire(grainID)
}

// ReleaseKeepalive decrements the stay-awake count for the handle. It is
// idempotent. (It is not called Release: ContainerSet.Release shuts down every
// container.)
func (cset *ContainerSet) ReleaseKeepalive(handleID string) {
	cset.keepalive.release(handleID)
}

// KeepaliveCount reports the live stay-awake handles for a grain.
func (cset *ContainerSet) KeepaliveCount(grainID types.GrainID) int {
	return cset.keepalive.count(grainID)
}

// grainMainView is the current container's MainView, with its own lock: the
// SandstormApi is served on the container's RPC connection and can call save
// or restore while the server is replacing the container.
type grainMainView struct {
	mu   sync.Mutex
	view grain.MainView
}

func (g *grainMainView) set(view grain.MainView) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.view.IsValid() {
		g.view.Release()
	}
	g.view = view
}

// get returns the MainView with an extra reference, or an invalid client if
// the container is not running. The caller must Release it.
func (g *grainMainView) get() grain.MainView {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.view.IsValid() {
		return grain.MainView{}
	}
	return g.view.AddRef()
}

func (g *grainMainView) clear() {
	g.set(grain.MainView{})
}

// Ring returns the grain's debug log ring, creating an empty one if the grain
// has not produced any output yet. The caller must hold the server's state
// mutex (or otherwise not race with container startup).
func (cset *ContainerSet) Ring(grainID types.GrainID) *logging.Ring {
	if cset.rings == nil {
		cset.rings = make(map[types.GrainID]*logging.Ring)
	}
	r, ok := cset.rings[grainID]
	if !ok {
		r = logging.NewRing(logging.DefaultMaxLines)
		cset.rings[grainID] = r
	}
	return r
}

// deleteRing forgets the grain's debug log. The caller must hold the server's
// state mutex. Unlike the container, the ring is not merely replaced: a
// trashed or deleted grain must not keep its app's output in memory.
func (cset *ContainerSet) deleteRing(grainID types.GrainID) {
	delete(cset.rings, grainID)
}

func (cset *ContainerSet) Get(ctx context.Context, lg *slog.Logger, db database.DB, grainID types.GrainID) (container.Container, error) {
	c, ok := cset.containersByGrainID[grainID]
	if ok {
		return c, nil
	}
	return cset.Start(ctx, lg, db, grainID, []string{continueArg})
}

// Start launches a container for grainID with the given grain agent arguments
// and records it, so later lookups do not spawn a second one.
func (cset *ContainerSet) Start(ctx context.Context, lg *slog.Logger, db database.DB, grainID types.GrainID, args []string) (container.Container, error) {
	view := &grainMainView{}
	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{
		db:         db,
		sessions:   cset.sessions,
		grainID:    grainID,
		view:       view,
		stayAwakes: cset.stayAwakes,
		server:     cset.server,
		registry:   newAttenuatedCapRegistry(),
		log:        lg,
	})
	// The ring is created before the process starts, so output that arrives
	// immediately (the launcher's startup failures, typically) is kept.
	limits := resolveGrainLimits(db, cset.settings, grainID, lg)
	c, err := container.Command{
		Log:     lg,
		DB:      db,
		LogSink: cset.Ring(grainID),
		GrainID: grainID,
		Limits:  limits,
		Api:     api,
		Args:    args,
		// The bootstrap only exists once the agent has connected. Record
		// it there, before the app can make its first call, rather than
		// after Start returns.
		OnBootstrap: func(bootstrap capnp.Client) {
			view.set(grain.MainView(bootstrap.AddRef()))
		},
		OnCgroupExit: cset.onCgroupExit,
	}.Start(ctx)
	if err == nil {
		cset.containersByGrainID[grainID] = c
		if cset.standby != nil {
			cset.standby.markRunning(grainID)
		}
		if old, ok := cset.views[grainID]; ok && old != view {
			old.clear()
		}
		if cset.views == nil {
			cset.views = make(map[types.GrainID]*grainMainView)
		}
		cset.views[grainID] = view
	}
	return c, err
}

// releaseView clears a grain's MainView before its container is discarded: a
// client from a dead connection must not be handed to restore. The caller must
// hold the server's state mutex.
func (cset *ContainerSet) releaseView(grainID types.GrainID) {
	if view, ok := cset.views[grainID]; ok {
		view.clear()
		delete(cset.views, grainID)
	}
}

// viewForGrain returns the grain's current MainView holder, or nil when no
// container is running for it. The caller must hold the server's state mutex.
func (cset *ContainerSet) viewForGrain(grainID types.GrainID) *grainMainView {
	if cset.views == nil {
		return nil
	}
	return cset.views[grainID]
}

func (cset *ContainerSet) Release() {
	for _, view := range cset.views {
		view.clear()
	}
	for _, c := range cset.containersByGrainID {
		c.Kill()
	}
	for _, c := range cset.containersByGrainID {
		c.Wait()
	}
}
