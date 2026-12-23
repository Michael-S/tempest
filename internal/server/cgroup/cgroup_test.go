package cgroup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
)

const testGrainID = types.GrainID("abcdefghijklmnopqrstuv") // 22 chars

// withTempBase points BasePath at a fresh temporary directory for the test and
// restores it afterwards. Tests using it must not be t.Parallel.
func withTempBase(t *testing.T) string {
	t.Helper()
	old := BasePath
	dir := t.TempDir()
	BasePath = filepath.Join(dir, "tempest")
	require.NoError(t, os.MkdirAll(BasePath, 0o755))
	t.Cleanup(func() { BasePath = old })
	return BasePath
}

func writeCgroupFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
}

func TestInitDelegatedUsesSystemdUnitCgroup(t *testing.T) {
	oldBase := BasePath
	oldRoot := cgroupV2Root
	oldProc := procSelfCgroup
	t.Cleanup(func() {
		BasePath = oldBase
		cgroupV2Root = oldRoot
		procSelfCgroup = oldProc
	})
	root := t.TempDir()
	cgroupV2Root = root
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	unitDir := filepath.Join(root, "system.slice", "tempest.service")
	require.NoError(t, os.MkdirAll(filepath.Join(unitDir, DelegateSubgroup), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(unitDir, "cgroup.subtree_control"), []byte("memory\n"), 0o644))
	proc := filepath.Join(t.TempDir(), "cgroup")
	require.NoError(t, os.WriteFile(proc, []byte("0::/system.slice/tempest.service/supervisor\n"), 0o644))
	procSelfCgroup = proc

	require.NoError(t, initDelegated(root, proc))
	assert.Equal(t, unitDir, BasePath)
	data, err := os.ReadFile(filepath.Join(unitDir, "cgroup.subtree_control"))
	require.NoError(t, err)
	assert.Equal(t, "memory\n+cpu +pids\n", string(data))
}

func TestInitDelegatedRejectsNonDelegatedCgroup(t *testing.T) {
	oldBase := BasePath
	oldRoot := cgroupV2Root
	oldProc := procSelfCgroup
	t.Cleanup(func() {
		BasePath = oldBase
		cgroupV2Root = oldRoot
		procSelfCgroup = oldProc
	})
	root := t.TempDir()
	cgroupV2Root = root
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proc := filepath.Join(t.TempDir(), "cgroup")
	require.NoError(t, os.WriteFile(proc, []byte("0::/system.slice/tempest.service\n"), 0o644))
	procSelfCgroup = proc
	BasePath = oldBase

	err := initDelegated(root, proc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DelegateSubgroup")
	assert.Equal(t, oldBase, BasePath, "BasePath must stay unchanged on failure")
}

func TestSelfCgroupPath(t *testing.T) {
	got, err := selfCgroupPath("12:pids:/ignored\n0::/system.slice/tempest.service/supervisor\n")
	require.NoError(t, err)
	assert.Equal(t, "/system.slice/tempest.service/supervisor", got)
	_, err = selfCgroupPath("12:pids:/legacy\n")
	assert.Error(t, err)
}

func TestValidateLimits(t *testing.T) {
	for _, s := range []string{"2147483648", "max", "1"} {
		assert.NoError(t, ValidateMemoryMax(s), "memory.max %q", s)
	}
	for _, s := range []string{"0", "-1", "", "1GiB", "12 34"} {
		assert.Error(t, ValidateMemoryMax(s), "memory.max %q should be rejected", s)
	}
	for _, s := range []string{"512", "max", "1"} {
		assert.NoError(t, ValidatePidsMax(s), "pids.max %q", s)
	}
	for _, s := range []string{"0", "-3", "", "lots"} {
		assert.Error(t, ValidatePidsMax(s), "pids.max %q should be rejected", s)
	}
	for _, s := range []string{"max", "50000 100000", "max 100000", "100 100"} {
		assert.NoError(t, ValidateCPUMax(s), "cpu.max %q", s)
	}
	for _, s := range []string{"", "50000", "0 100000", "50000 0", "a b", "1 2 3"} {
		assert.Error(t, ValidateCPUMax(s), "cpu.max %q should be rejected", s)
	}
	lim, err := NormalizeLimits(" 2048 ", "  50000   100000 ", " 64 ")
	require.NoError(t, err)
	assert.Equal(t, Limits{MemoryMax: "2048", CPUMax: "50000 100000", PidsMax: "64"}, lim)
}

func TestReadUsageMissingCgroupIsUnavailable(t *testing.T) {
	withTempBase(t)
	u, err := ReadUsage(testGrainID)
	require.NoError(t, err, "a missing cgroup is the graceful no-cgroup-v2 case")
	assert.False(t, u.Available)
}

func TestReadUsageReadsCountersAndLimits(t *testing.T) {
	base := withTempBase(t)
	dir := filepath.Join(base, string(testGrainID))
	writeCgroupFiles(t, dir, map[string]string{
		"memory.current": "1048576\n",
		"memory.max":     "2147483648\n",
		"cpu.max":        "50000 100000\n",
		"cpu.stat":       "usage_usec 123456\nuser_usec 100000\nsystem_usec 23456\n",
		"pids.current":   "7\n",
		"pids.max":       "512\n",
	})
	u, err := ReadUsage(testGrainID)
	require.NoError(t, err)
	assert.True(t, u.Available)
	assert.Equal(t, uint64(1048576), u.MemoryCurrent)
	assert.Equal(t, uint64(2147483648), u.MemoryMax)
	assert.Equal(t, uint64(123456), u.CPUUsageUsec)
	assert.Equal(t, uint64(50000), u.CPUMaxQuota)
	assert.Equal(t, uint64(100000), u.CPUMaxPeriod)
	assert.Equal(t, uint64(7), u.PidsCurrent)
	assert.Equal(t, uint64(512), u.PidsMax)
}

// TestReadUsageMemoryDetails covers M9-02 R1: memory.peak, the memory.stat
// breakdown, the running memory.events counters and SampledAt are populated
// from the optional kernel files.
func TestReadUsageMemoryDetails(t *testing.T) {
	base := withTempBase(t)
	dir := filepath.Join(base, string(testGrainID))
	writeCgroupFiles(t, dir, map[string]string{
		"memory.current": "1048576\n",
		"memory.max":     "2147483648\n",
		"cpu.max":        "50000 100000\n",
		"cpu.stat":       "usage_usec 123456\n",
		"pids.current":   "7\n",
		"pids.max":       "512\n",
		"memory.peak":    "9000000\n",
		"memory.stat":    "anon 300\ndirty 10\nfile 400\nkernel 100\nslab 50\nsock 25\nshmem 75\ninactive_file 400\n",
		"memory.events":  "low 0\nhigh 4\nmax 3\noom 2\noom_kill 1\noom_group_kill 6\n",
	})
	before := time.Now()
	u, err := ReadUsage(testGrainID)
	require.NoError(t, err)
	require.True(t, u.Available)
	assert.Equal(t, uint64(9000000), u.MemoryPeak)
	assert.Equal(t, uint64(300), u.MemoryAnon)
	assert.Equal(t, uint64(400), u.MemoryFile)
	assert.Equal(t, uint64(100), u.MemoryKernel)
	assert.Equal(t, uint64(50), u.MemorySlab)
	assert.Equal(t, uint64(25), u.MemorySock)
	assert.Equal(t, uint64(75), u.MemoryShmem)
	assert.Equal(t, uint64(4), u.MemoryEventsHigh)
	assert.Equal(t, uint64(3), u.MemoryEventsMax)
	assert.Equal(t, uint64(2), u.MemoryEventsOOM)
	assert.Equal(t, uint64(1), u.MemoryEventsOOMKill)
	assert.Equal(t, uint64(6), u.MemoryEventsOOMGroupKill)
	assert.False(t, u.SampledAt.IsZero())
	assert.False(t, u.SampledAt.Before(before))
	assert.False(t, u.SampledAt.After(time.Now()))
}

// TestReadUsageOptionalFilesMissing covers M9-02 R1: required files only
// leaves the memory details zero, with Available=true and no error.
func TestReadUsageOptionalFilesMissing(t *testing.T) {
	base := withTempBase(t)
	dir := filepath.Join(base, string(testGrainID))
	writeCgroupFiles(t, dir, map[string]string{
		"memory.current": "1048576\n",
		"memory.max":     "2147483648\n",
		"cpu.max":        "50000 100000\n",
		"cpu.stat":       "usage_usec 123456\n",
		"pids.current":   "7\n",
		"pids.max":       "512\n",
	})
	u, err := ReadUsage(testGrainID)
	require.NoError(t, err)
	assert.True(t, u.Available)
	assert.Zero(t, u.MemoryPeak)
	assert.Zero(t, u.MemoryAnon)
	assert.Zero(t, u.MemoryFile)
	assert.Zero(t, u.MemoryKernel)
	assert.Zero(t, u.MemorySlab)
	assert.Zero(t, u.MemorySock)
	assert.Zero(t, u.MemoryShmem)
	assert.Zero(t, u.MemoryEventsHigh)
	assert.Zero(t, u.MemoryEventsMax)
	assert.Zero(t, u.MemoryEventsOOM)
	assert.Zero(t, u.MemoryEventsOOMKill)
	assert.Zero(t, u.MemoryEventsOOMGroupKill)
	assert.False(t, u.SampledAt.IsZero(), "a live snapshot has a sample time even without optional files")
}

// TestReadUsageStatsParserSkipsMalformed covers M9-02 R1: malformed lines and
// unknown keys in memory.stat/memory.events do not fail the snapshot.
func TestReadUsageStatsParserSkipsMalformed(t *testing.T) {
	base := withTempBase(t)
	dir := filepath.Join(base, string(testGrainID))
	writeCgroupFiles(t, dir, map[string]string{
		"memory.current": "1048576\n",
		"memory.max":     "2147483648\n",
		"cpu.max":        "50000 100000\n",
		"cpu.stat":       "usage_usec 123456\n",
		"pids.current":   "7\n",
		"pids.max":       "512\n",
		"memory.stat":    "junk\nnotanumber xyz\nanon 123\nunknown_key 999\ntoo many fields here\nfile 0\n",
		"memory.events":  "garbage\noom_kill notint\nmax 2\nextra\n",
	})
	u, err := ReadUsage(testGrainID)
	require.NoError(t, err)
	require.True(t, u.Available)
	assert.Equal(t, uint64(123), u.MemoryAnon)
	assert.Zero(t, u.MemoryFile, "a zero value parses as zero")
	assert.Zero(t, u.MemoryKernel)
	assert.Equal(t, uint64(2), u.MemoryEventsMax)
	assert.Zero(t, u.MemoryEventsOOMKill, "a non-numeric value is skipped")

	// The parser itself skips junk, unknown keys are kept, and malformed
	// values are dropped.
	vals := parseKeyedUint64([]byte("anon 42\nbroken\nbad value\nneg -1\n  spaced   7  \n"))
	assert.Equal(t, map[string]uint64{"anon": 42, "spaced": 7}, vals)
}

func TestReadUsageUnlimitedMapsToZero(t *testing.T) {
	base := withTempBase(t)
	dir := filepath.Join(base, string(testGrainID))
	writeCgroupFiles(t, dir, map[string]string{
		"memory.current": "0",
		"memory.max":     "max\n",
		"cpu.max":        "max 100000\n",
		"cpu.stat":       "usage_usec 0\n",
		"pids.current":   "1\n",
		"pids.max":       "max\n",
	})
	u, err := ReadUsage(testGrainID)
	require.NoError(t, err)
	assert.Zero(t, u.MemoryMax)
	assert.Zero(t, u.CPUMaxQuota)
	assert.Equal(t, uint64(100000), u.CPUMaxPeriod)
	assert.Zero(t, u.PidsMax)
}

func TestReadOOMEvents(t *testing.T) {
	base := withTempBase(t)
	dir := filepath.Join(base, string(testGrainID))
	writeCgroupFiles(t, dir, map[string]string{
		"memory.events": "low 0\nhigh 0\nmax 3\noom 1\noom_kill 2\noom_group_kill 2\n",
	})
	events, err := ReadOOMEvents(testGrainID)
	require.NoError(t, err)
	assert.Equal(t, uint64(2), events["oom_kill"])
	assert.Equal(t, uint64(2), events["oom_group_kill"])

	// A missing cgroup is not an error.
	require.NoError(t, os.RemoveAll(dir))
	events, err = ReadOOMEvents(testGrainID)
	require.NoError(t, err)
	assert.Nil(t, events)
}

func TestLimitNumbers(t *testing.T) {
	mem, quota, period, pids := LimitNumbers(Limits{
		MemoryMax: "2147483648", CPUMax: "50000 100000", PidsMax: "512",
	})
	assert.Equal(t, uint64(2147483648), mem)
	assert.Equal(t, uint64(50000), quota)
	assert.Equal(t, uint64(100000), period)
	assert.Equal(t, uint64(512), pids)

	mem, quota, period, pids = LimitNumbers(Limits{MemoryMax: "max", CPUMax: "max", PidsMax: "max"})
	assert.Zero(t, mem)
	assert.Zero(t, quota)
	assert.Zero(t, period)
	assert.Zero(t, pids)
}

func TestRemoveDeletesCgroup(t *testing.T) {
	base := withTempBase(t)
	dir := filepath.Join(base, string(testGrainID))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, Remove(testGrainID))
	_, err := os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "the cgroup directory must be removed")

	// Removing an already-absent cgroup is a no-op (R6).
	assert.NoError(t, Remove(testGrainID))
}

func TestRejectsInvalidGrainID(t *testing.T) {
	withTempBase(t)
	_, err := Dir("../escape")
	assert.ErrorIs(t, err, ErrInvalidGrainID)
	_, err = ReadUsage("bad")
	assert.ErrorIs(t, err, ErrInvalidGrainID)
	assert.ErrorIs(t, Remove("bad"), ErrInvalidGrainID)
}
