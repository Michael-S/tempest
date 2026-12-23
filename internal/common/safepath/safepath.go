// Package safepath contains path-containment checks for archive extraction.
package safepath

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PathWithin reports whether p is dir itself or below it, after cleaning. An
// invalid or absolute relative path is not considered within dir.
func PathWithin(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// SymlinkError describes why an archive symlink was rejected. Empty
// distinguishes an empty target from a target that escapes the destination.
type SymlinkError struct {
	Empty    bool
	LinkPath string
	Target   string
}

func (e *SymlinkError) Error() string {
	if e.Empty {
		return fmt.Sprintf("symlink %q is empty", e.LinkPath)
	}
	return fmt.Sprintf("symlink %q points at %q", e.LinkPath, e.Target)
}

// CheckSymlinkTarget rejects a symlink whose target is empty, absolute, or
// resolves outside dest. Callers wrap the returned *SymlinkError with their
// own sentinel or HTTP error.
func CheckSymlinkTarget(dest, linkPath, target string) error {
	if target == "" {
		return &SymlinkError{Empty: true, LinkPath: linkPath}
	}
	if filepath.IsAbs(target) {
		return &SymlinkError{LinkPath: linkPath, Target: target}
	}
	resolved := filepath.Join(filepath.Dir(linkPath), target)
	if !PathWithin(dest, resolved) {
		return &SymlinkError{LinkPath: linkPath, Target: target}
	}
	return nil
}
