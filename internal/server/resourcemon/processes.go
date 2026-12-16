// Process-level memory breakdown for one grain cgroup (M9-05, option A4 in
// doc/resource-monitoring-options.md).
//
// This reads only the kernel-controlled membership of a grain's cgroup
// (cgroup.procs) and, for each pid it names, /proc/<pid>/comm, cmdline and
// smaps_rollup. It never accepts a pid from a request, never reads /environ,
// and never reads the file paths out of smaps. PSS is summed because PSS
// charges shared pages proportionally, so summing it does not double-count
// the shared libc/Go mappings that RSS would.
package resourcemon

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
)

// maxProcessRows bounds the process table returned for one grain. cgroup.procs
// lists processes (tgids), not individual threads, but a badly behaved grain
// could still fork hundreds of children.
const maxProcessRows = 200

// maxCommandRunes bounds the displayed command line, measured in runes so the
// truncation cannot split a UTF-8 sequence.
const maxCommandRunes = 160

// ProcessUsage is one process inside a grain's cgroup.
type ProcessUsage struct {
	PID          int    `json:"pid"`
	Name         string `json:"name"`
	Command      string `json:"command"`
	PSSBytes     uint64 `json:"pssBytes"`
	RSSBytes     uint64 `json:"rssBytes"`
	PrivateBytes uint64 `json:"privateBytes"`
}

// ProcessBreakdown is the per-process table for one grain. Available is false
// only when the grain's cgroup directory does not exist; a missing
// cgroup.procs or an empty cgroup is Available=true with no rows.
type ProcessBreakdown struct {
	Available     bool           `json:"available"`
	Processes     []ProcessUsage `json:"processes"`
	TotalPSSBytes uint64         `json:"totalPssBytes"`
	TotalRSSBytes uint64         `json:"totalRssBytes"`
}

// ReadGrainProcesses reads the per-process memory breakdown for grainID.
//
// The only pid source is the kernel-controlled cgroup.procs file under the
// validated grain cgroup directory. Missing cgroup returns Available=false
// and a nil error. A process that exits between reading cgroup.procs and
// reading its /proc files is skipped rather than failing the breakdown.
func ReadGrainProcesses(grainID types.GrainID) (ProcessBreakdown, error) {
	dir, err := cgroup.Dir(grainID)
	if err != nil {
		return ProcessBreakdown{}, err
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ProcessBreakdown{Available: false}, nil
		}
		return ProcessBreakdown{}, err
	}

	breakdown := ProcessBreakdown{
		Available: true,
		Processes: []ProcessUsage{},
	}
	data, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return breakdown, nil
		}
		return ProcessBreakdown{}, err
	}
	if len(data) == 0 {
		return breakdown, nil
	}

	for _, line := range strings.Split(string(data), "\n") {
		if len(breakdown.Processes) >= maxProcessRows {
			break
		}
		pid, ok := parseCgroupPID(line)
		if !ok {
			continue
		}
		usage, ok := readProcessUsage(pid)
		if !ok {
			continue
		}
		breakdown.Processes = append(breakdown.Processes, usage)
	}

	sort.Slice(breakdown.Processes, func(i, j int) bool {
		a, b := breakdown.Processes[i], breakdown.Processes[j]
		if a.PSSBytes != b.PSSBytes {
			return a.PSSBytes > b.PSSBytes
		}
		return a.PID < b.PID
	})
	for _, p := range breakdown.Processes {
		breakdown.TotalPSSBytes += p.PSSBytes
		breakdown.TotalRSSBytes += p.RSSBytes
	}
	return breakdown, nil
}

// parseCgroupPID validates one cgroup.procs line. Only a plain positive
// decimal integer without a leading `+` or a leading zero is accepted; this is
// what keeps a hostile or corrupt file from making a path traverse or point at
// pid 0.
func parseCgroupPID(line string) (int, bool) {
	line = strings.TrimSpace(line)
	if line == "" || len(line) > 10 {
		return 0, false
	}
	if len(line) > 1 && line[0] == '0' {
		return 0, false
	}
	for _, r := range line {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(line, 10, 31)
	if err != nil || v == 0 {
		return 0, false
	}
	return int(v), true
}

// readProcessUsage reads one pid's comm, cmdline and smaps_rollup from
// ProcRoot. A missing pid (it exited) or an unreadable smaps_rollup skips the
// row. The returned bool is false when the process should be skipped.
func readProcessUsage(pid int) (ProcessUsage, bool) {
	base := filepath.Join(ProcRoot, strconv.Itoa(pid))

	name := "?"
	if comm, err := os.ReadFile(filepath.Join(base, "comm")); err == nil {
		if trimmed := strings.TrimRight(string(comm), "\r\n"); trimmed != "" {
			name = foldControlChars(trimmed)
		}
	}

	command := name
	if cmdline, err := os.ReadFile(filepath.Join(base, "cmdline")); err == nil && len(cmdline) > 0 {
		if c := formatCmdline(cmdline); c != "" {
			command = c
		}
	}

	smaps, err := os.ReadFile(filepath.Join(base, "smaps_rollup"))
	if err != nil {
		// The process may have exited (ENOENT/ESRCH) or /proc may be
		// restricted; either way the row is skipped, not an error.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) ||
			errors.Is(err, os.ErrPermission) {
			return ProcessUsage{}, false
		}
		return ProcessUsage{}, false
	}

	var pss, rss, private int64
	for _, line := range strings.Split(string(smaps), "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch key {
		case "Pss":
			pss = parseKB(rest)
		case "Rss":
			rss = parseKB(rest)
		case "Private_Clean", "Private_Dirty":
			private += parseKB(rest)
		}
	}

	usage := ProcessUsage{
		PID:          pid,
		Name:         name,
		Command:      command,
		PSSBytes:     nonNegative(pss),
		RSSBytes:     nonNegative(rss),
		PrivateBytes: nonNegative(private),
	}
	return usage, true
}

// formatCmdline turns NUL-separated argv bytes into one folded, bounded
// display string. Control characters become spaces; empty arguments (notably
// the trailing NUL terminator) are dropped; truncation is rune-safe.
func formatCmdline(raw []byte) string {
	parts := strings.Split(string(raw), "\x00")
	args := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		args = append(args, foldControlChars(part))
	}
	command := strings.Join(args, " ")
	return truncateRunes(command, maxCommandRunes)
}

// foldControlChars replaces control characters (including NUL and newlines)
// with spaces so untrusted process text cannot break a table row or inject
// terminal escapes.
func foldControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// truncateRunes shortens s to at most max runes without splitting a UTF-8
// sequence.
func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func nonNegative(v int64) uint64 {
	if v < 0 {
		return 0
	}
	return uint64(v)
}
