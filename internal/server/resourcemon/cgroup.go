package resourcemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ServiceCgroupStats is the memory usage of the cgroup the server itself runs
// in, read from the unified (v2) hierarchy.
type ServiceCgroupStats struct {
	// Available reports whether the cgroup's memory.current could be read.
	// Missing /proc/self/cgroup, a cgroup v1-only host, an unreadable
	// directory, or a container with a hidden cgroup tree all degrade to
	// false with zero fields rather than an error.
	Available bool `json:"available"`

	// Path is the cgroup path from /proc/self/cgroup (e.g.
	// /system.slice/tempest.service).
	Path string `json:"path,omitempty"`

	MemoryCurrentBytes int64 `json:"memoryCurrentBytes"`
	// MemoryMaxBytes is memory.max. A limit of "max" (unlimited) is stored
	// as 0 with MemoryUnlimited true.
	MemoryMaxBytes  int64 `json:"memoryMaxBytes"`
	MemoryUnlimited bool  `json:"memoryUnlimited"`

	// MemoryStat and MemoryEvents are the memory.stat and memory.events
	// counters when those optional files are readable.
	MemoryStat   map[string]int64 `json:"memoryStat,omitempty"`
	MemoryEvents map[string]int64 `json:"memoryEvents,omitempty"`
}

// ReadServiceCgroup reads the server's own cgroup stats. It never fails:
// missing or unreadable files degrade to Available=false or zero fields.
func ReadServiceCgroup() ServiceCgroupStats {
	var st ServiceCgroupStats
	data, err := os.ReadFile(filepath.Join(ProcRoot, "self", "cgroup"))
	if err != nil {
		return st
	}
	var cgroupPath string
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) == 3 && parts[0] == "0" && parts[1] == "" {
			cgroupPath = parts[2]
			break
		}
	}
	if cgroupPath == "" {
		return st
	}
	rel := filepath.Clean(strings.TrimPrefix(cgroupPath, "/"))
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return st
	}
	dir := filepath.Join(CgroupRoot, rel)
	st.Path = cgroupPath

	current, err := readIntFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return ServiceCgroupStats{}
	}
	st.Available = true
	st.MemoryCurrentBytes = current

	if data, err := os.ReadFile(filepath.Join(dir, "memory.max")); err == nil {
		text := strings.TrimSpace(string(data))
		if text == "max" {
			st.MemoryMaxBytes = 0
			st.MemoryUnlimited = true
		} else if n, err := strconv.ParseInt(text, 10, 64); err == nil {
			st.MemoryMaxBytes = n
		}
	}
	if kv, err := readKVFile(filepath.Join(dir, "memory.stat")); err == nil {
		st.MemoryStat = kv
	}
	if kv, err := readKVFile(filepath.Join(dir, "memory.events")); err == nil {
		st.MemoryEvents = kv
	}
	return st
}

func readIntFile(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
}

// readKVFile parses "key value" lines into a map, skipping lines that do not
// contain one integer value.
func readKVFile(path string) (map[string]int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		out[fields[0]] = n
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
