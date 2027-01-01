package database

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// sqliteDriverImport is the cgo SQLite driver registration. Only the
// database package itself may import it (database.go).
const sqliteDriverImport = "github.com/mattn/go-sqlite3"

// sqliteDialectTokens are the SQLite-only SQL/DSN markers that must not appear
// in Go string literals outside internal/server/database. The match is
// case-insensitive because SQL keywords are.
var sqliteDialectTokens = []string{
	"PRAGMA ",
	"VACUUM INTO",
	"AUTOINCREMENT",
	"INSERT OR ",
	"_journal_mode",
	"_txlock",
	"_busy_timeout",
	"sqlite_master",
}

// sqliteTokenAllowlist maps a repo-relative Go file to individual string
// literals that legitimately contain a dialect token for a non-SQL reason.
// Keep this minimal and explain every entry; comments and doc prose are not
// scanned because the gate inspects parsed string literals only.
var sqliteTokenAllowlist = map[string]map[string]string{
	// The generated C header starts with the C preprocessor directive
	// "#pragma once", which matches "PRAGMA " case-insensitively; it is not
	// SQL. Non-SQL filename literals such as "sandstorm.sqlite3" do not match
	// any token in the list above and need no entry.
	"internal/make/make.go": {
		"#pragma once\n#define PREFIX %q\n#define LOCALSTATEDIR %q\n": "C header template containing #pragma once, not SQLite PRAGMA",
	},
}

func findSQLiteDialectToken(literal string) (string, bool) {
	lower := strings.ToLower(literal)
	for _, tok := range sqliteDialectTokens {
		if strings.Contains(lower, strings.ToLower(tok)) {
			return tok, true
		}
	}
	return "", false
}

func isSQLiteTokenAllowlisted(relPath, literal string) bool {
	literals, ok := sqliteTokenAllowlist[filepath.ToSlash(relPath)]
	if !ok {
		return false
	}
	_, ok = literals[literal]
	return ok
}

// repoRoot walks up from the package directory to the directory holding go.mod,
// so the scan works no matter where go test runs the package from.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not find go.mod above %s", dir)
		}
		dir = parent
	}
}

func isDatabasePackagePath(relPath string) bool {
	relPath = filepath.ToSlash(relPath)
	return relPath == "internal/server/database" ||
		strings.HasPrefix(relPath, "internal/server/database/")
}

type goFileSource struct {
	relPath  string
	imports  []string
	literals []string
}

// parseGoFileSource extracts import paths and unquoted string literals from a
// Go source file. Comments are ignored, so doc references to SQLite syntax do
// not trip the token gate.
func parseGoFileSource(path string) (imports []string, literals []string, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, nil, err
		}
		imports = append(imports, p)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		literals = append(literals, v)
		return true
	})
	return imports, literals, nil
}

// scanRepoSources parses every non-test .go file in the repository, skipping
// the VCS/build/vendor/testdata directories and generated capnp files.
func scanRepoSources(t *testing.T) []goFileSource {
	t.Helper()
	root := repoRoot(t)
	var files []goFileSource
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			switch d.Name() {
			case ".git", "_build", "vendor", "node_modules", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") ||
			strings.HasSuffix(name, "_test.go") ||
			strings.HasSuffix(name, ".capnp.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		imports, literals, err := parseGoFileSource(path)
		if err != nil {
			return err
		}
		files = append(files, goFileSource{
			relPath:  filepath.ToSlash(rel),
			imports:  imports,
			literals: literals,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walking repository: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("scan found no Go files under %s", root)
	}
	return files
}

// TestSQLiteDriverImportedOnlyByDatabasePackage keeps the cgo driver
// registration quarantined in internal/server/database/database.go.
func TestSQLiteDriverImportedOnlyByDatabasePackage(t *testing.T) {
	for _, f := range scanRepoSources(t) {
		if isDatabasePackagePath(f.relPath) {
			continue
		}
		for _, imp := range f.imports {
			if imp == sqliteDriverImport {
				t.Errorf("%s imports %s outside internal/server/database; open the database through the database package instead", f.relPath, sqliteDriverImport)
			}
		}
	}
}

// TestSQLiteOnlyTokensStayInsideDatabasePackage keeps SQLite-only SQL and DSN
// syntax from leaking out of the database layer, where a future engine port
// would have to find it.
func TestSQLiteOnlyTokensStayInsideDatabasePackage(t *testing.T) {
	for _, f := range scanRepoSources(t) {
		if isDatabasePackagePath(f.relPath) {
			continue
		}
		for _, lit := range f.literals {
			tok, ok := findSQLiteDialectToken(lit)
			if !ok || isSQLiteTokenAllowlisted(f.relPath, lit) {
				continue
			}
			t.Errorf("%s embeds SQLite-only token %q in string literal %.80q; keep SQLite dialect SQL inside internal/server/database", f.relPath, tok, lit)
		}
	}
}

// TestDialectTokenMatcherUsesAllowlist unit-tests the matcher and the
// allowlist hook against synthetic samples.
func TestDialectTokenMatcherUsesAllowlist(t *testing.T) {
	positives := []string{
		"SELECT * FROM sqlite_master WHERE type = 'table'",
		"PRAGMA table_info(grains)",
		"prAgMa database_list",
		"VACUUM INTO ?",
		"CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT)",
		"INSERT OR IGNORE INTO groupRoleMap VALUES (?, ?)",
		"file:db?_journal_mode=WAL",
		"?_txlock=immediate",
		"_busy_timeout=5000",
	}
	for _, lit := range positives {
		if _, ok := findSQLiteDialectToken(lit); !ok {
			t.Errorf("matcher did not flag positive sample %q", lit)
		}
	}

	negatives := []string{
		"SELECT * FROM grains",
		"INSERT INTO grains VALUES (?)",
		"sandstorm.sqlite3",
		"this is a comment describing a database",
		"",
	}
	for _, lit := range negatives {
		if tok, ok := findSQLiteDialectToken(lit); ok {
			t.Errorf("matcher flagged non-matching sample %q with token %q", lit, tok)
		}
	}

	const (
		relPath = "internal/example/example.go"
		literal = "PRAGMA table_info(example)"
	)
	if isSQLiteTokenAllowlisted(relPath, literal) {
		t.Fatalf("allowlist unexpectedly contains %s %q before test setup", relPath, literal)
	}
	sqliteTokenAllowlist[relPath] = map[string]string{literal: "synthetic test entry"}
	defer delete(sqliteTokenAllowlist, relPath)

	if !isSQLiteTokenAllowlisted(relPath, literal) {
		t.Errorf("allowlist did not suppress %s %q", relPath, literal)
	}
	if isSQLiteTokenAllowlisted(relPath, "PRAGMA database_list") {
		t.Errorf("allowlist suppressed a different literal in the same file")
	}
	if isSQLiteTokenAllowlisted("internal/other/other.go", literal) {
		t.Errorf("allowlist suppressed the literal in a different file")
	}
}
