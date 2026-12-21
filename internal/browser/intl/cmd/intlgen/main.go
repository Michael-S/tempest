// Command intlgen extracts translation keys from the shell and the
// server-rendered templates and keeps internal/browser/intl/locales/en.json in
// canonical form.
//
// Usage:
//
//	go generate ./internal/browser/intl/...      # normalize/add missing keys
//	go run ./internal/browser/intl/cmd/intlgen -root . -check
//
// In -check mode it fails when a key is used in code or a template but absent
// from en.json, when an en.json key is no longer used, or when en.json is not
// in the canonical sorted format.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"zenhack.net/go/tempest/internal/browser/intl/jsscan"
)

const catalogPath = "internal/browser/intl/locales/en.json"

// scanDirs are the packages whose string usage feeds the catalog.
var scanDirs = []string{
	"internal/browser/main",
	"internal/server/main",
}

// scanJSDirs hold the JavaScript shell sources; extractKeys walks their .js
// files recursively and collects t("key") calls (M12-20). The Go shell scan
// above stays until M12-22 removes internal/browser/main.
var scanJSDirs = []string{
	"internal/server/embed/shell",
}

// templateDirs hold extracted server HTML templates. They contain no .go files,
// so the package walk above skips them; extractKeys reads them in a dedicated
// pass.
var templateDirs = []string{
	"internal/server/main/templates",
}

var templateTKey = regexp.MustCompile(`\{\{-?\s*T\s+"([^"]+)"`)

func main() {
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "fail on missing, unused or unnormalized keys instead of writing")
	flag.Parse()
	os.Exit(run(*root, *check, os.Stdout, os.Stderr))
}

func run(root string, check bool, stdout, stderr io.Writer) int {
	used, err := extractKeys(root)
	if err != nil {
		fmt.Fprintln(stderr, "intlgen:", err)
		return 2
	}
	path := filepath.Join(root, catalogPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(stderr, "intlgen:", err)
		return 2
	}
	var catalog map[string]json.RawMessage
	if err := json.Unmarshal(raw, &catalog); err != nil {
		fmt.Fprintf(stderr, "intlgen: %s: %v\n", catalogPath, err)
		return 2
	}
	if catalog == nil {
		catalog = map[string]json.RawMessage{}
	}

	var missing, unused []string
	for key := range used {
		if _, ok := catalog[key]; !ok {
			missing = append(missing, key)
		}
	}
	for key := range catalog {
		if !used[key] {
			unused = append(unused, key)
		}
	}
	sort.Strings(missing)
	sort.Strings(unused)

	if check {
		failed := false
		for _, key := range missing {
			fmt.Fprintln(stderr, "intlgen: missing key:", key)
			failed = true
		}
		for _, key := range unused {
			fmt.Fprintln(stderr, "intlgen: unused key:", key)
			failed = true
		}
		if failed {
			return 1
		}
	}

	for _, key := range missing {
		catalog[key] = json.RawMessage(`""`)
	}
	normalized, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "intlgen:", err)
		return 2
	}
	normalized = append(normalized, '\n')

	if check {
		if !bytes.Equal(raw, normalized) {
			fmt.Fprintln(stderr, "intlgen: en.json is not normalized; run go generate")
			return 1
		}
		return 0
	}
	if !bytes.Equal(raw, normalized) {
		if err := os.WriteFile(path, normalized, 0644); err != nil {
			fmt.Fprintln(stderr, "intlgen:", err)
			return 2
		}
		fmt.Fprintf(stdout, "intlgen: updated %s (%d added)\n", catalogPath, len(missing))
	}
	return 0
}

// extractKeys returns every translation key used in the scanned packages.
func extractKeys(root string) (map[string]bool, error) {
	used := make(map[string]bool)
	for _, rel := range scanDirs {
		dir := filepath.Join(root, rel)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			if err := extractFile(filepath.Join(dir, name), used); err != nil {
				return nil, err
			}
		}
	}
	for _, rel := range scanJSDirs {
		dir := filepath.Join(root, rel)
		if _, err := os.Stat(dir); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "jstest" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".js") {
				return nil
			}
			// #nosec G122 -- scans only .js files under the repository root passed by the caller; this is a source-tree linter, not a service handling untrusted paths.
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, key := range jsscan.TKeys(string(src)) {
				used[key] = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for _, rel := range templateDirs {
		dir := filepath.Join(root, rel)
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".html") {
				continue
			}
			src, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return nil, err
			}
			for _, match := range templateTKey.FindAllSubmatch(src, -1) {
				used[string(match[1])] = true
			}
		}
	}
	return used, nil
}

func extractFile(path string, used map[string]bool) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return err
	}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		keyIndex := -1
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			// The shell's text-node helper: t(l10n, "key", args...).
			if fun.Name == "t" && len(call.Args) >= 2 {
				keyIndex = 1
			}
		case *ast.SelectorExpr:
			if fun.Sel.Name == "T" {
				keyIndex = 0
				// intl.T(l10n, "key", ...) if a package-level wrapper is
				// ever introduced.
				if id, ok := fun.X.(*ast.Ident); ok && id.Name == "intl" {
					keyIndex = 1
				}
			}
		}
		if keyIndex >= 0 && keyIndex < len(call.Args) {
			if key, ok := stringLiteral(call.Args[keyIndex]); ok {
				used[key] = true
			}
		}
		return true
	})
	for _, match := range templateTKey.FindAllSubmatch(src, -1) {
		used[string(match[1])] = true
	}
	return nil
}

func stringLiteral(expr ast.Expr) (string, bool) {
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
