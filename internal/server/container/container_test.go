package container

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
)

const containerTestGrainID = types.GrainID("abcdefghijklmnopqrstuv")

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func withTempCgroupBase(t *testing.T) string {
	t.Helper()
	old := cgroup.BasePath
	base := filepath.Join(t.TempDir(), "tempest")
	require.NoError(t, os.MkdirAll(base, 0o755))
	cgroup.BasePath = base
	t.Cleanup(func() { cgroup.BasePath = old })
	return base
}

// TestReportCgroupExitReadsOOMKillsAndRemovesDir covers R2/R3: the supervisor
// reads memory.events after Wait, reports the oom_kill count, and removes the
// cgroup directory.
func TestReportCgroupExitReadsOOMKillsAndRemovesDir(t *testing.T) {
	base := withTempCgroupBase(t)
	dir := filepath.Join(base, string(containerTestGrainID))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "memory.events"),
		[]byte("low 0\nhigh 0\nmax 3\noom 1\noom_kill 2\noom_group_kill 2\n"), 0o644))

	cmd := pkgCommand{Command: Command{GrainID: containerTestGrainID, Log: testLogger()}}
	got := cmd.reportCgroupExit()
	assert.Equal(t, uint64(2), got, "oom_kill from memory.events must be reported")
	_, err := os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "the cgroup directory must be removed after exit")
}

// TestReportCgroupExitRecordsFinalUsage covers M9-03 R3: the supervisor reads
// the grain's final cgroup usage before removing the directory and invokes
// OnCgroupExit with it; the OOM-kill count still comes from memory.events.
func TestReportCgroupExitRecordsFinalUsage(t *testing.T) {
	base := withTempCgroupBase(t)
	dir := filepath.Join(base, string(containerTestGrainID))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range map[string]string{
		"memory.current": "1234\n",
		"memory.max":     "max\n",
		"cpu.max":        "100000 100000\n",
		"cpu.stat":       "usage_usec 5000\n",
		"pids.current":   "2\n",
		"pids.max":       "64\n",
		"memory.events":  "low 0\nhigh 0\nmax 1\noom 1\noom_kill 4\noom_group_kill 0\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}

	var gotID types.GrainID
	var gotUsage cgroup.Usage
	calls := 0
	cmd := pkgCommand{Command: Command{
		GrainID: containerTestGrainID,
		Log:     testLogger(),
		OnCgroupExit: func(grainID types.GrainID, usage cgroup.Usage) {
			calls++
			gotID = grainID
			gotUsage = usage
		},
	}}
	got := cmd.reportCgroupExit()
	assert.Equal(t, uint64(4), got, "oom_kill must still be reported from memory.events")
	require.Equal(t, 1, calls, "OnCgroupExit must be invoked exactly once")
	assert.Equal(t, containerTestGrainID, gotID)
	assert.True(t, gotUsage.Available)
	assert.Equal(t, uint64(1234), gotUsage.MemoryCurrent)
	assert.Equal(t, uint64(4), gotUsage.MemoryEventsOOMKill)
	assert.Zero(t, gotUsage.MemoryMax, "max maps to unlimited (0)")
	_, err := os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "the cgroup directory must be removed after the hook runs")
}

// TestNoCgroupV2Degrades covers R6 for the supervisor: with no cgroup v2
// directory, reading events and cleaning up are no-ops, not failures.
func TestNoCgroupV2Degrades(t *testing.T) {
	old := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "no-cgroup-v2")
	t.Cleanup(func() { cgroup.BasePath = old })

	cmd := pkgCommand{Command: Command{GrainID: containerTestGrainID, Log: testLogger()}}
	assert.Zero(t, cmd.reportCgroupExit())
}

// TestGrainExitStatusAcceptance covers M6-06 R3's exit-code contract in the
// supervisor: exit status 2 ("grain agent exited") is a normal grain exit,
// while a different non-zero status is still a launcher failure.
func TestGrainExitStatusAcceptance(t *testing.T) {
	err := exec.Command("sh", "-c", "exit 2").Run()
	if err == nil {
		t.Fatal("expected an exit status 2 error")
	}
	assert.True(t, isGrainExitStatus(err), "exit 2 is the documented grain-agent-exited status")
	assert.False(t, isGrainExitStatus(nil), "no error is not a grain exit status")
	assert.False(t, isGrainExitStatus(exec.Command("sh", "-c", "exit 1").Run()),
		"exit 1 is a launcher setup/wait failure, not a grain exit")
}
