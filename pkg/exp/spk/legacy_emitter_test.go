package spk

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestLegacyPkgDefEmitterRemoved guards against the dead legacy pkgdef
// emitter (newApp.go / template.go / sandstorm-pkgdef.capnp.template)
// reappearing, and against reintroducing an insecure 0644 MkdirAll.
func TestLegacyPkgDefEmitterRemoved(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(thisFile)

	for _, name := range []string{
		"newApp.go",
		"template.go",
		"sandstorm-pkgdef.capnp.template",
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("removed legacy emitter file %q reappeared", name)
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %q: %v", name, err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	mode644 := regexp.MustCompile(`os\.MkdirAll\([^)]*0644`)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("ReadFile(%q): %v", name, err)
		}
		if loc := mode644.FindIndex(src); loc != nil {
			t.Errorf("%s contains an os.MkdirAll call with mode 0644: %q",
				name, src[loc[0]:loc[1]])
		}
	}
}
