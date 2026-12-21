package intl

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"zenhack.net/go/tempest/internal/browser/intl/jsscan"
)

const jsStringAllowlistPath = "internal/server/embed/jstest/string-allowlist.txt"

func loadEnglishCatalog(t *testing.T, repoRoot string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "internal/browser/intl/locales/en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]json.RawMessage
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatalf("parsing en.json: %v", err)
	}
	return catalog
}

// jsHardcodedOffenders scans .js files under shellDir and returns a
// "path:line: literal" entry for every single/double-quoted string literal that
// is neither empty, a catalog key, nor allowlisted.
func jsHardcodedOffenders(root, shellDir string, catalog map[string]json.RawMessage, allow map[string]bool) ([]string, error) {
	var offenders []string
	err := filepath.WalkDir(shellDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			return nil
		}
		// #nosec G122 -- scans only .js files under the repository root in a test fixture; no untrusted path is involved.
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = path
		}
		for _, lit := range jsscan.Literals(string(src)) {
			if lit.Value == "" || allow[lit.Value] {
				continue
			}
			if _, ok := catalog[lit.Value]; ok {
				continue
			}
			offenders = append(offenders,
				fmt.Sprintf("%s:%d: %q", filepath.ToSlash(rel), lit.Line, lit.Value))
		}
		return nil
	})
	return offenders, err
}

// TestJSNoHardcodedStrings is the JS counterpart of
// TestJSNoHardcodedStrings: every string literal in
// internal/server/embed/shell must be empty, a catalog key, or listed in
// internal/server/embed/jstest/string-allowlist.txt.
func loadStringAllowlist(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading allowlist: %v", err)
	}
	allow := make(map[string]bool)
	for lineno, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		value, err := strconv.Unquote(line)
		if err != nil {
			t.Fatalf("%s:%d: invalid Go-quoted literal %q: %v", path, lineno+1, line, err)
		}
		allow[value] = true
	}
	return allow
}

func TestJSNoHardcodedStrings(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..")
	catalog := loadEnglishCatalog(t, repoRoot)
	allow := loadStringAllowlist(t, filepath.Join(repoRoot, jsStringAllowlistPath))
	offenders, err := jsHardcodedOffenders(
		repoRoot,
		filepath.Join(repoRoot, "internal/server/embed/shell"),
		catalog,
		allow,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("hardcoded string literals in internal/server/embed/shell "+
			"(use a catalog key or add a non-UI entry to %s):\n%s",
			jsStringAllowlistPath, strings.Join(offenders, "\n"))
	}
}

func TestJSStringGateReadsAllowlistAndNamesOffender(t *testing.T) {
	root := t.TempDir()
	shellDir := filepath.Join(root, "shell")
	if err := os.MkdirAll(shellDir, 0755); err != nil {
		t.Fatal(err)
	}
	src := "el(\"div\", null, \"Visible text\");\nt(\"known.key\");\n"
	if err := os.WriteFile(filepath.Join(shellDir, "a.js"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	catalog := map[string]json.RawMessage{
		"div":       json.RawMessage(`"div"`),
		"known.key": json.RawMessage(`"Known"`),
	}

	offenders, err := jsHardcodedOffenders(root, shellDir, catalog, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) != 1 {
		t.Fatalf("offenders = %v, want exactly the visible text", offenders)
	}
	if !strings.Contains(offenders[0], "shell/a.js") || !strings.Contains(offenders[0], `"Visible text"`) {
		t.Fatalf("offender %q does not name the file and literal", offenders[0])
	}

	// The same literal passes once the allowlist contains it.
	offenders, err = jsHardcodedOffenders(root, shellDir, catalog, map[string]bool{"Visible text": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) != 0 {
		t.Fatalf("allowlisted literal still reported: %v", offenders)
	}
}
