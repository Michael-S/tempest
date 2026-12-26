package servermain

import (
	"context"
	"sync"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
)

// grainStandbySweepInterval is how often the standby sweep looks for idle
// grains (M17-10). The server's standbyInterval field is initialised from it;
// tests override the field or call sweepStandbyOnce directly.
const grainStandbySweepInterval = 30 * time.Second

// standbyState tracks per-grain activity in memory: the last time a request or
// operation touched the grain, how many requests are currently in flight, and
// the grains the sweep has suspended. Nothing is written to the database on
// each request (R1); a restart forgets the activity log and treats every
// grain as freshly started.
type standbyState struct {
	mu       sync.Mutex
	lastUsed map[types.GrainID]time.Time
	inFlight map[types.GrainID]int
	sleeping map[types.GrainID]bool
	// now is the clock the state records and compares against. Production uses
	// time.Now; tests replace it with a fake clock.
	now func() time.Time
	// lastSweep and lastSuspended are the result of the most recent sweep,
	// exposed for the admin diagnostics (M17-11) and the debug log (R6).
	lastSweep     time.Time
	lastSuspended int
}

func newStandbyState() *standbyState {
	return &standbyState{
		lastUsed: make(map[types.GrainID]time.Time),
		inFlight: make(map[types.GrainID]int),
		sleeping: make(map[types.GrainID]bool),
		now:      time.Now,
	}
}

func (st *standbyState) clock() time.Time {
	if st.now != nil {
		return st.now()
	}
	return time.Now()
}

// beginRequest records a request or operation in flight for grainID and
// returns the function that records its end. Both update lastUsed; the grain
// is not idle while the count is positive.
func (st *standbyState) beginRequest(grainID types.GrainID) func() {
	st.mu.Lock()
	st.inFlight[grainID]++
	st.lastUsed[grainID] = st.clock()
	st.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			st.mu.Lock()
			if n := st.inFlight[grainID]; n > 1 {
				st.inFlight[grainID] = n - 1
			} else {
				delete(st.inFlight, grainID)
			}
			st.lastUsed[grainID] = st.clock()
			st.mu.Unlock()
		})
	}
}

// markRunning records that the grain's container is running (started or woken)
// and clears any sleeping state.
func (st *standbyState) markRunning(grainID types.GrainID) {
	st.mu.Lock()
	delete(st.sleeping, grainID)
	st.lastUsed[grainID] = st.clock()
	st.mu.Unlock()
}

// consider decides whether grainID may be suspended now. A grain that the
// state has not seen yet is recorded as active now and skipped: it must be
// idle for a full timeout after discovery. On true the grain is marked
// sleeping so a concurrent sweep does not pick it twice.
func (st *standbyState) consider(grainID types.GrainID, now time.Time, timeout time.Duration) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sleeping[grainID] {
		return false
	}
	if st.inFlight[grainID] > 0 {
		return false
	}
	last, ok := st.lastUsed[grainID]
	if !ok {
		st.lastUsed[grainID] = now
		return false
	}
	if timeout > 0 && now.Sub(last) < timeout {
		return false
	}
	st.sleeping[grainID] = true
	return true
}

// clearSleeping drops the sleeping mark when a suspension turned out not to
// remove a container (the grain was dropped concurrently by another path).
func (st *standbyState) clearSleeping(grainID types.GrainID) {
	st.mu.Lock()
	delete(st.sleeping, grainID)
	st.mu.Unlock()
}

// forget drops all state for a grain whose life ended (trashed or purged).
func (st *standbyState) forget(grainID types.GrainID) {
	st.mu.Lock()
	delete(st.lastUsed, grainID)
	delete(st.inFlight, grainID)
	delete(st.sleeping, grainID)
	st.mu.Unlock()
}

// recordSweep stores the outcome of one sweep pass.
func (st *standbyState) recordSweep(at time.Time, suspended int) {
	st.mu.Lock()
	st.lastSweep = at
	st.lastSuspended = suspended
	st.mu.Unlock()
}

// isSleeping reports whether grainID is currently suspended.
func (st *standbyState) isSleeping(grainID types.GrainID) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sleeping[grainID]
}

// lastActivity returns the recorded last-use time for grainID, if any.
func (st *standbyState) lastActivity(grainID types.GrainID) (time.Time, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	t, ok := st.lastUsed[grainID]
	return t, ok
}

// StandbyStats is the runtime standby summary (M17-10 R6): how many grains
// are running and asleep now, plus the outcome of the most recent sweep.
type StandbyStats struct {
	Running       int       `json:"running"`
	Sleeping      int       `json:"sleeping"`
	LastSweep     time.Time `json:"lastSweep"`
	LastSuspended int       `json:"lastSuspended"`
}

func (st *standbyState) snapshot(running int) StandbyStats {
	st.mu.Lock()
	defer st.mu.Unlock()
	return StandbyStats{
		Running:       running,
		Sleeping:      len(st.sleeping),
		LastSweep:     st.lastSweep,
		LastSuspended: st.lastSuspended,
	}
}

// beginGrainActivity marks a grain request or operation in flight (M17-10
// R2). The returned function ends it; call it with defer. A nil server (or a
// minimal test server) is a no-op.
func (s *server) beginGrainActivity(grainID types.GrainID) func() {
	if s == nil || s.standby == nil {
		return func() {}
	}
	return s.standby.beginRequest(grainID)
}

// markGrainRunning records that a container for grainID just started, waking
// the grain from standby.
func (s *server) markGrainRunning(grainID types.GrainID) {
	if s != nil && s.standby != nil {
		s.standby.markRunning(grainID)
	}
}

// grainStandbyStatus reports a grain's runtime standby state for the shell and
// admin surfaces (M17-11). It never starts a container.
func (s *server) grainStandbyStatus(grainID types.GrainID) (sleeping bool, lastUsed time.Time, ok bool) {
	if s == nil || s.standby == nil {
		return false, time.Time{}, false
	}
	sleeping = s.standby.isSleeping(grainID)
	lastUsed, ok = s.standby.lastActivity(grainID)
	return sleeping, lastUsed, ok
}

// grainRuntimeState reports whether grainID is asleep (suspended by standby)
// and whether a container is currently running for it. It reads only the
// server-owned state and never starts or stops a container (M17-11 R2).
func (s *server) grainRuntimeState(grainID types.GrainID) (sleeping, running bool) {
	if s == nil {
		return false, false
	}
	if s.standby != nil {
		sleeping = s.standby.isSleeping(grainID)
	}
	s.state.With(func(st *serverState) {
		_, running = st.containers.containersByGrainID[grainID]
	})
	return sleeping, running
}

// standbyServerDefaults returns the live server-wide standby defaults: whether
// standby is enabled and the parsed timeout (defaulting on an unset or invalid
// value). It reads the layered settings source, so callers must not hold a
// database transaction when calling it.
func (s *server) standbyServerDefaults() (enabled bool, timeout time.Duration) {
	enabled = true
	timeout = settings.DefaultStandbyTimeout
	if s.settings == nil {
		return enabled, timeout
	}
	enabled = s.settings.GetBool("GRAIN_STANDBY_ENABLED")
	if raw := s.settings.GetString("GRAIN_STANDBY_TIMEOUT"); raw != "" {
		if d, err := settings.ParseStandbyTimeout(raw); err == nil {
			timeout = d
		} else if s.log != nil {
			s.log.Warn("invalid standby timeout; using default",
				"setting", "GRAIN_STANDBY_TIMEOUT", "error", err)
		}
	}
	return enabled, timeout
}

// StandbyStats reports running and sleeping grain counts and the last sweep
// result (M17-10 R6). It snapshots the running container map under the state
// lock and never starts or stops a container.
func (s *server) StandbyStats() StandbyStats {
	if s == nil || s.standby == nil {
		return StandbyStats{}
	}
	running := 0
	s.state.With(func(st *serverState) {
		running = len(st.containers.containersByGrainID)
	})
	return s.standby.snapshot(running)
}

// standbyLoop runs the idle sweep until ctx is canceled (M17-10 R3). It mirrors
// grainResourceLoop's cancel/done lifecycle; Release stops it before the
// containers and database are torn down, so shutdown never suspends grains one
// by one (R5).
func (s *server) standbyLoop(ctx context.Context) {
	defer close(s.standbyDone)
	interval := s.standbyInterval
	if interval <= 0 {
		interval = grainStandbySweepInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweepStandby(ctx)
		}
	}
}

// sweepStandbyOnce looks for idle running grains and suspends them; tests call
// it directly with no cancellation. See sweepStandby for the details.
func (s *server) sweepStandbyOnce() {
	s.sweepStandby(context.Background())
}

// sweepStandby looks for idle running grains and suspends them. It reads the
// live settings and per-grain overrides first, snapshots the running container
// ids, and stops each eligible grain outside every held lock. ctx only bounds
// the database read so Release can unblock a sweep waiting for a connection.
func (s *server) sweepStandby(ctx context.Context) {
	if s == nil || s.standby == nil {
		return
	}
	enabled := true
	timeout := settings.DefaultStandbyTimeout
	if s.settings != nil {
		enabled = s.settings.GetBool("GRAIN_STANDBY_ENABLED")
		if raw := s.settings.GetString("GRAIN_STANDBY_TIMEOUT"); raw != "" {
			d, err := settings.ParseStandbyTimeout(raw)
			if err != nil {
				if s.log != nil {
					s.log.Warn("invalid standby timeout; using default",
						"setting", "GRAIN_STANDBY_TIMEOUT", "error", err)
				}
			} else {
				timeout = d
			}
		}
	}
	now := s.standby.clock()
	if !enabled {
		s.standby.recordSweep(now, 0)
		return
	}

	var ids []types.GrainID
	s.state.With(func(st *serverState) {
		for id := range st.containers.containersByGrainID {
			ids = append(ids, id)
		}
	})

	overrides := map[types.GrainID]database.GrainStandbyOverride{}
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		if s.log != nil && ctx.Err() == nil {
			s.log.Warn("standby sweep: reading grain overrides", "error", err)
		}
	} else {
		m, qerr := tx.AllGrainStandby()
		tx.Rollback()
		if qerr != nil {
			if s.log != nil {
				s.log.Warn("standby sweep: reading grain overrides", "error", qerr)
			}
		} else {
			overrides = m
		}
	}

	suspended := 0
	for _, id := range ids {
		o := overrides[id]
		if o.Disabled != nil && *o.Disabled {
			continue
		}
		grainTimeout := timeout
		if o.TimeoutSeconds != nil {
			if err := settings.ValidateStandbyTimeoutSeconds(*o.TimeoutSeconds); err != nil {
				if s.log != nil {
					s.log.Warn("invalid per-grain standby timeout; using default",
						"grainID", id, "error", err)
				}
			} else {
				grainTimeout = time.Duration(*o.TimeoutSeconds) * time.Second
			}
		}
		// A stayAwake lease keeps the grain running until the lease ends
		// (R2); when it expires the next sweep may suspend the grain.
		if s.keepalive != nil && s.keepalive.count(id) > 0 {
			continue
		}
		if !s.standby.consider(id, now, grainTimeout) {
			continue
		}
		if s.suspendIdleGrain(id) {
			suspended++
		}
	}
	s.standby.recordSweep(now, suspended)
}

// suspendIdleGrain stops an idle grain through dropGrainRuntime, waits for the
// container to exit outside the server state lock, and records the grain as
// asleep. Its data and database row are untouched.
func (s *server) suspendIdleGrain(grainID types.GrainID) bool {
	killed, found := s.dropGrainRuntime(grainID)
	if !found {
		// Another path (restart, trash, backup) dropped the container between
		// the sweep's snapshot and now; it is not asleep.
		s.standby.clearSleeping(grainID)
		return false
	}
	killed.Wait()
	if s.log != nil {
		s.log.Debug("grain standby: suspended idle grain", "grainID", grainID)
	}
	return true
}
