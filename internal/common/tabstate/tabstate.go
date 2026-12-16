// Package tabstate implements the shell's persisted open-grain tab list
// (M8-03). It is host-buildable so the encoding, validation and filtering
// rules can be unit-tested without a browser; the wasm shell only moves
// values between this package and localStorage.
package tabstate

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

const (
	// StorageKey is the localStorage key the shell uses. It is namespaced so
	// the list cannot collide with other apps on the origin.
	StorageKey = "tempest-open-grains"

	// Version is the schema version written into the stored JSON. A blob
	// with any other version is ignored: an older (or newer) shell may have
	// written a different shape.
	Version = 1

	// MaxTabs caps how many entries are kept.
	MaxTabs = 100

	// MaxPathLen caps the in-grain path of one tab. The path is part of the
	// iframe URL; anything longer is treated as malformed.
	MaxPathLen = 2048

	// MaxBytes caps the stored JSON document before parsing, so a corrupt
	// or hostile value cannot make startup parse an unbounded string.
	MaxBytes = 256 * 1024
)

// Tab is one saved open grain.
type Tab struct {
	ID   string `json:"id"`
	Path string `json:"path,omitempty"`
}

// State is the stored document: the open tabs in saved order plus the
// focused grain id (empty when no tab was focused).
type State struct {
	Version int    `json:"v"`
	Focused string `json:"focused,omitempty"`
	Tabs    []Tab  `json:"tabs"`
}

// ValidGrainID reports whether id has the 22-character unpadded base64url
// shape types.GrainID uses (16 bytes). Stored data is user-modifiable, so
// every id read back is checked before it is used as a map key or URL
// component.
func ValidGrainID(id string) bool {
	if len(id) != 22 {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(b) == 16
}

// normalizePath trims leading slashes (the shell stores paths without them)
// and rejects control characters and paths that are too long.
func normalizePath(path string) (string, bool) {
	path = strings.TrimLeft(path, "/")
	if len(path) > MaxPathLen {
		return "", false
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x20 || path[i] == 0x7f {
			return "", false
		}
	}
	return path, true
}

// Sanitize returns a bounded, deduplicated copy of tabs in their original
// order, with invalid entries (bad id, bad path) dropped. When the same id
// appears twice the first valid entry wins. focused is kept only when it
// names a surviving tab.
func Sanitize(focused string, tabs []Tab) State {
	out := State{Version: Version, Tabs: make([]Tab, 0, len(tabs))}
	seen := make(map[string]bool, len(tabs))
	for _, tab := range tabs {
		if len(out.Tabs) >= MaxTabs {
			break
		}
		if !ValidGrainID(tab.ID) || seen[tab.ID] {
			continue
		}
		path, ok := normalizePath(tab.Path)
		if !ok {
			continue
		}
		seen[tab.ID] = true
		out.Tabs = append(out.Tabs, Tab{ID: tab.ID, Path: path})
	}
	if seen[focused] {
		out.Focused = focused
	}
	return out
}

// Encode serialises focused and tabs (sanitised) into the stored JSON form.
// The zero value of the returned string means encoding failed, which cannot
// happen for these plain string fields.
func Encode(focused string, tabs []Tab) string {
	s := Sanitize(focused, tabs)
	data, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(data)
}

// Decode parses a stored blob. Any malformed, wrong-version, wrong-shape or
// oversize input yields the zero State (no tabs, no focus), so corrupt
// storage never breaks startup.
func Decode(data string) State {
	if len(data) == 0 || len(data) > MaxBytes {
		return State{}
	}
	var raw State
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return State{}
	}
	if raw.Version != Version {
		return State{}
	}
	return Sanitize(raw.Focused, raw.Tabs)
}

// Filter keeps only tabs whose id is in visible, preserving saved order. The
// focused id is dropped unless that tab survived.
func Filter(s State, visible map[string]bool) State {
	out := State{Version: Version, Tabs: make([]Tab, 0, len(s.Tabs))}
	for _, tab := range s.Tabs {
		if visible[tab.ID] {
			out.Tabs = append(out.Tabs, tab)
		}
	}
	if s.Focused != "" && visible[s.Focused] {
		for _, tab := range out.Tabs {
			if tab.ID == s.Focused {
				out.Focused = s.Focused
				break
			}
		}
	}
	return out
}

// ChooseFocus returns the grain to focus after a restore. A non-empty
// deepLink (the grain named by the URL hash) wins, so an explicit link is
// never overridden; otherwise the saved focused grain is used when it is one
// of the restored tabs.
func ChooseFocus(deepLink string, s State) string {
	if deepLink != "" {
		return deepLink
	}
	for _, tab := range s.Tabs {
		if tab.ID == s.Focused {
			return s.Focused
		}
	}
	return ""
}

// ShouldSave reports whether the open-tab set should be persisted: only when
// more than one grain is open, matching Sandstorm's preference that a single
// open grain does not reopen a tab list.
func ShouldSave(openCount int) bool {
	return openCount > 1
}
