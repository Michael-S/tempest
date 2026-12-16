package resourcemon

import "time"

// TempestStats holds the server's own in-process counters. The counters are
// supplied by servermain (which owns the state) to avoid an import cycle.
type TempestStats struct {
	ContainersRunning   int   `json:"containersRunning"`
	GrainSessionsCached int   `json:"grainSessionsCached"`
	DebugRings          int   `json:"debugRings"`
	DebugRingBytes      int64 `json:"debugRingBytes"`
}

// Snapshot is one point-in-time resource snapshot returned by `tempest stats`
// and stored in the control-socket reply. Field names are the stable JSON
// contract.
type Snapshot struct {
	Time          time.Time          `json:"time"`
	Process       ProcessStats       `json:"process"`
	GoRuntime     GoStats            `json:"go"`
	ServiceCgroup ServiceCgroupStats `json:"serviceCgroup"`
	Tempest       TempestStats       `json:"tempest"`
	Interfaces    InterfaceStats     `json:"interfaces"`
}

// Collect gathers the process, Go runtime and service cgroup stats and
// combines them with the caller-supplied Tempest counters.
func Collect(tempest TempestStats) Snapshot {
	return Snapshot{
		Time:          time.Now().UTC(),
		Process:       ReadProcess(),
		GoRuntime:     ReadGo(),
		ServiceCgroup: ReadServiceCgroup(),
		Tempest:       tempest,
	}
}
