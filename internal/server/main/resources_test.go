package servermain

import (
	"encoding/json"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/resourcemon"
)

// useTestServiceCgroup replaces the cgroup reader for the duration of a test.
// Tests calling this must not be parallel.
func useTestServiceCgroup(t *testing.T, stats resourcemon.ServiceCgroupStats) {
	t.Helper()
	old := collectServiceCgroup
	collectServiceCgroup = func() resourcemon.ServiceCgroupStats { return stats }
	t.Cleanup(func() { collectServiceCgroup = old })
}

// TestSnapshotCountsTempestState covers M9-01 R3: the snapshot reports the
// running containers, cached grain sessions, debug rings and retained ring
// bytes from the server's state.
func TestSnapshotCountsTempestState(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	useTestServiceCgroup(t, resourcemon.ServiceCgroupStats{
		Available:          true,
		MemoryCurrentBytes: 42,
	})

	ring := logging.NewRing(10)
	_, _ = ring.WriteStream("stdout", []byte("hello\nworld\n"))

	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
		st.containers.rings["grain123"] = ring
		st.grainSessions[grainSessionKey{grainID: "grain123", userSessionID: "sid1"}] = grainSession{}
	})
	// server.Release calls Release on every cached grain session; the seeded
	// zero session has no web session, so remove it before the cleanup runs
	// (t.Cleanup is LIFO, so this runs before newTestServer's Release).
	t.Cleanup(func() {
		srv.state.With(func(st *serverState) {
			delete(st.grainSessions, grainSessionKey{grainID: "grain123", userSessionID: "sid1"})
		})
	})

	snap := srv.Snapshot()
	assert.False(t, snap.Time.IsZero())
	assert.Equal(t, 1, snap.Tempest.ContainersRunning)
	assert.Equal(t, 1, snap.Tempest.GrainSessionsCached)
	assert.Equal(t, 1, snap.Tempest.DebugRings)
	assert.Equal(t, int64(10), snap.Tempest.DebugRingBytes, "5 + 5 bytes of retained text")
	assert.True(t, snap.ServiceCgroup.Available)
	assert.Equal(t, int64(42), snap.ServiceCgroup.MemoryCurrentBytes)
	assert.Greater(t, snap.GoRuntime.Goroutines, 0)
}

// TestSnapshotZeroServerSafe: Snapshot works on a minimal &server{} with no
// state initialised (M9-01 Pitfalls).
func TestSnapshotZeroServerSafe(t *testing.T) {
	useTestServiceCgroup(t, resourcemon.ServiceCgroupStats{})
	var srv server
	snap := srv.Snapshot()
	assert.Zero(t, snap.Tempest.ContainersRunning)
	assert.Zero(t, snap.Tempest.DebugRings)
	assert.Zero(t, snap.Tempest.DebugRingBytes)
	assert.False(t, snap.Time.IsZero())
}

// TestControlSocketStatsReturnsJSON covers M9-01 R4: the stats command returns
// one line of JSON that unserializes into resourcemon.Snapshot and carries
// the Tempest counters.
func TestControlSocketStatsReturnsJSON(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	useTestServiceCgroup(t, resourcemon.ServiceCgroupStats{
		Available:          true,
		MemoryCurrentBytes: 99,
	})
	ring := logging.NewRing(10)
	_, _ = ring.WriteStream("stdout", []byte("hello\nworld\n"))
	srv.state.With(func(st *serverState) {
		st.containers.rings["grain123"] = ring
	})

	path := startTestControlSocket(t, srv)
	reply := controlRequest(t, path, "stats")
	require.Contains(t, reply, `{"time":`)
	require.Contains(t, reply, `"process"`)
	require.Contains(t, reply, `"tempest"`)
	require.NotContains(t, reply, "\n", "the control protocol is one line")

	var snap resourcemon.Snapshot
	require.NoError(t, json.Unmarshal([]byte(reply), &snap))
	assert.False(t, snap.Time.IsZero())
	assert.Equal(t, 1, snap.Tempest.DebugRings)
	assert.Equal(t, int64(10), snap.Tempest.DebugRingBytes)
	assert.Equal(t, int64(99), snap.ServiceCgroup.MemoryCurrentBytes)
}

// TestSnapshotIncludesDatabaseSection covers M18-05 R2: the snapshot JSON has
// a top-level `database` object with the stable keys, and a zero server
// reports available=false rather than panicking.
func TestSnapshotIncludesDatabaseSection(t *testing.T) {
	useTestServiceCgroup(t, resourcemon.ServiceCgroupStats{})
	var zero server
	zeroSnap := zero.Snapshot()
	assert.False(t, zeroSnap.Database.Available)
	zbuf, err := json.Marshal(zeroSnap)
	require.NoError(t, err)
	require.Contains(t, string(zbuf), `"database":{`)
	require.Contains(t, string(zbuf), `"available":false`)
	require.Contains(t, string(zbuf), `"walBytes":0`)

	// A live database reports Available=true and the JSON carries every key.
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	snap := srv.Snapshot()
	assert.True(t, snap.Database.Available)
	buf, err := json.Marshal(snap)
	require.NoError(t, err)
	for _, key := range []string{
		`"database"`, `"available"`, `"poolOpenConnections"`, `"poolIdleConnections"`,
		`"poolInUseConnections"`, `"poolWaitCount"`, `"poolWaitDurationSeconds"`,
		`"busyErrors"`, `"writeTxCommitted"`, `"writeTxRolledBack"`,
		`"writeTxDurationSecondsSum"`, `"writeTxDurationSecondsMax"`,
		`"readTxCount"`, `"readTxDurationSecondsSum"`, `"walBytes"`, `"walAvailable"`,
	} {
		assert.Contains(t, string(buf), key)
	}
	// Existing top-level keys stay unchanged.
	for _, key := range []string{`"time"`, `"process"`, `"go"`, `"serviceCgroup"`, `"tempest"`, `"interfaces"`} {
		assert.Contains(t, string(buf), key)
	}
}

// TestControlSocketStatsRejectsArguments keeps the control protocol's usage
// behaviour for the new command.
func TestControlSocketStatsRejectsArguments(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	path := startTestControlSocket(t, srv)

	reply := controlRequest(t, path, "stats extra")
	require.Contains(t, reply, "error: usage")
}
