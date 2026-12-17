package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeTree writes a minimal repository with one shell file and one server
// template file (containing the given Go source and template body) and the
// given en.json content.
func makeTree(t *testing.T, shellSrc, templateSrc, catalog string) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{
		filepath.Join(root, "internal/browser/main"),
		filepath.Join(root, "internal/server/main"),
		filepath.Join(root, "internal/browser/intl/locales"),
	} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if shellSrc != "" {
		if err := os.WriteFile(filepath.Join(root, "internal/browser/main/x.go"), []byte(shellSrc), 0644); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(filepath.Join(root, "internal/browser/main/x.go"), []byte("package main\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if templateSrc == "" {
		templateSrc = "package main\n"
	}
	if err := os.WriteFile(filepath.Join(root, "internal/server/main/server.go"), []byte(templateSrc), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, catalogPath), []byte(catalog), 0644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestMissingKeyFailsCI(t *testing.T) {
	root := makeTree(t,
		"package main\nfunc f(l l10n) { _ = l.T(\"missing.key\") }\n",
		"package main\nvar page = parsePage(\"p\", `<h1>{{T \"tmpl.present\"}}</h1>`)\n",
		"{\"tmpl.present\": \"Present\", \"extra.unused\": \"x\"}\n")
	var out, errOut bytes.Buffer
	code := run(root, true, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr:\n%s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "missing key: missing.key") {
		t.Fatalf("missing key not reported:\n%s", errOut.String())
	}
	// The template key was found and is not complained about.
	if strings.Contains(errOut.String(), "missing key: tmpl.present") {
		t.Fatalf("template key reported missing:\n%s", errOut.String())
	}
}

func TestUnusedKeyFailsCI(t *testing.T) {
	root := makeTree(t,
		"package main\nfunc f(l l10n) { _ = l.T(\"used.key\") }\n",
		"package main\nvar page = parsePage(\"p\", `<h1>{{T \"tmpl.used\"}}</h1>`)\n",
		"{\"used.key\": \"Used\", \"tmpl.used\": \"Template\", \"stale.key\": \"Stale\"}\n")
	var out, errOut bytes.Buffer
	code := run(root, true, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr:\n%s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "unused key: stale.key") {
		t.Fatalf("unused key not reported:\n%s", errOut.String())
	}
}

func TestNormalizeAddsMissingAndSorts(t *testing.T) {
	root := makeTree(t,
		"package main\nfunc f(l l10n) { _ = l.T(\"new.key\"); _ = l.T(\"old.key\") }\n",
		"package main\nvar page = parsePage(\"p\", `<p>{{T \"new.key\"}}</p>`)\n",
		"{\"old.key\": \"Old\"}\n")
	var out, errOut bytes.Buffer
	if code := run(root, false, &out, &errOut); code != 0 {
		t.Fatalf("normalize exit = %d; stderr:\n%s", code, errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(root, catalogPath))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	want := "{\n  \"new.key\": \"\",\n  \"old.key\": \"Old\"\n}\n"
	if got != want {
		t.Fatalf("catalog =\n%s\nwant\n%s", got, want)
	}
	// After normalization, -check passes (the new key is present, though empty).
	errOut.Reset()
	if code := run(root, true, &out, &errOut); code != 0 {
		t.Fatalf("check after normalize exit = %d; stderr:\n%s", code, errOut.String())
	}
}

func TestExtractKeysFromTemplatesDir(t *testing.T) {
	root := makeTree(t, "package main\n", "package main\n", "{}\n")
	dir := filepath.Join(root, "internal/server/main/templates")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.html"), []byte(`<p>{{ T "test.key" }}</p>`), 0644); err != nil {
		t.Fatal(err)
	}
	used, err := extractKeys(root)
	if err != nil {
		t.Fatal(err)
	}
	if !used["test.key"] {
		t.Fatalf("extractKeys did not pick up template key; got %v", used)
	}
}

func TestUnnormalizedCatalogFailsCheck(t *testing.T) {
	root := makeTree(t,
		"package main\nfunc f(l l10n) { _ = l.T(\"a.key\") }\n",
		"package main\n",
		"{\"a.key\":    \"A\"}\n")
	var out, errOut bytes.Buffer
	if code := run(root, true, &out, &errOut); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "not normalized") {
		t.Fatalf("expected normalization failure, got:\n%s", errOut.String())
	}
}
