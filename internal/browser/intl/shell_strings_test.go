package intl

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoHardcodedStringsInShell is the AST gate for M7-03a: every string
// literal in internal/browser/main must be either a translation catalog key,
// empty, or explicitly allowlisted as non-UI markup/protocol text.
func TestNoHardcodedStringsInShell(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..")
	catalogData, err := os.ReadFile(filepath.Join(repoRoot, "internal/browser/intl/locales/en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]json.RawMessage
	if err := json.Unmarshal(catalogData, &catalog); err != nil {
		t.Fatalf("parsing en.json: %v", err)
	}
	allow := loadStringAllowlist(t, filepath.Join(repoRoot, "internal/browser/intl/string-allowlist.txt"))

	dir := filepath.Join(repoRoot, "internal/browser/main")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var offenders []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		// Import paths and struct tags are literal strings but never UI text.
		skip := make(map[*ast.BasicLit]bool)
		ast.Inspect(file, func(node ast.Node) bool {
			switch x := node.(type) {
			case *ast.ImportSpec:
				if x.Path != nil {
					skip[x.Path] = true
				}
			case *ast.Field:
				if x.Tag != nil {
					skip[x.Tag] = true
				}
			}
			return true
		})
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING || skip[lit] {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if value == "" || allow[value] {
				return true
			}
			if _, ok := catalog[value]; ok {
				return true
			}
			pos := fset.Position(lit.Pos())
			offenders = append(offenders, pos.String()+": "+lit.Value)
			return true
		})
	}
	if len(offenders) > 0 {
		t.Fatalf("hardcoded string literals in internal/browser/main "+
			"(use a catalog key or add a non-UI entry to string-allowlist.txt):\n%s",
			strings.Join(offenders, "\n"))
	}
}

// TestIconsHaveAriaLabels is the M7-03b R2 gate: every icon-only button (the
// .close-button controls, whose visible text is hidden by CSS and whose image
// is the hover/close icon) must carry an aria-label so screen readers get an
// accessible name. It walks the shell AST for the attribute maps.
func TestIconsHaveAriaLabels(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..")
	dir := filepath.Join(repoRoot, "internal/browser/main")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var offenders []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			isIconButton := false
			hasAriaLabel := false
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := stringLiteralValue(kv.Key)
				if !ok {
					continue
				}
				if key == "aria-label" {
					hasAriaLabel = true
				}
				if key == "class" {
					if class, ok := stringLiteralValue(kv.Value); ok && strings.Contains(class, "close-button") {
						isIconButton = true
					}
				}
			}
			if isIconButton && !hasAriaLabel {
				offenders = append(offenders, fset.Position(lit.Pos()).String()+": close-button without aria-label")
			}
			return true
		})
	}
	if len(offenders) > 0 {
		t.Fatalf("icon-only buttons must have aria-label (M7-03b R2):\n%s", strings.Join(offenders, "\n"))
	}
}

func stringLiteralValue(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return value, true
}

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
