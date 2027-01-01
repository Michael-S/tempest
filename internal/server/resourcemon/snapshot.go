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

// DBStats mirrors database.DBStats (M18-05) with the same JSON field names.
// It is a local copy so the pure resourcemon package does not import the
// database package (and its cgo driver); servermain maps database.DBStats
// into this struct in resources.go. Available is false when no database
// snapshot was taken (zero server or closed handle); the database metrics
// are then omitted from the Prometheus output.
type DBStats struct {
	Available               bool    `json:"available"`
	PoolOpenConnections     int     `json:"poolOpenConnections"`
	PoolIdleConnections     int     `json:"poolIdleConnections"`
	PoolInUseConnections    int     `json:"poolInUseConnections"`
	PoolWaitCount           int64   `json:"poolWaitCount"`
	PoolWaitDurationSeconds float64 `json:"poolWaitDurationSeconds"`

	BusyErrors int64 `json:"busyErrors"`

	WriteTxCommitted          int64   `json:"writeTxCommitted"`
	WriteTxRolledBack         int64   `json:"writeTxRolledBack"`
	WriteTxDurationSecondsSum float64 `json:"writeTxDurationSecondsSum"`
	WriteTxDurationSecondsMax float64 `json:"writeTxDurationSecondsMax"`

	ReadTxCount              int64   `json:"readTxCount"`
	ReadTxDurationSecondsSum float64 `json:"readTxDurationSecondsSum"`

	WALBytes     int64 `json:"walBytes"`
	WALAvailable bool  `json:"walAvailable"`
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
	Database      DBStats            `json:"database"`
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
