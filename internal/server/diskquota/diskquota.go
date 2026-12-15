// Package diskquota measures grain disk usage and decides when a grain is
// over its disk quota (M6-05b). The enforcement itself lives elsewhere: a
// filesystem project quota (assigned by the sandbox launcher's
// --assign-project helper mode) makes the kernel refuse writes with EDQUOT,
// and the server refuses new sessions and non-read app requests while a grain
// is marked over quota.
//
// Nothing here requires privileges: measuring walks the grain's sandbox tree,
// which the server owns, and project-quota availability is read from
// /proc/self/mountinfo. A host without project quotas gets the periodic size
// check (R2) instead of a hard filesystem limit.
package diskquota

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultQuotaBytes is the schema default for DISK_QUOTA_BYTES (R3): 1 GiB.
const DefaultQuotaBytes = "1073741824"

// CheckInterval is how often the size-check ticker measures every grain
// (R2). Measuring a large tree is I/O-heavy, so it runs off the request path;
// this is also the bound by which a running grain can exceed its quota in
// fallback mode (see doc/hardening.md).
const CheckInterval = 5 * time.Minute

// ValidateQuota reports whether s is a valid quota value: a positive byte
// count, or "max" for unlimited.
func ValidateQuota(s string) error {
	s = strings.TrimSpace(s)
	if s == "max" {
		return nil
	}
	if _, err := parsePositive(s); err != nil {
		return fmt.Errorf("DISK_QUOTA_BYTES must be a positive byte count or \"max\": %w", err)
	}
	return nil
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

// ParseQuota converts a validated quota string into a byte limit and whether
// a limit applies at all ("max" means unlimited).
func ParseQuota(s string) (limit uint64, limited bool, err error) {
	s = strings.TrimSpace(s)
	if s == "max" {
		return 0, false, nil
	}
	limit, err = parsePositive(s)
	if err != nil {
		return 0, false, fmt.Errorf("invalid disk quota %q: %w", s, err)
	}
	return limit, true, nil
}

// OverQuota reports whether a grain that has used bytes is over quota.
// "Over quota" means at or above the limit: a kernel hard quota stops writes
// when the limit is reached, so usage sitting exactly at the limit is the
// exhausted state. "max" (unlimited) is never over quota.
func OverQuota(used uint64, quota string) bool {
	limit, limited, err := ParseQuota(quota)
	if err != nil || !limited {
		return false
	}
	return used >= limit
}

// MeasureDir sums the apparent byte size of every regular file under root.
// Symlinks are not followed (the sandbox rejects escaping links too), and
// directory sizes are not counted. A missing root is reported as
// os.ErrNotExist so a grain whose container never started measures as 0.
func MeasureDir(root string) (uint64, error) {
	var total uint64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			total += uint64(info.Size())
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

// mountInfoPath is a variable so tests can point at synthetic mount tables.
var mountInfoPath = "/proc/self/mountinfo"

// ProjectQuotaAvailable reports whether the filesystem holding dir is mounted
// with project quota accounting enabled (ext4's "prjquota" or XFS's "pquota"
// mount option). The server cannot enable it itself: the operator must create
// the filesystem and mount it with the option, as doc/hardening.md describes.
func ProjectQuotaAvailable(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(mountInfoPath)
	if err != nil {
		return false
	}
	return projectQuotaEnabled(string(data), abs)
}

// projectQuotaEnabled parses mountinfo (proc(5)) and reports whether the
// mount that contains path was mounted with a project-quota option. Both the
// per-mount options and the superblock options are checked: ext4 reports
// prjquota in the superblock options, while some setups repeat it on the
// mount. If mounts are nested, the longest matching mountpoint wins.
func projectQuotaEnabled(mountinfo, path string) bool {
	best := ""
	enabled := false
	for _, line := range strings.Split(mountinfo, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 7 {
			continue
		}
		mountpoint := unescapeMountPath(fields[4])
		if !pathWithinMount(path, mountpoint) {
			continue
		}
		if len(mountpoint) <= len(best) {
			continue
		}
		best = mountpoint
		enabled = false
		for _, opt := range append(strings.Split(fields[5], ","), superOptions(fields)...) {
			if opt == "prjquota" || opt == "pquota" {
				enabled = true
			}
		}
	}
	return enabled
}

// superOptions returns the comma-separated options after the "-" separator in
// a mountinfo line (the optional field is fields[6], then "-", fstype,
// source, super options; the super options are the last field).
func superOptions(fields []string) []string {
	for i := 6; i < len(fields); i++ {
		if fields[i] == "-" && i+3 < len(fields) {
			return strings.Split(fields[i+3], ",")
		}
	}
	return nil
}

func pathWithinMount(path, mountpoint string) bool {
	if mountpoint == "/" {
		return strings.HasPrefix(path, "/")
	}
	return path == mountpoint || strings.HasPrefix(path, mountpoint+"/")
}

// unescapeMountPath decodes the octal escapes mountinfo uses for spaces and
// other special characters (e.g. "\040" for a space).
func unescapeMountPath(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
