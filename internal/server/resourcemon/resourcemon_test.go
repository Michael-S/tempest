package resourcemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useProcRoot(t *testing.T, root string) {
	t.Helper()
	old := ProcRoot
	ProcRoot = root
	t.Cleanup(func() { ProcRoot = old })
}

func useCgroupRoot(t *testing.T, root string) {
	t.Helper()
	old := CgroupRoot
	CgroupRoot = root
	t.Cleanup(func() { CgroupRoot = old })
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func TestProcessStatsParsesStatusAndSmaps(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "self", "status"),
		"Name:\ttempest\n"+
			"VmSize:\t   3456 kB\n"+
			"VmRSS:\t   1234 kB\n"+
			"Threads:\t7\n"+
			"VmHWM:\t   2345 kB\n"+
			"SomethingElse:\tignored\n")
	writeFile(t, filepath.Join(root, "self", "smaps_rollup"),
		"00400000-7fff0000 ---p 00000000 00:00 0\n"+
			"Rss:      100 kB\n"+
			"Pss:       80 kB\n"+
			"Private_Clean:  30 kB\n"+
			"Private_Dirty:  40 kB\n"+
			"Swap:       0 kB\n")
	useProcRoot(t, root)

	st := ReadProcess()
	assert.True(t, st.Available)
	assert.True(t, st.SmapsAvailable)
	assert.Equal(t, int64(1234*1024), st.RSSBytes)
	assert.Equal(t, int64(2345*1024), st.HWMBytes)
	assert.Equal(t, int64(3456*1024), st.VmSizeBytes)
	assert.Equal(t, 7, st.Threads)
	assert.Equal(t, int64(100*1024), st.SmapsRssBytes)
	assert.Equal(t, int64(80*1024), st.PssBytes)
	assert.Equal(t, int64(70*1024), st.PrivateBytes, "Private_Clean + Private_Dirty")

	// A missing smaps_rollup leaves the status fields intact and the smaps
	// fields zero, with no error.
	require.NoError(t, os.Remove(filepath.Join(root, "self", "smaps_rollup")))
	st = ReadProcess()
	assert.True(t, st.Available)
	assert.False(t, st.SmapsAvailable)
	assert.Equal(t, int64(1234*1024), st.RSSBytes)
	assert.Equal(t, int64(0), st.PssBytes)
	assert.Equal(t, int64(0), st.PrivateBytes)
}

func TestProcessStatsMissingProcIsUnavailable(t *testing.T) {
	useProcRoot(t, filepath.Join(t.TempDir(), "does-not-exist"))
	st := ReadProcess()
	assert.False(t, st.Available)
	assert.False(t, st.SmapsAvailable)
	assert.Zero(t, st.RSSBytes)
	assert.Zero(t, st.VmSizeBytes)
	assert.Zero(t, st.Threads)
}

func TestServiceCgroupParsesSelfPathAndMemory(t *testing.T) {
	procRoot := t.TempDir()
	writeFile(t, filepath.Join(procRoot, "self", "cgroup"),
		"12:cpuset:/ignored\n"+
			"0::/system.slice/tempest.service\n")
	useProcRoot(t, procRoot)

	cgRoot := t.TempDir()
	cgDir := filepath.Join(cgRoot, "system.slice", "tempest.service")
	writeFile(t, filepath.Join(cgDir, "memory.current"), "123456\n")
	writeFile(t, filepath.Join(cgDir, "memory.max"), "max\n")
	writeFile(t, filepath.Join(cgDir, "memory.stat"),
		"anon 10\nfile 20\nkernel_stack 4\nbadline\n")
	writeFile(t, filepath.Join(cgDir, "memory.events"),
		"low 0\nhigh 1\noom 2\noom_kill 0\n")
	useCgroupRoot(t, cgRoot)

	st := ReadServiceCgroup()
	assert.True(t, st.Available)
	assert.Equal(t, "/system.slice/tempest.service", st.Path)
	assert.Equal(t, int64(123456), st.MemoryCurrentBytes)
	assert.Equal(t, int64(0), st.MemoryMaxBytes, "max maps to 0")
	assert.True(t, st.MemoryUnlimited)
	assert.Equal(t, map[string]int64{"anon": 10, "file": 20, "kernel_stack": 4}, st.MemoryStat)
	assert.Equal(t, map[string]int64{"low": 0, "high": 1, "oom": 2, "oom_kill": 0}, st.MemoryEvents)

	// A numeric memory.max is a byte limit, not unlimited.
	writeFile(t, filepath.Join(cgDir, "memory.max"), "2147483648\n")
	st = ReadServiceCgroup()
	assert.True(t, st.Available)
	assert.Equal(t, int64(2147483648), st.MemoryMaxBytes)
	assert.False(t, st.MemoryUnlimited)

	// Missing cgroup tree (or no v2 line) degrades to unavailable.
	useCgroupRoot(t, filepath.Join(t.TempDir(), "missing"))
	st = ReadServiceCgroup()
	assert.False(t, st.Available)
	assert.Zero(t, st.MemoryCurrentBytes)
	assert.Empty(t, st.Path)

	writeFile(t, filepath.Join(procRoot, "self", "cgroup"), "12:cpuset:/only-v1\n")
	useCgroupRoot(t, cgRoot)
	st = ReadServiceCgroup()
	assert.False(t, st.Available)
}

func TestGoStatsPopulatesFields(t *testing.T) {
	st := ReadGo()
	assert.NotZero(t, st.HeapAlloc)
	assert.NotZero(t, st.HeapInuse)
	assert.NotZero(t, st.Sys)
	assert.NotZero(t, st.MemoryTotalBytes)
	assert.NotZero(t, st.HeapObjectsBytes)
	assert.Greater(t, st.Goroutines, 0)
	assert.Greater(t, st.GcHeapGoalBytes, uint64(0))
	assert.NotZero(t, st.NextGC)
}

func TestPrometheusFormatStable(t *testing.T) {
	snap := Snapshot{
		Process: ProcessStats{
			Available:      true,
			SmapsAvailable: true,
			RSSBytes:       1024,
			HWMBytes:       2048,
			PssBytes:       512,
			PrivateBytes:   256,
			Threads:        3,
		},
		GoRuntime: GoStats{
			HeapAlloc:    4096,
			HeapInuse:    8192,
			HeapIdle:     16384,
			HeapReleased: 32768,
			Sys:          65536,
			NextGC:       131072,
			NumGC:        7,
			Goroutines:   11,
		},
		ServiceCgroup: ServiceCgroupStats{
			Available:          true,
			MemoryCurrentBytes: 1000,
			MemoryMaxBytes:     0,
			MemoryUnlimited:    true,
		},
		Tempest: TempestStats{
			ContainersRunning:   2,
			GrainSessionsCached: 5,
			DebugRings:          4,
			DebugRingBytes:      900,
		},
	}
	out := Prometheus(snap)
	assert.Equal(t, out, Prometheus(snap), "output is deterministic")

	for _, want := range []string{
		"tempest_process_rss_bytes 1024\n",
		"tempest_process_hwm_bytes 2048\n",
		"tempest_process_pss_bytes 512\n",
		"tempest_process_private_bytes 256\n",
		"tempest_process_threads 3\n",
		"tempest_go_heap_alloc_bytes 4096\n",
		"tempest_go_heap_inuse_bytes 8192\n",
		"tempest_go_heap_idle_bytes 16384\n",
		"tempest_go_heap_released_bytes 32768\n",
		"tempest_go_sys_bytes 65536\n",
		"tempest_go_next_gc_bytes 131072\n",
		"tempest_go_goroutines 11\n",
		"tempest_go_gc_cycles_total 7\n",
		"tempest_service_cgroup_memory_current_bytes 1000\n",
		"tempest_service_cgroup_memory_max_bytes 0\n",
		"tempest_containers_running 2\n",
		"tempest_grain_sessions_cached 5\n",
		"tempest_debug_rings 4\n",
		"tempest_debug_ring_bytes 900\n",
	} {
		assert.Contains(t, out, want)
	}
	// The HELP line documents that 0 means unlimited.
	assert.Contains(t, out, "# HELP tempest_service_cgroup_memory_max_bytes Memory limit of the service's cgroup in bytes (0 means unlimited).\n")
	assert.NotContains(t, out, "grain-")
	// Fixed order: process before go before cgroup before tempest.
	idx := func(name string) int { return strings.Index(out, "\n"+name+" ") }
	order := []string{
		"tempest_process_rss_bytes",
		"tempest_go_heap_alloc_bytes",
		"tempest_service_cgroup_memory_current_bytes",
		"tempest_containers_running",
		"tempest_debug_ring_bytes",
	}
	last := -1
	for _, name := range order {
		i := idx(name)
		require.Greater(t, i, last, "%s out of order", name)
		last = i
	}

	// Unavailable sections are omitted rather than reported as zero.
	snap.Process.Available = false
	snap.ServiceCgroup.Available = false
	out = Prometheus(snap)
	assert.NotContains(t, out, "tempest_process_rss_bytes")
	assert.NotContains(t, out, "tempest_process_threads")
	assert.NotContains(t, out, "tempest_service_cgroup_memory_current_bytes")
	assert.Contains(t, out, "tempest_go_heap_alloc_bytes 4096")
	assert.Contains(t, out, "tempest_containers_running 2")

	// Without smaps_rollup, PSS/private are omitted while the status metrics
	// stay.
	snap.Process.Available = true
	snap.Process.SmapsAvailable = false
	out = Prometheus(snap)
	assert.Contains(t, out, "tempest_process_rss_bytes 1024")
	assert.NotContains(t, out, "tempest_process_pss_bytes")
	assert.NotContains(t, out, "tempest_process_private_bytes")
}

// TestPrometheusEmitsDatabaseMetrics covers M18-05 R4: the database block
// appears after the interface metrics with stable names and plain decimals.
func TestPrometheusEmitsDatabaseMetrics(t *testing.T) {
	snap := Snapshot{
		Database: DBStats{
			Available:                 true,
			PoolOpenConnections:       3,
			PoolIdleConnections:       2,
			PoolInUseConnections:      1,
			PoolWaitCount:             4,
			PoolWaitDurationSeconds:   0.0015,
			BusyErrors:                2,
			WriteTxCommitted:          10,
			WriteTxRolledBack:         1,
			WriteTxDurationSecondsSum: 0.00025,
			WriteTxDurationSecondsMax: 0.0001,
			ReadTxCount:               20,
			ReadTxDurationSecondsSum:  0.00005,
			WALBytes:                  4096,
			WALAvailable:              true,
		},
	}
	out := Prometheus(snap)
	for _, want := range []string{
		"tempest_db_pool_open_connections 3\n",
		"tempest_db_pool_idle_connections 2\n",
		"tempest_db_pool_in_use_connections 1\n",
		"tempest_db_pool_wait_count_total 4\n",
		"tempest_db_pool_wait_seconds_total 0.0015\n",
		"tempest_db_busy_errors_total 2\n",
		"tempest_db_write_tx_total 10\n",
		"tempest_db_write_tx_rollbacks_total 1\n",
		"tempest_db_write_tx_duration_seconds_sum 0.00025\n",
		"tempest_db_write_tx_duration_seconds_max 0.0001\n",
		"tempest_db_read_tx_total 20\n",
		"tempest_db_read_tx_duration_seconds_sum 0.00005\n",
		"tempest_db_wal_bytes 4096\n",
	} {
		assert.Contains(t, out, want)
	}
	// Database sample lines use plain decimal values, never exponents.
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "tempest_db_") {
			value := line[strings.LastIndex(line, " ")+1:]
			assert.NotContains(t, value, "e", "sample %q must be a plain decimal", line)
		}
	}
	// Fixed order: the database block follows the interface metrics.
	assert.Greater(t, strings.Index(out, "tempest_db_pool_open_connections 3"),
		strings.Index(out, "tempest_interface_capnp_connections_open"))

	// Unavailable section is omitted rather than reported as zeros.
	snap.Database.Available = false
	out = Prometheus(snap)
	assert.NotContains(t, out, "tempest_db_pool_open_connections")
	assert.NotContains(t, out, "tempest_db_wal_bytes")
}
