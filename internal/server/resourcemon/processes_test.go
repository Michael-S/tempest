package resourcemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
)

const testGrainID types.GrainID = "abcdefghijklmnopqrstuv"

// useTestCgroupBase points cgroup.BasePath at a temporary directory for one
// test.
func useTestCgroupBase(t *testing.T) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), "tempest")
	old := cgroup.BasePath
	cgroup.BasePath = base
	t.Cleanup(func() { cgroup.BasePath = old })
	return base
}

func writeGrainCgroupFile(t *testing.T, base, grainID, name, content string) {
	t.Helper()
	dir := filepath.Join(base, grainID)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
}

func writeFakeProc(t *testing.T, root string, pid string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
}

func smaps(pssKB, rssKB, privateCleanKB, privateDirtyKB int) string {
	return "Rss: " + itoa(rssKB) + " kB\n" +
		"Pss: " + itoa(pssKB) + " kB\n" +
		"Private_Clean: " + itoa(privateCleanKB) + " kB\n" +
		"Private_Dirty: " + itoa(privateDirtyKB) + " kB\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// TestReadGrainProcessesAggregatesAndSorts covers M9-05 R1: rows come from
// cgroup.procs, PSS/RSS/private are parsed from smaps_rollup, name and command
// fallbacks work, commands are folded/truncated safely, rows sort by PSS
// descending then PID ascending, and the PSS/RSS totals sum the kept rows.
func TestReadGrainProcessesAggregatesAndSorts(t *testing.T) {
	procRoot := filepath.Join(t.TempDir(), "proc")
	useProcRoot(t, procRoot)
	cgBase := useTestCgroupBase(t)

	writeGrainCgroupFile(t, cgBase, string(testGrainID), "cgroup.procs", "101\n102\n103\n")

	writeFakeProc(t, procRoot, "101", map[string]string{
		"comm":         "app\n",
		"cmdline":      "app\x00--serve\x00",
		"smaps_rollup": smaps(400, 900, 50, 50),
	})
	writeFakeProc(t, procRoot, "102", map[string]string{
		"comm":         "bridge\n",
		"smaps_rollup": smaps(600, 800, 10, 20),
	})
	longUnicode := strings.Repeat("é", 300)
	writeFakeProc(t, procRoot, "103", map[string]string{
		"comm":         "agent\n",
		"cmdline":      "agent\x00--flag\x01bad\x00" + longUnicode + "\x00",
		"smaps_rollup": smaps(600, 100, 0, 0),
	})

	got, err := ReadGrainProcesses(testGrainID)
	require.NoError(t, err)
	require.True(t, got.Available)
	require.Len(t, got.Processes, 3)

	// PSS descending; 102 and 103 tie at 600 kB so the lower PID comes first.
	assert.Equal(t, []int{102, 103, 101}, []int{
		got.Processes[0].PID, got.Processes[1].PID, got.Processes[2].PID,
	})

	bridge, agent, app := got.Processes[0], got.Processes[1], got.Processes[2]
	assert.Equal(t, "bridge", bridge.Name)
	assert.Equal(t, "bridge", bridge.Command, "an empty/missing cmdline must fall back to the name")
	assert.Equal(t, uint64(600*1024), bridge.PSSBytes)
	assert.Equal(t, uint64(800*1024), bridge.RSSBytes)
	assert.Equal(t, uint64(30*1024), bridge.PrivateBytes, "private is Private_Clean + Private_Dirty")

	assert.Equal(t, "app", app.Name)
	assert.Equal(t, "app --serve", app.Command)
	assert.Equal(t, uint64(400*1024), app.PSSBytes)
	assert.Equal(t, uint64(900*1024), app.RSSBytes)
	assert.Equal(t, uint64(100*1024), app.PrivateBytes)

	assert.Equal(t, "agent", agent.Name)
	assert.Len(t, []rune(agent.Command), maxCommandRunes, "command must truncate to the rune bound")
	assert.True(t, strings.HasPrefix(agent.Command, "agent --flag bad "),
		"control characters must fold to spaces before truncation: %q", agent.Command)
	assert.False(t, strings.ContainsAny(agent.Command, "\x00\x01"),
		"no control characters may survive in a command: %q", agent.Command)
	assert.True(t, strings.HasSuffix(agent.Command, "é"),
		"rune truncation must not split a UTF-8 sequence: %q", agent.Command)

	assert.Equal(t, uint64((600+600+400)*1024), got.TotalPSSBytes)
	assert.Equal(t, uint64((800+100+900)*1024), got.TotalRSSBytes)
}

// TestReadGrainProcessesSkipsVanishedAndMalformedPids covers R1's race
// handling: a non-numeric line, a pid whose /proc entries disappeared, and a
// pid without a readable smaps_rollup are skipped while valid rows remain.
func TestReadGrainProcessesSkipsVanishedAndMalformedPids(t *testing.T) {
	procRoot := filepath.Join(t.TempDir(), "proc")
	useProcRoot(t, procRoot)
	cgBase := useTestCgroupBase(t)

	writeGrainCgroupFile(t, cgBase, string(testGrainID), "cgroup.procs", "notapid\n999\n201\n202\n")
	writeFakeProc(t, procRoot, "201", map[string]string{
		"comm":         "ok\n",
		"smaps_rollup": smaps(100, 200, 5, 5),
	})
	// 202 exists but its smaps_rollup is missing (e.g. a restricted /proc).
	writeFakeProc(t, procRoot, "202", map[string]string{"comm": "nosmaps\n"})

	got, err := ReadGrainProcesses(testGrainID)
	require.NoError(t, err)
	require.True(t, got.Available)
	require.Len(t, got.Processes, 1)
	assert.Equal(t, 201, got.Processes[0].PID)
	assert.Equal(t, uint64(100*1024), got.TotalPSSBytes)
	assert.Equal(t, uint64(200*1024), got.TotalRSSBytes)
}

// TestReadGrainProcessesMissingCgroupIsUnavailable covers R1's cgroup-v2
// degradation: no cgroup directory is Available=false with a nil error.
func TestReadGrainProcessesMissingCgroupIsUnavailable(t *testing.T) {
	useProcRoot(t, filepath.Join(t.TempDir(), "proc"))
	useTestCgroupBase(t)

	got, err := ReadGrainProcesses(testGrainID)
	require.NoError(t, err)
	assert.False(t, got.Available)
	assert.Empty(t, got.Processes)
	assert.Zero(t, got.TotalPSSBytes)
	assert.Zero(t, got.TotalRSSBytes)
}

// TestReadGrainProcessesRejectsNonNumericPids covers the pitfall: only plain
// positive decimal pids from cgroup.procs are accepted. Traversal-looking,
// signed, zero, leading-zero and over-long lines are skipped.
func TestReadGrainProcessesRejectsNonNumericPids(t *testing.T) {
	procRoot := filepath.Join(t.TempDir(), "proc")
	useProcRoot(t, procRoot)
	cgBase := useTestCgroupBase(t)

	writeGrainCgroupFile(t, cgBase, string(testGrainID), "cgroup.procs",
		"../1\n-1\n0\n+5\n0123\n99999999999999999999\n12 34\n")
	// Seed /proc/1, /proc/5 and /proc/0 so an accepted malformed line would
	// show up as a process row.
	for _, pid := range []string{"0", "1", "5"} {
		writeFakeProc(t, procRoot, pid, map[string]string{
			"comm":         "escaped\n",
			"smaps_rollup": smaps(10, 10, 0, 0),
		})
	}

	got, err := ReadGrainProcesses(testGrainID)
	require.NoError(t, err)
	assert.True(t, got.Available)
	assert.Empty(t, got.Processes, "no malformed pid may reach the process table")
	assert.Zero(t, got.TotalPSSBytes)
}

// TestReadGrainProcessesNeverReadsEnvOrFollowsEscape covers R1/R5: the reader
// never surfaces /proc/<pid>/environ (only comm, cmdline and smaps_rollup)
// and a cgroup.procs traversal line cannot select a pid outside the cgroup.
func TestReadGrainProcessesNeverReadsEnvOrFollowsEscape(t *testing.T) {
	procRoot := filepath.Join(t.TempDir(), "proc")
	useProcRoot(t, procRoot)
	cgBase := useTestCgroupBase(t)

	writeGrainCgroupFile(t, cgBase, string(testGrainID), "cgroup.procs", "../1\n201\n")
	writeFakeProc(t, procRoot, "1", map[string]string{
		"comm":         "host\n",
		"cmdline":      "host\x00--secret\n",
		"environ":      "TEMPEST_TEST_SECRET=must-not-appear\x00",
		"smaps_rollup": smaps(10, 10, 0, 0),
	})
	writeFakeProc(t, procRoot, "201", map[string]string{
		"comm":         "worker\n",
		"cmdline":      "worker\x00--job\n",
		"environ":      "TEMPEST_TEST_SECRET=must-not-appear\x00",
		"smaps_rollup": smaps(50, 60, 1, 2),
	})

	got, err := ReadGrainProcesses(testGrainID)
	require.NoError(t, err)
	require.Len(t, got.Processes, 1)
	assert.Equal(t, 201, got.Processes[0].PID)
	joined := got.Processes[0].Name + " " + got.Processes[0].Command
	assert.NotContains(t, joined, "must-not-appear")
	assert.NotContains(t, joined, "environ")
	assert.NotContains(t, joined, "host")
}
