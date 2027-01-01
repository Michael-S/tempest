package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/resourcemon"
)

// statsTestSnapshot is the fixed snapshot the fake control socket serves.
func statsTestSnapshot() resourcemon.Snapshot {
	return resourcemon.Snapshot{
		Time: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
		Process: resourcemon.ProcessStats{
			Available:      true,
			SmapsAvailable: true,
			RSSBytes:       12 * 1024 * 1024,
			HWMBytes:       16 * 1024 * 1024,
			VmSizeBytes:    100 * 1024 * 1024,
			Threads:        9,
			PssBytes:       10 * 1024 * 1024,
			PrivateBytes:   8 * 1024 * 1024,
		},
		GoRuntime: resourcemon.GoStats{
			HeapAlloc:  4 * 1024 * 1024,
			HeapInuse:  6 * 1024 * 1024,
			Goroutines: 21,
			NumGC:      3,
		},
		ServiceCgroup: resourcemon.ServiceCgroupStats{
			Available:          true,
			Path:               "/system.slice/tempest.service",
			MemoryCurrentBytes: 20 * 1024 * 1024,
			MemoryMaxBytes:     512 * 1024 * 1024,
		},
		Tempest: resourcemon.TempestStats{
			ContainersRunning:   1,
			GrainSessionsCached: 2,
			DebugRings:          3,
			DebugRingBytes:      2048,
		},
		Interfaces: resourcemon.InterfaceStats{
			Categories: []resourcemon.InterfaceCategoryStats{
				{Interface: "shell", Requests: 5, Active: 0, RequestBytes: 10, ResponseBytes: 20},
			},
			Grains: []resourcemon.InterfaceGrainStats{
				{GrainID: "abcdefghijklmnopqrstuv", Requests: 4, Active: 0, RequestBytes: 6, ResponseBytes: 7},
			},
			Capnp: resourcemon.InterfaceCapnpStats{
				ConnectionsOpen: 1, InMessages: 2, OutMessages: 3, InBytes: 4, OutBytes: 5,
			},
		},
		Database: resourcemon.DBStats{
			Available:                 true,
			PoolOpenConnections:       3,
			PoolIdleConnections:       2,
			PoolInUseConnections:      1,
			PoolWaitCount:             7,
			PoolWaitDurationSeconds:   0.0125,
			BusyErrors:                2,
			WriteTxCommitted:          10,
			WriteTxRolledBack:         1,
			WriteTxDurationSecondsSum: 0.02,
			WriteTxDurationSecondsMax: 0.005,
			ReadTxCount:               100,
			ReadTxDurationSecondsSum:  0.05,
			WALBytes:                  3 * 1024 * 1024,
			WALAvailable:              true,
		},
	}
}

// startFakeStatsSocket starts a unix listener that answers each stats request
// with reply. It verifies the request line is "stats".
func startFakeStatsSocket(t *testing.T, reply string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "control.sock")
	ln, err := net.Listen("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				line, _ := bufio.NewReader(c).ReadString('\n')
				if strings.TrimSpace(line) != "stats" {
					fmt.Fprintf(c, "error: unexpected request %q\n", strings.TrimSpace(line))
					return
				}
				fmt.Fprintf(c, "%s\n", reply)
			}(conn)
		}
	}()
	return path
}

func TestCLIStatsUsageAndUnknownFormat(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"unknown format", []string{"stats", "--format", "bogus"}},
		{"extra argument", []string{"stats", "extra"}},
		{"unknown flag", []string{"stats", "--nope"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI(tc.args, &stdout, &stderr, cliDeps{})
			assert.Equal(t, 2, code)
			assert.Zero(t, stdout.Len(), "usage errors must not write to stdout")
		})
	}
}

func TestCLIStatsReadsControlSocketAndFormats(t *testing.T) {
	reply, err := json.Marshal(statsTestSnapshot())
	require.NoError(t, err)
	sock := startFakeStatsSocket(t, string(reply))

	// Default format is the human table.
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"stats", "--control-socket", sock}, &stdout, &stderr, cliDeps{})
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	out := stdout.String()
	assert.Contains(t, out, "RSS")
	assert.Contains(t, out, "Go heap")
	assert.Contains(t, out, "12.0 MiB")
	assert.Contains(t, out, "Containers running: 1")
	assert.Contains(t, out, "Interface serving cost (server process):")
	assert.Contains(t, out, "shell: 5 request(s), 0 active, 10 B in / 20 B out")
	assert.Contains(t, out, "grain abcdefghijklmnopqrstuv: 4 request(s), 0 active, 7 B response bytes")

	// JSON format emits one parseable line equal to the snapshot.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"stats", "--format", "json", "--control-socket", sock}, &stdout, &stderr, cliDeps{})
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	assert.Equal(t, 1, strings.Count(strings.TrimSpace(stdout.String()), "\n")+1, "json is one line")
	var got resourcemon.Snapshot
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, statsTestSnapshot().Tempest, got.Tempest)
	assert.Equal(t, statsTestSnapshot().Interfaces, got.Interfaces,
		"the JSON snapshot must include the interface section")
	assert.Equal(t, statsTestSnapshot().Database, got.Database,
		"the JSON snapshot must include the database section")
	assert.Contains(t, stdout.String(), `"database"`)
	assert.Contains(t, stdout.String(), `"walBytes":3145728`)
	assert.Equal(t, int64(12*1024*1024), got.Process.RSSBytes)
	assert.True(t, got.Time.Equal(statsTestSnapshot().Time))

	// Prometheus format.
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"stats", "--format", "prometheus", "--control-socket", sock}, &stdout, &stderr, cliDeps{})
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	assert.Contains(t, stdout.String(), "tempest_process_rss_bytes 12582912\n")
	assert.Contains(t, stdout.String(), "tempest_containers_running 1\n")
	assert.Contains(t, stdout.String(), `tempest_interface_requests_total{interface="shell"} 5`+"\n")
	assert.Contains(t, stdout.String(), `tempest_interface_grain_proxy_requests_total{grain="abcdefghijklmnopqrstuv"} 4`+"\n")
}

func TestCLIStatsTablePrintsDatabaseSection(t *testing.T) {
	var stdout bytes.Buffer
	printStatsTable(&stdout, statsTestSnapshot())
	out := stdout.String()
	for _, want := range []string{
		"Database:",
		"  Pool connections: 3 open, 1 in use, 2 idle",
		"  Pool waits: 7 (12.5 ms)",
		"  Write transactions: 10 committed, 1 rolled back, avg 2.0 ms, max 5.0 ms",
		"  Read transactions: 100, total 50.0 ms",
		"  Busy errors: 2",
		"  WAL size: 3.0 MiB",
	} {
		assert.Contains(t, out, want)
	}

	// Without a database snapshot the section is labelled unavailable.
	snap := statsTestSnapshot()
	snap.Database = resourcemon.DBStats{}
	stdout.Reset()
	printStatsTable(&stdout, snap)
	assert.Contains(t, stdout.String(), "Database: unavailable (no database snapshot)")

	// An in-memory/unknown database reports the WAL as unavailable.
	snap = statsTestSnapshot()
	snap.Database.WALAvailable = false
	snap.Database.WALBytes = 0
	stdout.Reset()
	printStatsTable(&stdout, snap)
	assert.Contains(t, stdout.String(), "WAL size: unavailable")
}

func TestCLIStatsControlErrors(t *testing.T) {
	// No server listening: exit 1 with a tempest: stats: error on stderr.
	missing := filepath.Join(t.TempDir(), "missing.sock")
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"stats", "--control-socket", missing}, &stdout, &stderr, cliDeps{})
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "tempest: stats:")
	assert.Zero(t, stdout.Len())

	// An error reply becomes exit 1 and the server's message.
	errorSock := startFakeStatsSocket(t, "error: boom")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"stats", "--control-socket", errorSock}, &stdout, &stderr, cliDeps{})
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "tempest: stats: boom")

	// A non-JSON reply fails to parse and exits 1.
	badSock := startFakeStatsSocket(t, "not json")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"stats", "--control-socket", badSock}, &stdout, &stderr, cliDeps{})
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "tempest: stats:")
}

func TestCLIStatsDelegates(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"stats", "--format", "json"}, &stdout, &stderr, f.deps())
	require.Equal(t, 0, code)
	assert.Equal(t, 1, f.statsCalls)
	assert.Equal(t, []string{"--format", "json"}, f.statsArgs)
}
