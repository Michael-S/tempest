// Package cgroup reads and manages the cgroup v2 subtree Tempest creates for
// each grain (M6-05a). The sandbox launcher (c/sandbox-launcher.c) creates and
// populates /sys/fs/cgroup/tempest/<grainID> before exec'ing the grain agent;
// this package supplies the limit formats and defaults, reads the live usage
// for the shell, reads memory.events on exit, and removes the directory after
// the container has exited.
//
// Everything here degrades gracefully when cgroup v2 is unavailable: ReadUsage
// reports Available=false for a missing directory and Remove treats it as a
// no-op, so a host without cgroup v2 runs without limits (R6) instead of
// failing.
package cgroup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
)

const defaultBasePath = "/sys/fs/cgroup/tempest"

// BasePath is the parent of the per-grain cgroups. It is a variable rather
// than a constant so tests can point it at a temporary directory; production
// code never changes it. It must match CGROUP_BASE in c/sandbox-launcher.c.
var BasePath = defaultBasePath

// Schema defaults for the three cgroup limits (R1). They mirror the
// settings.capnp defaults for MEMORY_MAX, CPU_MAX and PIDS_MAX.
const (
	DefaultMemoryMax = "2147483648" // 2 GiB
	DefaultCPUMax    = "50000 100000"
	DefaultPidsMax   = "512"
)

// Limits are the effective cgroup limits for one grain, in the text formats
// the kernel's cgroup files accept.
type Limits struct {
	MemoryMax string // bytes, or "max"
	CPUMax    string // "<quota> <period>", or "max"
	PidsMax   string // count, or "max"
}

// DefaultLimits returns the server-wide defaults.
func DefaultLimits() Limits {
	return Limits{
		MemoryMax: DefaultMemoryMax,
		CPUMax:    DefaultCPUMax,
		PidsMax:   DefaultPidsMax,
	}
}

// ValidateMemoryMax reports whether s is a valid memory.max value: a positive
// byte count or "max".
func ValidateMemoryMax(s string) error {
	s = strings.TrimSpace(s)
	if s == "max" {
		return nil
	}
	if _, err := parsePositive(s); err != nil {
		return fmt.Errorf("MEMORY_MAX must be a positive byte count or \"max\": %w", err)
	}
	return nil
}

// ValidatePidsMax reports whether s is a valid pids.max value: a positive
// integer or "max".
func ValidatePidsMax(s string) error {
	s = strings.TrimSpace(s)
	if s == "max" {
		return nil
	}
	if _, err := parsePositive(s); err != nil {
		return fmt.Errorf("PIDS_MAX must be a positive integer or \"max\": %w", err)
	}
	return nil
}

// ValidateCPUMax reports whether s is a valid cpu.max value: "max", or
// "<quota> <period>" where quota is a positive integer (or "max") and period
// is a positive integer.
func ValidateCPUMax(s string) error {
	_, _, err := parseCPUMax(s)
	return err
}

// NormalizeLimits trims and canonicalises the three limit strings, returning
// an error naming the offending setting when one is malformed.
func NormalizeLimits(mem, cpu, pids string) (Limits, error) {
	if err := ValidateMemoryMax(mem); err != nil {
		return Limits{}, err
	}
	if err := ValidateCPUMax(cpu); err != nil {
		return Limits{}, err
	}
	if err := ValidatePidsMax(pids); err != nil {
		return Limits{}, err
	}
	quota, period, _ := parseCPUMax(cpu)
	cpuNorm := "max"
	if quota != 0 {
		cpuNorm = strconv.FormatUint(quota, 10) + " " + strconv.FormatUint(period, 10)
	} else if period != 0 {
		cpuNorm = "max " + strconv.FormatUint(period, 10)
	}
	return Limits{
		MemoryMax: strings.TrimSpace(mem),
		CPUMax:    cpuNorm,
		PidsMax:   strings.TrimSpace(pids),
	}, nil
}

func parsePositive(s string) (uint64, error) {
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if v == 0 {
		return 0, errors.New("must be greater than zero")
	}
	return v, nil
}

// LimitNumbers converts a valid Limits value into the numeric form the shell
// displays. Zero means unlimited for memoryMax, cpuQuota and pidsMax; 0 for
// cpuPeriod when cpuMax is "max".
func LimitNumbers(lim Limits) (memoryMax, cpuQuota, cpuPeriod, pidsMax uint64) {
	if lim.MemoryMax != "max" {
		memoryMax, _ = strconv.ParseUint(strings.TrimSpace(lim.MemoryMax), 10, 64)
	}
	if lim.PidsMax != "max" {
		pidsMax, _ = strconv.ParseUint(strings.TrimSpace(lim.PidsMax), 10, 64)
	}
	cpuQuota, cpuPeriod, _ = parseCPUMax(lim.CPUMax)
	return
}

// parseCPUMax returns quota (0 for "max") and period (0 when the whole value
// is "max").
func parseCPUMax(s string) (quota, period uint64, err error) {
	fields := strings.Fields(s)
	switch len(fields) {
	case 1:
		if fields[0] == "max" {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("CPU_MAX must be \"max\" or \"<quota> <period>\": got %q", s)
	case 2:
		if fields[0] == "max" {
			quota = 0
		} else {
			quota, err = parsePositive(fields[0])
			if err != nil {
				return 0, 0, fmt.Errorf("CPU_MAX quota: %w", err)
			}
		}
		period, err = parsePositive(fields[1])
		if err != nil {
			return 0, 0, fmt.Errorf("CPU_MAX period: %w", err)
		}
		return quota, period, nil
	default:
		return 0, 0, fmt.Errorf("CPU_MAX must be \"max\" or \"<quota> <period>\": got %q", s)
	}
}

// ValidGrainID reports whether id is a grain id that is safe to use as a
// cgroup directory name (the same 22-character base64url form the launcher
// requires).
func ValidGrainID(id types.GrainID) bool {
	if len(id) != 22 {
		return false
	}
	for _, r := range string(id) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// ErrInvalidGrainID is returned for an id that is not a 22-character base64url
// string; it is never interpolated into a filesystem path.
var ErrInvalidGrainID = errors.New("invalid grain id for cgroup path")

// Dir returns the cgroup directory for grainID.
func Dir(grainID types.GrainID) (string, error) {
	if !ValidGrainID(grainID) {
		return "", fmt.Errorf("%w: %q", ErrInvalidGrainID, string(grainID))
	}
	return filepath.Join(BasePath, string(grainID)), nil
}

// Usage is the snapshot the shell shows for one grain (R5).
type Usage struct {
	// Available is false when the grain's cgroup does not exist (cgroup v2
	// unavailable, or the container is not running).
	Available bool

	MemoryCurrent uint64
	MemoryMax     uint64 // 0 means unlimited ("max")
	CPUUsageUsec  uint64 // total CPU time from cpu.stat
	CPUMaxQuota   uint64 // 0 means unlimited ("max")
	CPUMaxPeriod  uint64
	PidsCurrent   uint64
	PidsMax       uint64 // 0 means unlimited ("max")

	// Memory detail fields (M9-02). Each comes from an optional kernel file,
	// so zero means either "not used" or "the kernel does not expose it".
	MemoryPeak uint64 // memory.peak high-water mark, when exposed

	MemoryAnon   uint64 // memory.stat anon
	MemoryFile   uint64 // memory.stat file
	MemoryKernel uint64 // memory.stat kernel
	MemorySlab   uint64 // memory.stat slab
	MemorySock   uint64 // memory.stat sock
	MemoryShmem  uint64 // memory.stat shmem

	MemoryEventsHigh    uint64 // memory.events high
	MemoryEventsMax     uint64 // memory.events max
	MemoryEventsOOM     uint64 // memory.events oom
	MemoryEventsOOMKill uint64 // memory.events oom_kill

	// MemoryEventsOOMGroupKill is memory.events oom_group_kill. It has no
	// capnp field; M9-03's exit path uses it.
	MemoryEventsOOMGroupKill uint64

	// SampledAt is when ReadUsage observed the counters. Zero when
	// Available is false.
	SampledAt time.Time
}

// ReadUsage reads the live cgroup counters and limits of grainID. A missing
// cgroup directory is reported as Usage{} with Available=false and a nil
// error: that is the graceful "no cgroup v2" case.
func ReadUsage(grainID types.GrainID) (Usage, error) {
	dir, err := Dir(grainID)
	if err != nil {
		return Usage{}, err
	}
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return Usage{}, nil
		}
		return Usage{}, err
	}
	var u Usage
	u.Available = true
	if u.MemoryCurrent, err = readValue(filepath.Join(dir, "memory.current")); err != nil {
		return Usage{}, err
	}
	if u.MemoryMax, err = readValue(filepath.Join(dir, "memory.max")); err != nil {
		return Usage{}, err
	}
	if u.PidsCurrent, err = readValue(filepath.Join(dir, "pids.current")); err != nil {
		return Usage{}, err
	}
	if u.PidsMax, err = readValue(filepath.Join(dir, "pids.max")); err != nil {
		return Usage{}, err
	}
	cpuMax, err := os.ReadFile(filepath.Join(dir, "cpu.max"))
	if err != nil {
		return Usage{}, err
	}
	fields := strings.Fields(string(cpuMax))
	if len(fields) != 2 {
		return Usage{}, fmt.Errorf("cgroup %s: malformed cpu.max %q", dir, string(cpuMax))
	}
	if fields[0] != "max" {
		u.CPUMaxQuota, err = parsePositive(fields[0])
		if err != nil {
			return Usage{}, fmt.Errorf("cgroup %s cpu.max quota: %w", dir, err)
		}
	}
	if u.CPUMaxPeriod, err = parsePositive(fields[1]); err != nil {
		return Usage{}, fmt.Errorf("cgroup %s cpu.max period: %w", dir, err)
	}
	stat, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return Usage{}, err
	}
	u.CPUUsageUsec, err = parseCPUStat(string(stat))
	if err != nil {
		return Usage{}, fmt.Errorf("cgroup %s cpu.stat: %w", dir, err)
	}
	if u.MemoryPeak, err = readOptionalValue(filepath.Join(dir, "memory.peak")); err != nil {
		return Usage{}, err
	}
	if memStat, ok, err := readOptionalFile(filepath.Join(dir, "memory.stat")); err != nil {
		return Usage{}, err
	} else if ok {
		vals := parseKeyedUint64(memStat)
		u.MemoryAnon = vals["anon"]
		u.MemoryFile = vals["file"]
		u.MemoryKernel = vals["kernel"]
		u.MemorySlab = vals["slab"]
		u.MemorySock = vals["sock"]
		u.MemoryShmem = vals["shmem"]
	}
	if memEvents, ok, err := readOptionalFile(filepath.Join(dir, "memory.events")); err != nil {
		return Usage{}, err
	} else if ok {
		vals := parseKeyedUint64(memEvents)
		u.MemoryEventsHigh = vals["high"]
		u.MemoryEventsMax = vals["max"]
		u.MemoryEventsOOM = vals["oom"]
		u.MemoryEventsOOMKill = vals["oom_kill"]
		u.MemoryEventsOOMGroupKill = vals["oom_group_kill"]
	}
	u.SampledAt = time.Now()
	return u, nil
}

// readOptionalFile reads an optional cgroup file. A missing file is reported
// as ok=false with a nil error; other read errors are returned.
func readOptionalFile(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}

// readOptionalValue reads a single-value optional cgroup file; a missing file
// maps to 0. "max" also maps to 0, as readValue does.
func readOptionalValue(path string) (uint64, error) {
	data, ok, err := readOptionalFile(path)
	if err != nil || !ok {
		return 0, err
	}
	s := strings.TrimSpace(string(data))
	if s == "max" {
		return 0, nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: malformed value %q", path, s)
	}
	return v, nil
}

// parseKeyedUint64 parses newline-separated "key value" pairs such as
// memory.stat and memory.events. Malformed lines and non-numeric values are
// skipped rather than failing the snapshot. Unknown keys are preserved; the
// caller picks the ones it needs.
func parseKeyedUint64(data []byte) map[string]uint64 {
	ret := make(map[string]uint64)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		ret[fields[0]] = v
	}
	return ret
}

// readValue reads a single-value cgroup file; "max" maps to 0 (unlimited).
func readValue(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(data))
	if s == "max" {
		return 0, nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: malformed value %q", path, s)
	}
	return v, nil
}

func parseCPUStat(stat string) (uint64, error) {
	for _, line := range strings.Split(stat, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "usage_usec" {
			return strconv.ParseUint(fields[1], 10, 64)
		}
	}
	return 0, errors.New("usage_usec not found")
}

// ReadOOMEvents reads memory.events for grainID. A missing cgroup is reported
// as a nil map and nil error. The keys are the kernel's (e.g. "oom_kill").
func ReadOOMEvents(grainID types.GrainID) (map[string]uint64, error) {
	dir, err := Dir(grainID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "memory.events"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	ret := make(map[string]uint64)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cgroup %s memory.events: %w", dir, err)
		}
		ret[fields[0]] = v
	}
	return ret, nil
}

// Remove deletes the grain's cgroup directory after its processes have
// exited (R2). The kernel refuses to remove a cgroup with live processes, so
// it retries briefly for the last task to finish reaping; a missing directory
// is not an error.
func Remove(grainID types.GrainID) error {
	dir, err := Dir(grainID)
	if err != nil {
		return err
	}
	for i := 0; i < 20; i++ {
		err := os.Remove(dir)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		if i == 19 {
			// On real cgroupfs rmdir succeeds once no process remains even
			// though the virtual control files are still listed. A test
			// BasePath is an ordinary directory where those files block the
			// rmdir, so only for a test substitution fall back to RemoveAll.
			if BasePath != defaultBasePath {
				return os.RemoveAll(dir)
			}
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil
}
