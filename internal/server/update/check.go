package update

import (
	"fmt"
	"strings"
)

// Report is the outcome of comparing the running version against one verified
// release manifest. It only reports: enforcing minFromVersion and major-version
// jumps on an actual apply is M5-05b.
type Report struct {
	// Current is the running version string as reported by the binary.
	Current string
	// CurrentKnown is false when Current is not a semver (a dev build, for
	// instance); in that case UpToDate is false and no upgrade path is
	// claimed.
	CurrentKnown bool
	// Latest is the manifest's version.
	Latest string
	// UpToDate is true when CurrentKnown and Current >= Latest.
	UpToDate bool
	// RequiresIntermediate is the manifest's minFromVersion when Current is
	// below it: the operator must install the intermediate release first,
	// because database migrations are forward-only (M5-03).
	RequiresIntermediate string
	// MajorJump is true when Latest has a higher major version than Current.
	MajorJump bool
}

// Check compares the running version with the verified manifest m and returns
// a Report. It never inspects or modifies the install directory.
func Check(current string, m Manifest) Report {
	r := Report{Current: current, Latest: m.Version}
	cur, err := ParseVersion(current)
	if err != nil {
		return r
	}
	r.CurrentKnown = true
	latest, err := ParseVersion(m.Version)
	if err != nil {
		// A manifest that got this far was validated by FetchAndVerify; be
		// defensive anyway and report no comparison.
		r.CurrentKnown = false
		return r
	}
	if Compare(cur, latest) >= 0 {
		r.UpToDate = true
		return r
	}
	if m.MinFromVersion != "" {
		if minVer, err := ParseVersion(m.MinFromVersion); err == nil && Compare(cur, minVer) < 0 {
			r.RequiresIntermediate = m.MinFromVersion
		}
	}
	r.MajorJump = latest.Major > cur.Major
	return r
}

// Notices returns the operator-facing lines for the upgrade restrictions in
// M5-05a R5. Each is reported, never enforced, here.
func (r Report) Notices() []string {
	var out []string
	if r.RequiresIntermediate != "" {
		out = append(out, fmt.Sprintf("requires intermediate %s", r.RequiresIntermediate))
	}
	if r.MajorJump {
		out = append(out, "major update needs --allow-major")
	}
	return out
}

// Summary renders the report as the plain-text lines `tempest check-update`
// prints. The first line states the outcome; Notices follow.
func (r Report) Summary() []string {
	var lines []string
	switch {
	case !r.CurrentKnown:
		lines = append(lines, fmt.Sprintf("running version %q is not a release; latest is %s", r.Current, r.Latest))
	case r.UpToDate:
		lines = append(lines, fmt.Sprintf("up to date (%s)", r.Current))
	default:
		lines = append(lines, fmt.Sprintf("update available: %s (running %s)", r.Latest, r.Current))
	}
	for _, n := range r.Notices() {
		lines = append(lines, "note: "+n)
	}
	return lines
}

// String joins Summary's lines with newlines, without a trailing newline.
func (r Report) String() string {
	return strings.Join(r.Summary(), "\n")
}
