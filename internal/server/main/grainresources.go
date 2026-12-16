package servermain

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
)

// grainHistoryMax is the number of samples retained per grain (M9-03 R1).
// At one sample per grainResourceSampleInterval (15 s) this covers about
// 30 minutes of history.
const grainHistoryMax = 120

// grainHistoryMaxGrains caps how many grain histories the sampler keeps in
// memory. When a new grain would exceed it, the least recently updated
// history is evicted. Worst-case memory is therefore
// 4096 grains x 120 samples x one GrainSample (a few hundred bytes each).
const grainHistoryMaxGrains = 4096

// grainResourceSampleInterval is how often every running grain's cgroup is
// sampled (M9-03 R2). The server's grainResourcesInterval field is
// initialised from it; tests override the field, not this variable.
var grainResourceSampleInterval = 15 * time.Second

// GrainSample is one point in a grain's resource history. Final marks the
// sample captured from the cgroup just before it was removed as the
// container exited (R3).
type GrainSample struct {
	At    time.Time    `json:"at"`
	Usage cgroup.Usage `json:"usage"`
	Final bool         `json:"final,omitempty"`
}

// resourceSampler keeps a bounded in-memory history of cgroup usage samples
// for each grain (M9-03). It is runtime state only: nothing is persisted, and
// the server forgets a grain's history when the grain is trashed or purged.
type resourceSampler struct {
	mu sync.Mutex

	histories map[types.GrainID][]GrainSample
	// lastSeq holds a monotonic update counter per grain, used only to
	// evict the least recently updated history when maxGrains is reached.
	lastSeq map[types.GrainID]uint64
	seq     uint64

	maxSamples int
	maxGrains  int

	// Seams for tests. Production uses time.Now and cgroup.ReadUsage.
	now       func() time.Time
	readUsage func(types.GrainID) (cgroup.Usage, error)
}

func newResourceSampler() *resourceSampler {
	return &resourceSampler{
		histories:  make(map[types.GrainID][]GrainSample),
		lastSeq:    make(map[types.GrainID]uint64),
		maxSamples: grainHistoryMax,
		maxGrains:  grainHistoryMaxGrains,
		now:        time.Now,
		readUsage:  cgroup.ReadUsage,
	}
}

func (s *resourceSampler) timestamp() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *resourceSampler) reader() func(types.GrainID) (cgroup.Usage, error) {
	if s.readUsage != nil {
		return s.readUsage
	}
	return cgroup.ReadUsage
}

// sample reads the grain's live cgroup usage and appends it with Final=false.
// It skips the grain when the usage is unavailable (no cgroup) or the read
// fails.
func (s *resourceSampler) sample(grainID types.GrainID) (GrainSample, bool) {
	sample, ok, _ := s.sampleWithError(grainID)
	return sample, ok
}

// sampleWithError is sample with the read error returned so sampleRunning can
// log it. An unavailable cgroup is not an error: it returns ok=false, err=nil.
func (s *resourceSampler) sampleWithError(grainID types.GrainID) (GrainSample, bool, error) {
	usage, err := s.reader()(grainID)
	if err != nil {
		return GrainSample{}, false, err
	}
	if !usage.Available {
		return GrainSample{}, false, nil
	}
	sample := GrainSample{
		At:    s.timestamp(),
		Usage: usage,
	}
	s.appendSample(grainID, sample)
	return sample, true, nil
}

// recordFinal appends the sample captured just before the cgroup directory was
// removed on container exit (R3). An unavailable usage is ignored.
func (s *resourceSampler) recordFinal(grainID types.GrainID, usage cgroup.Usage) {
	if !usage.Available {
		return
	}
	s.appendSample(grainID, GrainSample{
		At:    s.timestamp(),
		Usage: usage,
		Final: true,
	})
}

// appendSample appends to the grain's history under the sampler's lock,
// dropping the oldest sample past maxSamples and evicting the least recently
// updated history when a new grain would exceed maxGrains.
func (s *resourceSampler) appendSample(grainID types.GrainID, sample GrainSample) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.histories == nil {
		s.histories = make(map[types.GrainID][]GrainSample)
	}
	if s.lastSeq == nil {
		s.lastSeq = make(map[types.GrainID]uint64)
	}
	if _, exists := s.histories[grainID]; !exists && s.maxGrains > 0 && len(s.histories) >= s.maxGrains {
		s.evictOldestLocked()
	}
	h := append(s.histories[grainID], sample)
	if s.maxSamples > 0 && len(h) > s.maxSamples {
		trimmed := make([]GrainSample, s.maxSamples)
		copy(trimmed, h[len(h)-s.maxSamples:])
		h = trimmed
	}
	s.histories[grainID] = h
	s.seq++
	s.lastSeq[grainID] = s.seq
}

// evictOldestLocked drops the history with the smallest update counter. The
// caller must hold s.mu.
func (s *resourceSampler) evictOldestLocked() {
	var oldest types.GrainID
	var oldestSeq uint64
	found := false
	for id, seq := range s.lastSeq {
		if !found || seq < oldestSeq {
			oldest = id
			oldestSeq = seq
			found = true
		}
	}
	if !found {
		return
	}
	delete(s.histories, oldest)
	delete(s.lastSeq, oldest)
}

// latest returns the newest sample for grainID, if any.
func (s *resourceSampler) latest(grainID types.GrainID) (GrainSample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.histories[grainID]
	if len(h) == 0 {
		return GrainSample{}, false
	}
	return h[len(h)-1], true
}

// history returns a copy of the grain's samples (oldest first).
func (s *resourceSampler) history(grainID types.GrainID) []GrainSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.histories[grainID]
	if len(h) == 0 {
		return nil
	}
	out := make([]GrainSample, len(h))
	copy(out, h)
	return out
}

// overview returns a copy of every grain's history, for rendering (M9-04).
// Callers cannot mutate the sampler's slices through the returned map.
func (s *resourceSampler) overview() map[types.GrainID][]GrainSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[types.GrainID][]GrainSample, len(s.histories))
	for id, h := range s.histories {
		cp := make([]GrainSample, len(h))
		copy(cp, h)
		out[id] = cp
	}
	return out
}

// forget drops the grain's history. It is called when a grain is trashed or
// purged; a forgotten grain's later samples recreate an entry only if the
// grain runs again. Unknown grains are a no-op.
func (s *resourceSampler) forget(grainID types.GrainID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.histories, grainID)
	delete(s.lastSeq, grainID)
}

// sampleRunning reads and records one sample for each grain id. Per-grain
// errors (typically a cgroup removed concurrently with a container exit) are
// logged at Debug and do not stop the pass; unavailable cgroups are skipped
// silently.
func (s *resourceSampler) sampleRunning(ids []types.GrainID, log *slog.Logger) {
	for _, id := range ids {
		if _, _, err := s.sampleWithError(id); err != nil && log != nil {
			log.Debug("sampling grain cgroup usage", "grainID", id, "error", err)
		}
	}
}

// grainResourceLoop samples running grains until ctx is canceled (M9-03 R2).
// It mirrors diskQuotaLoop: the ticker only supplies the clock; newServer
// takes the initial sample synchronously before starting the goroutine.
func (s *server) grainResourceLoop(ctx context.Context) {
	defer close(s.grainResourcesDone)
	t := time.NewTicker(s.grainResourcesInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sampleResourcesOnce()
		}
	}
}

// sampleResourcesOnce snapshots the running grain ids under the state lock,
// releases it, and samples each grain's cgroup. Tests call it directly so they
// do not depend on ticker timing.
func (s *server) sampleResourcesOnce() {
	var ids []types.GrainID
	s.state.With(func(st *serverState) {
		for id := range st.containers.containersByGrainID {
			ids = append(ids, id)
		}
	})
	if s.resources == nil {
		return
	}
	s.resources.sampleRunning(ids, s.log)
}
