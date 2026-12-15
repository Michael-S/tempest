package cgroup

import (
	"os"
	"path/filepath"
	"testing"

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
