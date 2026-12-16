package servermain

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/container"
)

func availableUsage(memoryCurrent uint64) cgroup.Usage {
	return cgroup.Usage{
		Available:     true,
		MemoryCurrent: memoryCurrent,
		MemoryPeak:    memoryCurrent * 2,
	}
}

// samplerWithFakeUsage returns a sampler whose readUsage returns the next
// available usage from values in order, and whose clock advances by one
// minute per call starting at base.
func samplerWithFakeUsage(base time.Time, values ...uint64) *resourceSampler {
	s := newResourceSampler()
	nowIdx := 0
	s.now = func() time.Time {
		now := base.Add(time.Duration(nowIdx) * time.Minute)
		nowIdx++
		return now
	}
	readIdx := 0
	s.readUsage = func(types.GrainID) (cgroup.Usage, error) {
		if len(values) == 0 {
			readIdx++
			return availableUsage(uint64(readIdx)), nil
		}
		v := values[readIdx%len(values)]
		readIdx++
		return availableUsage(v), nil
	}
	return s
}

func TestResourceSamplerBoundedHistory(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s := samplerWithFakeUsage(base, 1, 2, 3, 4, 5)
	s.maxSamples = 3
	id := types.GrainID("abcdefghijklmnopqrstuv")

	for i := 0; i < 5; i++ {
		sample, ok := s.sample(id)
		require.True(t, ok)
		assert.Equal(t, availableUsage(uint64(i+1)).MemoryCurrent, sample.Usage.MemoryCurrent)
		assert.Equal(t, base.Add(time.Duration(i)*time.Minute), sample.At)
		assert.False(t, sample.Final)
	}

	h := s.history(id)
	require.Len(t, h, 3, "history must be bounded to maxSamples")
	assert.Equal(t, []uint64{3, 4, 5}, []uint64{
		h[0].Usage.MemoryCurrent, h[1].Usage.MemoryCurrent, h[2].Usage.MemoryCurrent,
	}, "the newest samples must be retained")
	latest, ok := s.latest(id)
	require.True(t, ok)
	assert.Equal(t, uint64(5), latest.Usage.MemoryCurrent)
}

func TestResourceSamplerSkipsUnavailable(t *testing.T) {
	id := types.GrainID("abcdefghijklmnopqrstuv")
	unavailable := newResourceSampler()
	unavailable.readUsage = func(types.GrainID) (cgroup.Usage, error) {
		return cgroup.Usage{}, nil
	}
	_, ok := unavailable.sample(id)
	assert.False(t, ok, "an unavailable cgroup must not produce a sample")
	assert.Empty(t, unavailable.history(id))

	broken := newResourceSampler()
	broken.readUsage = func(types.GrainID) (cgroup.Usage, error) {
		return cgroup.Usage{}, errors.New("cgroup vanished")
	}
	_, ok = broken.sample(id)
	assert.False(t, ok, "a read error must skip the sample")
	assert.Empty(t, broken.history(id))
	assert.NotPanics(t, func() {
		broken.sampleRunning([]types.GrainID{id}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	}, "sampleRunning must continue after a read error")
}

func TestResourceSamplerFinalSample(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	id := types.GrainID("abcdefghijklmnopqrstuv")
	s := newResourceSampler()
	s.now = func() time.Time { return base }
	s.readUsage = func(types.GrainID) (cgroup.Usage, error) {
		return availableUsage(10), nil
	}
	_, ok := s.sample(id)
	require.True(t, ok)

	s.recordFinal(id, availableUsage(42))
	latest, ok := s.latest(id)
	require.True(t, ok)
	assert.True(t, latest.Final, "recordFinal must mark its sample Final")
	assert.Equal(t, uint64(42), latest.Usage.MemoryCurrent)
	assert.Equal(t, base, latest.At)
	assert.Len(t, s.history(id), 2)

	// An unavailable final usage is ignored.
	other := types.GrainID("ABCDEFGHIJKLMNOPQRSTUV")
	s.recordFinal(other, cgroup.Usage{})
	_, ok = s.latest(other)
	assert.False(t, ok)
}

func TestResourceSamplerForget(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s := samplerWithFakeUsage(base, 1, 2)
	id := types.GrainID("abcdefghijklmnopqrstuv")
	_, ok := s.sample(id)
	require.True(t, ok)

	s.forget(id)
	assert.Empty(t, s.history(id))
	_, ok = s.latest(id)
	assert.False(t, ok)
	assert.NotPanics(t, func() { s.forget(types.GrainID("unknown")) },
		"forgetting an unknown grain is a no-op")
}

func TestResourceSamplerConcurrentAccess(t *testing.T) {
	s := newResourceSampler()
	s.maxSamples = 5
	s.readUsage = func(types.GrainID) (cgroup.Usage, error) {
		return availableUsage(7), nil
	}
	ids := []types.GrainID{
		"abcdefghijklmnopqrstuv",
		"ABCDEFGHIJKLMNOPQRSTUV",
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				id := ids[j%len(ids)]
				s.sample(id)
				s.recordFinal(id, availableUsage(9))
				s.latest(id)
				s.history(id)
				s.overview()
				if j%17 == 0 {
					s.forget(id)
				}
			}
		}()
	}
	wg.Wait()
	for _, id := range ids {
		assert.LessOrEqual(t, len(s.history(id)), 5, "concurrent appends must keep the bound")
	}
}

func TestResourceSamplerCapsTrackedGrains(t *testing.T) {
	s := samplerWithFakeUsage(time.Unix(0, 0), 1)
	s.maxGrains = 2
	a, b, c := types.GrainID("a"), types.GrainID("b"), types.GrainID("c")
	for _, id := range []types.GrainID{a, b, c} {
		_, ok := s.sample(id)
		require.True(t, ok)
	}
	assert.Len(t, s.overview(), 2, "tracked histories must stay capped")
	assert.Empty(t, s.history(a), "the least recently updated history must be evicted")
	assert.NotEmpty(t, s.history(b))
	assert.NotEmpty(t, s.history(c))
}

func TestServerSampleResourcesOnce(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "tempest")
	t.Cleanup(func() { cgroup.BasePath = oldBase })

	id := limitsTestGrainID
	dir := filepath.Join(cgroup.BasePath, string(id))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range map[string]string{
		"memory.current": "3145728\n",
		"memory.max":     "536870912\n",
		"cpu.max":        "100000 100000\n",
		"cpu.stat":       "usage_usec 5000000\n",
		"pids.current":   "3\n",
		"pids.max":       "128\n",
		"memory.events":  "high 0\nmax 0\noom 0\noom_kill 0\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	// A second running grain has no cgroup directory and must be skipped.
	other := types.GrainID("ABCDEFGHIJKLMNOPQRSTUV")
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID[id] = container.NewTestContainer(capnp.Client{})
		st.containers.containersByGrainID[other] = container.NewTestContainer(capnp.Client{})
	})

	srv.sampleResourcesOnce()
	sample, ok := srv.resources.latest(id)
	require.True(t, ok, "the running grain with a cgroup must be sampled")
	assert.True(t, sample.Usage.Available)
	assert.Equal(t, uint64(3145728), sample.Usage.MemoryCurrent)
	assert.False(t, sample.Final)
	_, ok = srv.resources.latest(other)
	assert.False(t, ok, "a grain without a cgroup must not get a sample")

	// newServer wired the container exit hook to recordFinal.
	var hook func(types.GrainID, cgroup.Usage)
	srv.state.With(func(st *serverState) {
		hook = st.containers.onCgroupExit
	})
	require.NotNil(t, hook, "newServer must set ContainerSet.onCgroupExit")
	hook(id, cgroup.Usage{Available: true, MemoryCurrent: 999})
	latest, ok := srv.resources.latest(id)
	require.True(t, ok)
	assert.True(t, latest.Final, "the wired hook must record a final sample")
	assert.Equal(t, uint64(999), latest.Usage.MemoryCurrent)
}

func TestDropGrainDataForgetsResourceHistory(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	id := limitsTestGrainID
	srv.resources.recordFinal(id, availableUsage(123))
	_, ok := srv.resources.latest(id)
	require.True(t, ok)

	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID[id] = container.NewTestContainer(capnp.Client{})
	})
	_, found := srv.dropGrainData(id)
	require.True(t, found)
	assert.Empty(t, srv.resources.history(id), "trashing or purging a grain must forget its history")
	_, ok = srv.resources.latest(id)
	assert.False(t, ok)
}
