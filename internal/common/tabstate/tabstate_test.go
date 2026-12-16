package tabstate

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// grainID returns a valid 22-character base64url grain id whose last byte is n.
func grainID(n byte) string {
	buf := make([]byte, 16)
	for i := range buf {
		buf[i] = byte(i)
	}
	buf[15] = n
	return base64.RawURLEncoding.EncodeToString(buf)
}

func truncateForLog(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

func TestTabStateRoundTrip(t *testing.T) {
	a, b := grainID(1), grainID(2)
	focused := b
	tabs := []Tab{
		{ID: a, Path: "note/1"},
		{ID: b, Path: "/note/2"},
	}
	encoded := Encode(focused, tabs)
	require.NotEmpty(t, encoded)

	got := Decode(encoded)
	require.Equal(t, Version, got.Version)
	require.Equal(t, focused, got.Focused)
	require.Equal(t, []Tab{
		{ID: a, Path: "note/1"},
		{ID: b, Path: "note/2"}, // leading slash normalised away
	}, got.Tabs)

	// An empty list encodes and decodes as empty, not as an error.
	empty := Decode(Encode("", nil))
	require.Empty(t, empty.Tabs)
	require.Empty(t, empty.Focused)
}

func TestTabStateRejectsInvalid(t *testing.T) {
	good := grainID(1)

	// Malformed stored documents decode to the empty state.
	oversized := `{"v":1,"tabs":[{"id":"` + good + `"}],"pad":"` +
		strings.Repeat("x", MaxBytes) + `"}`
	for _, raw := range []string{
		"",
		"not json",
		"{}",
		`{"v":2,"tabs":[{"id":"` + good + `"}]}`,
		`{"v":1,"tabs":"nope"}`,
		oversized,
	} {
		got := Decode(raw)
		require.Empty(t, got.Tabs, "input %q", truncateForLog(raw))
		require.Empty(t, got.Focused, "input %q", truncateForLog(raw))
	}

	// Invalid entries are dropped; valid ones survive.
	var tabs []Tab
	tabs = append(tabs,
		Tab{ID: "short", Path: "x"},
		Tab{ID: good + "x", Path: "x"},
		Tab{ID: strings.Repeat("!", 22), Path: "x"},
		// base64 decoding ignores newlines, so this decodes to 16 bytes but
		// is not the 22-character shape; the length check must reject it.
		Tab{ID: "\n" + good, Path: "x"},
		Tab{ID: good, Path: strings.Repeat("a", MaxPathLen+1)},
		Tab{ID: grainID(3), Path: "bad\x00path"},
		Tab{ID: grainID(4), Path: "bad\npath"},
	)
	state := Sanitize("not-a-grain", tabs)
	require.Empty(t, state.Tabs)
	require.Empty(t, state.Focused)

	// Paths at the limit and valid ids are kept.
	state = Sanitize(good, []Tab{{ID: good, Path: strings.Repeat("a", MaxPathLen)}})
	require.Len(t, state.Tabs, 1)
	require.Equal(t, good, state.Focused)
}

func TestTabStateDedupes(t *testing.T) {
	a, b := grainID(1), grainID(2)
	state := Sanitize("", []Tab{
		{ID: a, Path: "first"},
		{ID: b, Path: "other"},
		{ID: a, Path: "second"},
	})
	require.Equal(t, []Tab{
		{ID: a, Path: "first"},
		{ID: b, Path: "other"},
	}, state.Tabs)
}

func TestTabStateOversized(t *testing.T) {
	var tabs []Tab
	for n := 0; n < MaxTabs+20; n++ {
		tabs = append(tabs, Tab{ID: grainID(byte(n))})
	}
	state := Sanitize("", tabs)
	require.Len(t, state.Tabs, MaxTabs)
}

func TestTabStateFiltersVisible(t *testing.T) {
	a, b, c := grainID(1), grainID(2), grainID(3)
	full := Sanitize(c, []Tab{
		{ID: a, Path: "a"},
		{ID: b, Path: "b"},
		{ID: c, Path: "c"},
	})

	// Only b and c are still in the keyring: a is dropped, order kept.
	filtered := Filter(full, map[string]bool{b: true, c: true})
	require.Equal(t, []Tab{
		{ID: b, Path: "b"},
		{ID: c, Path: "c"},
	}, filtered.Tabs)
	require.Equal(t, c, filtered.Focused)

	// The focused grain is gone: no focus survives.
	filtered = Filter(full, map[string]bool{a: true, b: true})
	require.Equal(t, []Tab{
		{ID: a, Path: "a"},
		{ID: b, Path: "b"},
	}, filtered.Tabs)
	require.Empty(t, filtered.Focused)

	// Nothing visible: empty state.
	filtered = Filter(full, map[string]bool{})
	require.Empty(t, filtered.Tabs)
	require.Empty(t, filtered.Focused)
}

func TestTabStatePreservesFocus(t *testing.T) {
	a, b := grainID(1), grainID(2)
	saved := Sanitize(b, []Tab{{ID: a}, {ID: b}})

	require.Equal(t, b, ChooseFocus("", saved))
	// A deep link overrides the saved focus.
	require.Equal(t, a, ChooseFocus(a, saved))
	// No saved focus among the restored tabs: nothing to focus.
	require.Equal(t, "", ChooseFocus("", State{Version: Version, Tabs: []Tab{{ID: a}}}))
}

func TestTabStateSaveRule(t *testing.T) {
	require.False(t, ShouldSave(0))
	require.False(t, ShouldSave(1))
	require.True(t, ShouldSave(2))
}
