package servermain

import (
	"context"
	"encoding/base64"

	"capnproto.org/go/capnp/v3"
	"log/slog"
	"zenhack.net/go/tempest/capnp/grain"
	grainagent "zenhack.net/go/tempest/internal/capnp/grain-agent"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/logging"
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

	// rings holds the bounded in-memory debug log of every grain whose app
	// has started since the server started. A ring outlives its container:
	// after a restart the user still wants to see the crash that preceded
	// it. It is dropped only when the grain is trashed or deleted, by
	// deleteRing. The two maps are guarded by the server's state mutex.
	rings map[types.GrainID]*logging.Ring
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
	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{})
	// The ring is created before the process starts, so output that arrives
	// immediately (the launcher's startup failures, typically) is kept.
	c, err := container.Command{
		Log:     lg,
		DB:      db,
		LogSink: cset.Ring(grainID),
		GrainID: grainID,
		Api:     api,
		Args:    args,
	}.Start(ctx)
	if err == nil {
		cset.containersByGrainID[grainID] = c
	}
	return c, err
}

func (cset *ContainerSet) Release() {
	for _, c := range cset.containersByGrainID {
		c.Kill()
	}
	for _, c := range cset.containersByGrainID {
		c.Wait()
	}
}
