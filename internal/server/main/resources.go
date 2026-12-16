package servermain

import (
	"time"

	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/resourcemon"
)

// collectServiceCgroup reads the service cgroup's stats for Snapshot. It is a
// package variable so tests can supply fixed values without depending on the
// host's cgroup layout.
var collectServiceCgroup = resourcemon.ReadServiceCgroup

// Snapshot returns a point-in-time resource snapshot of the running server
// (M9-01): process RSS/PSS/VmHWM, Go runtime memory and GC state, the
// service cgroup's memory, and Tempest's own in-process counters.
//
// The state lock is held only to copy the counters and ring pointers; rings
// are measured after the lock is released, and /proc and cgroup reads happen
// outside it. Safe on a zero server value.
func (s *server) Snapshot() resourcemon.Snapshot {
	var counters resourcemon.TempestStats
	var rings []*logging.Ring
	s.state.With(func(st *serverState) {
		counters.ContainersRunning = len(st.containers.containersByGrainID)
		counters.GrainSessionsCached = len(st.grainSessions)
		counters.DebugRings = len(st.containers.rings)
		if n := len(st.containers.rings); n > 0 {
			rings = make([]*logging.Ring, 0, n)
			for _, r := range st.containers.rings {
				if r != nil {
					rings = append(rings, r)
				}
			}
		}
	})
	var ringBytes int64
	for _, r := range rings {
		ringBytes += int64(r.Bytes())
	}
	counters.DebugRingBytes = ringBytes

	return resourcemon.Snapshot{
		Time:          time.Now().UTC(),
		Process:       resourcemon.ReadProcess(),
		GoRuntime:     resourcemon.ReadGo(),
		ServiceCgroup: collectServiceCgroup(),
		Tempest:       counters,
		Interfaces:    s.interfaceMetrics.snapshot(),
	}
}
