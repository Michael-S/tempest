// Package resourcemon collects a snapshot of the Tempest server process's
// own resource usage (M9-01, option S2 in doc/resource-monitoring-options.md).
//
// It has no dependency on the server package so it can be unit-tested on the
// host and reused by later steps (the admin resource page and interface-cost
// attribution).
package resourcemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProcRoot is the root of the process filesystem. Production reads /proc;
// tests point it at a temporary tree.
var ProcRoot = "/proc"

// CgroupRoot is the unified cgroup v2 mount point. Production reads
// /sys/fs/cgroup; tests point it at a temporary tree.
var CgroupRoot = "/sys/fs/cgroup"

// ProcessStats is the server process's memory and thread usage read from
// /proc/self/status and /proc/self/smaps_rollup.
type ProcessStats struct {
	// Available reports whether /proc/self/status could be parsed.
	Available bool `json:"available"`
	// SmapsAvailable reports whether /proc/self/smaps_rollup could be parsed.
	// When false the PSS and Private fields are zero, not an error.
	SmapsAvailable bool `json:"smapsAvailable"`

	RSSBytes      int64 `json:"rssBytes"`
	HWMBytes      int64 `json:"hwmBytes"`
	VmSizeBytes   int64 `json:"vmSizeBytes"`
	Threads       int   `json:"threads"`
	SmapsRssBytes int64 `json:"smapsRssBytes"`
	PssBytes      int64 `json:"pssBytes"`
	PrivateBytes  int64 `json:"privateBytes"`
}

// ReadProcess reads ProcessStats from ProcRoot. Missing or unreadable files
// degrade to Available/SmapsAvailable false and zero fields; the function
// never fails.
func ReadProcess() ProcessStats {
	var st ProcessStats
	if data, err := os.ReadFile(filepath.Join(ProcRoot, "self", "status")); err == nil {
		st.Available = true
		for _, line := range strings.Split(string(data), "\n") {
			key, rest, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			switch key {
			case "VmRSS":
				st.RSSBytes = parseKB(rest)
			case "VmHWM":
				st.HWMBytes = parseKB(rest)
			case "VmSize":
				st.VmSizeBytes = parseKB(rest)
			case "Threads":
				if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
					st.Threads = n
				}
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(ProcRoot, "self", "smaps_rollup")); err == nil {
		st.SmapsAvailable = true
		var private int64
		for _, line := range strings.Split(string(data), "\n") {
			key, rest, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			switch key {
			case "Rss":
				st.SmapsRssBytes = parseKB(rest)
			case "Pss":
				st.PssBytes = parseKB(rest)
			case "Private_Clean", "Private_Dirty":
				private += parseKB(rest)
			}
		}
		st.PrivateBytes = private
	}
	return st
}

// parseKB parses a /proc field value in kB ("  1234 kB") and returns bytes.
// Unparseable values yield zero.
func parseKB(field string) int64 {
	fields := strings.Fields(field)
	if len(fields) == 0 {
		return 0
	}
	n, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return int64(n * 1024)
}
