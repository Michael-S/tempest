package legacy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parseMarkdownTable reads the first markdown table whose header starts with
// headerPrefix, returning the body rows (separator row dropped), each as its
// trimmed cells.
func parseMarkdownTable(t *testing.T, markdown, headerPrefix string) [][]string {
	t.Helper()
	lines := strings.Split(markdown, "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, headerPrefix) {
			start = i
			break
		}
	}
	require.GreaterOrEqual(t, start, 0, "missing table with header %q", headerPrefix)
	var rows [][]string
	for _, line := range lines[start+1:] {
		if !strings.HasPrefix(line, "|") {
			break
		}
		if strings.Trim(strings.TrimSpace(line), "|-: ") == "" {
			continue // separator row
		}
		cells := strings.Split(strings.TrimSpace(line), "|")
		// Leading and trailing pipes produce empty first/last fields.
		require.GreaterOrEqual(t, len(cells), 4, "malformed table row %q", line)
		require.Equal(t, "", strings.TrimSpace(cells[0]))
		require.Equal(t, "", strings.TrimSpace(cells[len(cells)-1]))
		trimmed := make([]string, 0, len(cells)-2)
		for _, c := range cells[1 : len(cells)-1] {
			trimmed = append(trimmed, strings.TrimSpace(c))
		}
		rows = append(rows, trimmed)
	}
	require.NotEmpty(t, rows, "table %q has no rows", headerPrefix)
	return rows
}

// TestMigrateDocMatchesParityTable is the M7-05b R4 release gate:
// doc/migrate-from-sandstorm.md must carry the parity table's rows from
// M7-05a exactly (same labels, same order, no extra or missing rows), and a
// row that is not fully imported (status outside "done...") must state a
// user-facing consequence sentence.
func TestMigrateDocMatchesParityTable(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	parityMD, err := os.ReadFile(filepath.Join(root, "doc", "plan-steps",
		"M7-05a-import-fixtures-and-mappings.md"))
	require.NoError(t, err)
	docMD, err := os.ReadFile(filepath.Join(root, "doc", "migrate-from-sandstorm.md"))
	require.NoError(t, err)

	parityRows := parseMarkdownTable(t, string(parityMD), "| Sandstorm data | Tempest target |")
	docRows := parseMarkdownTable(t, string(docMD), "| Sandstorm data | Tempest result |")

	require.Equal(t, len(parityRows), len(docRows),
		"migrate-from-sandstorm.md must have one row per parity-table row")

	for i, pr := range parityRows {
		require.GreaterOrEqual(t, len(pr), 3, "parity row %d has too few columns", i)
		dr := docRows[i]
		require.GreaterOrEqual(t, len(dr), 3, "doc row %d has too few columns", i)

		label, status := pr[0], pr[2]
		assert.Equal(t, label, dr[0],
			"doc row %d label differs from the parity table (row for %q)", i+1, label)
		assert.NotEmpty(t, dr[1], "doc row %q has no Tempest result", label)

		if !strings.HasPrefix(status, "done") {
			consequence := dr[2]
			assert.NotEqual(t, "—", consequence,
				"row %q is not fully imported (%s) and must state a consequence", label, status)
			assert.GreaterOrEqual(t, len(consequence), 20,
				"row %q consequence is not a sentence: %q", label, consequence)
			assert.True(t, strings.HasSuffix(consequence, "."),
				"row %q consequence must be a sentence ending in a period: %q", label, consequence)
		}
	}

	// The doc must not invent gaps that are not in the parity table: no row
	// beyond the parity table and every "not imported"/gap wording stays
	// inside the labelled rows.
	allLabels := make(map[string]bool)
	for _, pr := range parityRows {
		allLabels[pr[0]] = true
	}
	for _, dr := range docRows {
		assert.True(t, allLabels[dr[0]], "doc row %q is not in the parity table", dr[0])
	}
}
