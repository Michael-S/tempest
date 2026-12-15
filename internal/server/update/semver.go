package update

import (
	"fmt"
	"strconv"
	"strings"
)

// Version is a parsed semantic version: MAJOR.MINOR.PATCH with an optional
// dot-separated pre-release (and build metadata, which is parsed and dropped:
// semver precedence ignores it).
//
// Only the subset of semver the release manifest and `tempest version` need
// is implemented; there is no dependency on an external semver library.
type Version struct {
	Major, Minor, Patch int
	Pre                 []string
}

// ParseVersion parses "1.2.3", "1.2.3-rc.1", "1.2.3+build" or "v1.2.3". All
// three numeric components are required; "1.2" and "" are errors. A leading
// "v" is accepted because Go module versions and release tags carry one.
func ParseVersion(s string) (Version, error) {
	var v Version
	orig := s
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		// Build metadata is ignored for precedence.
		if i == len(s)-1 {
			return v, fmt.Errorf("invalid version %q: empty build metadata", orig)
		}
		s = s[:i]
	}
	core := s
	if i := strings.IndexByte(s, '-'); i >= 0 {
		core = s[:i]
		pre := s[i+1:]
		if pre == "" {
			return v, fmt.Errorf("invalid version %q: empty pre-release", orig)
		}
		v.Pre = strings.Split(pre, ".")
		for _, id := range v.Pre {
			if id == "" || !isIdentifier(id) {
				return v, fmt.Errorf("invalid version %q: bad pre-release identifier %q", orig, id)
			}
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("invalid version %q: want MAJOR.MINOR.PATCH", orig)
	}
	nums := make([]int, 3)
	for i, p := range parts {
		if p == "" || !isDigits(p) {
			return v, fmt.Errorf("invalid version %q: %q is not a number", orig, p)
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, fmt.Errorf("invalid version %q: %w", orig, err)
		}
		nums[i] = n
	}
	v.Major, v.Minor, v.Patch = nums[0], nums[1], nums[2]
	return v, nil
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// isIdentifier accepts a semver pre-release identifier: ASCII alphanumerics and
// hyphens. Leading zeros in numeric identifiers are tolerated.
func isIdentifier(s string) bool {
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r == '-':
		default:
			return false
		}
	}
	return true
}

// Compare returns -1, 0 or 1 as a < b, a == b or a > b, following semver
// precedence: a pre-release sorts before its release ("1.2.3-rc.1" < "1.2.3")
// and identifiers compare numerically when both are numeric, numerically vs
// lexically otherwise.
func Compare(a, b Version) int {
	for _, pair := range [][2]int{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}
			return 1
		}
	}
	return comparePre(a.Pre, b.Pre)
}

func comparePre(a, b []string) int {
	switch {
	case len(a) == 0 && len(b) == 0:
		return 0
	case len(a) == 0:
		// A release outranks any pre-release.
		return 1
	case len(b) == 0:
		return -1
	}
	for i := 0; i < len(a) && i < len(b); i++ {
		an, aErr := strconv.Atoi(a[i])
		bn, bErr := strconv.Atoi(b[i])
		aNum, bNum := aErr == nil, bErr == nil
		switch {
		case aNum && bNum:
			if an != bn {
				if an < bn {
					return -1
				}
				return 1
			}
		case aNum != bNum:
			// Numeric identifiers always have lower precedence than
			// alphanumeric ones.
			if aNum {
				return -1
			}
			return 1
		default:
			if a[i] != b[i] {
				if a[i] < b[i] {
					return -1
				}
				return 1
			}
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}
