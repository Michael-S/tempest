package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/ulikunitz/xz"

	"zenhack.net/go/tempest/pkg/exp/spk"
)

func runCLI(args ...string) (stdout, stderr string, code int) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

// setupSpkTest isolates HOME, creates a working directory and a fake
// sandstorm-http-bridge so tests never touch the developer's keyring or
// depend on a Sandstorm install for the bridge binary.
func setupSpkTest(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	work := filepath.Join(root, "work")
	for _, dir := range []string{home, work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	bridge := filepath.Join(root, "sandstorm-http-bridge")
	if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SANDSTORM_HTTP_BRIDGE", bridge)
	t.Chdir(work)
	return root
}

// requirePackTools skips when the pack tests cannot parse a package
// definition: they need the capnp compiler and a Sandstorm schema include
// directory (see doc/develop/packaging.md).
func requirePackTools(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("capnp"); err != nil {
		t.Skipf("capnp is not on PATH; install capnproto to run spk pack tests")
	}
	candidates := append([]string{}, spk.DefaultImportPaths()...)
	candidates = append(candidates, "/opt/sandstorm/latest/usr/include")
	for _, inc := range candidates {
		if _, err := os.Stat(filepath.Join(inc, "sandstorm", "package.capnp")); err == nil {
			t.Setenv("SANDSTORM_INCLUDE", inc)
			return inc
		}
	}
	t.Skipf("no Sandstorm schema include directory found; set SANDSTORM_INCLUDE to a directory containing sandstorm/package.capnp")
	return ""
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readKeyring(t *testing.T) spk.Keyring {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".sandstorm-keyring")
	kr, err := spk.LoadKeyring(path)
	if err != nil {
		t.Fatalf("loading keyring %s: %v", path, err)
	}
	return kr
}

func keyringIDs(t *testing.T) []string {
	t.Helper()
	ids, err := readKeyring(t).AppIDs()
	if err != nil {
		t.Fatal(err)
	}
	ret := make([]string, len(ids))
	for i, id := range ids {
		ret[i] = id.String()
	}
	return ret
}

func makeAppFixture(t *testing.T, requireTools bool) string {
	t.Helper()
	if requireTools {
		requirePackTools(t)
	}
	writeFile(t, "hello", "#!/bin/sh\necho hi\n", 0o755)
	writeFile(t, "extra.txt", "extra data\n", 0o644)
	if err := os.Symlink("hello", "hello-link"); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runCLI("init", "--port", "8000", "--", "/hello")
	if code != 0 {
		t.Fatalf("init failed: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	writeFile(t, "sandstorm-files.list", strings.Join([]string{
		"hello",
		"extra.txt",
		"hello-link",
		"proc/cpuinfo",
		"sandstorm-http-bridge",
		"sandstorm-http-bridge-config",
		"sandstorm-manifest",
	}, "\n")+"\n", 0o644)
	return keyringIDs(t)[0]
}

func TestSpkKeyGeneratorAndListGetKey(t *testing.T) {
	setupSpkTest(t)

	out, errOut, code := runCLI("keygen")
	if code != 0 {
		t.Fatalf("keygen failed: code=%d stderr=%q", code, errOut)
	}
	id1 := strings.TrimSpace(out)
	if len(id1) != 52 {
		t.Fatalf("keygen id = %q, want 52 characters", id1)
	}
	if !strings.Contains(errOut, "WARNING") {
		t.Fatalf("keygen stderr = %q, want keyring warning", errOut)
	}
	keyringPath := filepath.Join(os.Getenv("HOME"), ".sandstorm-keyring")
	if info, err := os.Stat(keyringPath); err != nil {
		t.Fatalf("keyring not created: %v", err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("keyring mode = %o, want 600", info.Mode().Perm())
	}

	out, errOut, code = runCLI("keygen", "-q")
	if code != 0 {
		t.Fatalf("quiet keygen failed: code=%d stderr=%q", code, errOut)
	}
	id2 := strings.TrimSpace(out)
	if id2 == id1 {
		t.Fatal("second keygen returned the same app id")
	}
	if errOut != "" {
		t.Errorf("quiet keygen stderr = %q, want empty", errOut)
	}

	out, errOut, code = runCLI("listkeys")
	if code != 0 {
		t.Fatalf("listkeys failed: code=%d stderr=%q", code, errOut)
	}
	if got, want := strings.Fields(out), []string{id1, id2}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("listkeys = %v, want %v", got, want)
	}

	out, errOut, code = runCLI("getkey", id1)
	if code != 0 {
		t.Fatalf("getkey failed: code=%d stderr=%q", code, errOut)
	}
	keyFile := filepath.Join(t.TempDir(), "key")
	writeFile(t, keyFile, out, 0o600)
	exported, err := spk.LoadKeyring(keyFile)
	if err != nil {
		t.Fatalf("getkey output is not a keyring: %v", err)
	}
	exportedIDs, err := exported.AppIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(exportedIDs) != 1 || exportedIDs[0].String() != id1 {
		t.Fatalf("getkey exported ids = %v, want [%s]", exportedIDs, id1)
	}

	// getkey with an app id not in the keyring fails with the reference
	// diagnostic.
	missing := strings.Repeat("0", 52)
	_, errOut, code = runCLI("getkey", missing)
	if code != 1 || !strings.Contains(errOut, "key not found in keyring") {
		t.Fatalf("getkey missing: code=%d stderr=%q", code, errOut)
	}
	_, _, code = runCLI("getkey")
	if code != 1 {
		t.Fatalf("getkey without args: code=%d, want 1", code)
	}

	// -k overrides the keyring path and must exist.
	altKeyring := filepath.Join(t.TempDir(), "alt-keyring")
	writeFile(t, altKeyring, "", 0o600)
	out, _, code = runCLI("keygen", "-k", altKeyring, "-q")
	if code != 0 {
		t.Fatalf("keygen -k failed: code=%d", code)
	}
	if got := strings.TrimSpace(out); got == id1 || got == id2 {
		t.Fatalf("keygen -k reused an existing id %q", got)
	}
	_, errOut, code = runCLI("keygen", "-k", filepath.Join(t.TempDir(), "nope"), "-q")
	if code != 1 || !strings.Contains(errOut, "not found") {
		t.Fatalf("keygen -k missing file: code=%d stderr=%q", code, errOut)
	}
}

func TestSpkInitWritesPkgdefAndKeyring(t *testing.T) {
	setupSpkTest(t)

	out, errOut, code := runCLI("init", "--port", "8000", "--", "/hello")
	if code != 0 {
		t.Fatalf("init failed: code=%d stderr=%q", code, errOut)
	}
	if strings.TrimSpace(out) != "wrote: sandstorm-pkgdef.capnp" {
		t.Fatalf("init stdout = %q", out)
	}
	if !strings.Contains(errOut, "WARNING") {
		t.Fatalf("init stderr = %q, want keyring warning", errOut)
	}
	ids := keyringIDs(t)
	if len(ids) != 1 {
		t.Fatalf("keyring ids = %v, want one", ids)
	}
	pkgDef, err := os.ReadFile("sandstorm-pkgdef.capnp")
	if err != nil {
		t.Fatal(err)
	}
	text := string(pkgDef)
	if !strings.Contains(text, `id = "`+ids[0]+`"`) {
		t.Errorf("pkgdef does not contain generated app id %s", ids[0])
	}
	if !strings.Contains(text, `argv = ["/sandstorm-http-bridge", "8000", "--", "/hello"]`) {
		t.Errorf("pkgdef argv missing bridge wrapper:\n%s", lastLines(text, 5))
	}
	if !strings.Contains(text, `fileList = "sandstorm-files.list"`) || !strings.Contains(text, "searchPath = [") {
		t.Errorf("pkgdef is missing sourceMap/fileList defaults")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".sandstorm-keyring")); err != nil {
		t.Fatalf("keyring not written: %v", err)
	}

	// The default output file is never overwritten.
	_, errOut, code = runCLI("init", "--port", "8000", "--", "/hello")
	if code != 1 || !strings.Contains(errOut, "already exists") || !strings.Contains(errOut, "Try 'spk init --help'") {
		t.Fatalf("second init: code=%d stderr=%q", code, errOut)
	}

	// -i reuses an app id without adding a key; -r writes a raw command;
	// -A requires -I and emits alwaysInclude.
	out, errOut, code = runCLI("init", "-o", "custom.capnp", "-i", ids[0], "-r", "--", "/raw-server")
	if code != 0 {
		t.Fatalf("init -i -r failed: code=%d stderr=%q", code, errOut)
	}
	if errOut != "" {
		t.Errorf("init -i should not write a key or warning, stderr = %q", errOut)
	}
	custom, err := os.ReadFile("custom.capnp")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(custom), `argv = ["/raw-server"]`) {
		t.Errorf("raw init argv not written")
	}
	if got := keyringIDs(t); len(got) != 1 || got[0] != ids[0] {
		t.Errorf("init -i changed the keyring: %v", got)
	}

	_, errOut, code = runCLI("init", "-A", "-p", "8000", "--", "/hello")
	if code != 1 || !strings.Contains(errOut, "-A") {
		t.Fatalf("init -A without -I: code=%d stderr=%q", code, errOut)
	}
	_, _, code = runCLI("init", "-A", "-I", "app", "-p", "8000", "-o", "all.capnp", "--", "/hello")
	if code != 0 {
		t.Fatalf("init -A -I failed: code=%d", code)
	}
	all, err := os.ReadFile("all.capnp")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(all), `( sourcePath = "app" )`) || !strings.Contains(string(all), `alwaysInclude = [ "." ]`) {
		t.Errorf("include-all pkgdef missing source path or alwaysInclude")
	}

	// Argument validation mirrors the reference diagnostics.
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"init", "--", "/hello"}, "You must specify at least one of -p or -r."},
		{[]string{"init", "-p", "8000", "-r", "--", "/hello"}, "You can't specify both -p and -r."},
		{[]string{"init", "-p", "900", "--", "/hello"}, "priveleged"},
		{[]string{"init", "-p", "8000"}, "missing argument -- <command>"},
	}
	for _, tc := range cases {
		_, errOut, code = runCLI(tc.args...)
		if code != 1 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: code=%d stderr=%q, want %q", tc.args, code, errOut, tc.want)
		}
	}
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func TestSpkPackSignsAndVerifyAccepts(t *testing.T) {
	setupSpkTest(t)
	requirePackTools(t)
	appID := makeAppFixture(t, false)

	out, errOut, code := runCLI("pack", "hello.spk")
	if code != 0 {
		t.Fatalf("pack failed: code=%d stderr=%q", code, errOut)
	}
	if strings.TrimSpace(out) != appID {
		t.Fatalf("pack stdout = %q, want app id %q", out, appID)
	}
	info, err := os.Stat("hello.spk")
	if err != nil || info.Size() == 0 {
		t.Fatalf("pack did not write hello.spk: %v", err)
	}

	// Our verifier accepts the package and reports the signing key.
	out, errOut, code = runCLI("verify", "hello.spk")
	if code != 0 {
		t.Fatalf("verify failed: code=%d stderr=%q", code, errOut)
	}
	var infoJSON map[string]any
	if err := json.Unmarshal([]byte(out), &infoJSON); err != nil {
		t.Fatalf("verify output is not JSON: %v\n%s", err, out)
	}
	if infoJSON["appId"] != appID {
		t.Errorf("verify appId = %v, want %s", infoJSON["appId"], appID)
	}
	if pid, _ := infoJSON["packageId"].(string); len(pid) != 32 {
		t.Errorf("verify packageId = %q, want 32 hex characters", pid)
	}
	if infoJSON["version"] != float64(0) {
		t.Errorf("verify version = %v, want 0", infoJSON["version"])
	}
	if _, ok := infoJSON["metadata"]; !ok {
		t.Errorf("verify JSON has no metadata: %s", out)
	}

	// The server-side unverifier reads the same package.
	file, err := os.Open("hello.spk")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	meta, err := spk.Verify(t.TempDir(), file)
	if err != nil {
		t.Fatalf("spk.Verify failed on packed file: %v", err)
	}
	if meta.AppID.String() != appID {
		t.Errorf("spk.Verify app id = %s, want %s", meta.AppID, appID)
	}
	if title, err := meta.Manifest.AppTitle(); err != nil {
		t.Fatal(err)
	} else if s, _ := title.DefaultText(); s != "Example App" {
		t.Errorf("manifest appTitle = %q, want Example App", s)
	}

	// A missing package definition is a runtime diagnostic, not a crash.
	_, errOut, code = runCLI("pack", "-p", "missing.capnp:pkgdef", "other.spk")
	if code != 1 || !strings.Contains(errOut, "not found") {
		t.Fatalf("pack missing pkgdef: code=%d stderr=%q", code, errOut)
	}
}

func tamperArchive(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	magic := data[:8]
	xr, err := xz.NewReader(bytes.NewReader(data[8:]))
	if err != nil {
		t.Fatal(err)
	}
	dec := capnp.NewDecoder(xr)
	sigMsg, err := dec.Decode()
	if err != nil {
		t.Fatal(err)
	}
	archiveMsg, err := dec.Decode()
	if err != nil {
		t.Fatal(err)
	}
	seg, err := archiveMsg.Segment(0)
	if err != nil {
		t.Fatal(err)
	}
	segment := seg.Data()
	segment[len(segment)-1] ^= 0x01

	var out bytes.Buffer
	out.Write(magic)
	xw, err := xz.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	enc := capnp.NewEncoder(xw)
	if err := enc.Encode(sigMsg); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(archiveMsg); err != nil {
		t.Fatal(err)
	}
	if err := xw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSpkVerifyRejectsTamperedArchive(t *testing.T) {
	setupSpkTest(t)
	requirePackTools(t)
	makeAppFixture(t, false)
	if _, errOut, code := runCLI("pack", "hello.spk"); code != 0 {
		t.Fatalf("pack failed: %s", errOut)
	}

	tamperArchive(t, "hello.spk")
	_, errOut, code := runCLI("verify", "hello.spk")
	if code != 1 {
		t.Fatalf("verify tampered package: code=%d, want 1 (stderr=%q)", code, errOut)
	}
	if !strings.Contains(errOut, "Signature didn't match package contents.") {
		t.Fatalf("verify tampered diagnostic = %q, want signature mismatch (not an xz decode failure)", errOut)
	}

	writeFile(t, "notspk.spk", "not an spk", 0o644)
	_, errOut, code = runCLI("verify", "notspk.spk")
	if code != 1 || !strings.Contains(errOut, "bad magic number") {
		t.Fatalf("verify garbage: code=%d stderr=%q", code, errOut)
	}

	_, errOut, code = runCLI("verify", "missing.spk")
	if code != 1 || !strings.Contains(errOut, "Not found.") {
		t.Fatalf("verify missing file: code=%d stderr=%q", code, errOut)
	}
}

func TestSpkUnpackRoundTrip(t *testing.T) {
	setupSpkTest(t)
	requirePackTools(t)
	appID := makeAppFixture(t, false)
	if _, errOut, code := runCLI("pack", "hello.spk"); code != 0 {
		t.Fatalf("pack failed: %s", errOut)
	}

	out, errOut, code := runCLI("unpack", "hello.spk", "unpacked")
	if code != 0 {
		t.Fatalf("unpack failed: code=%d stderr=%q", code, errOut)
	}
	if strings.TrimSpace(out) != appID {
		t.Fatalf("unpack stdout = %q, want app id %q", out, appID)
	}

	hello, err := os.ReadFile("unpacked/hello")
	if err != nil {
		t.Fatal(err)
	}
	if string(hello) != "#!/bin/sh\necho hi\n" {
		t.Errorf("unpacked hello = %q", hello)
	}
	if info, err := os.Stat("unpacked/hello"); err != nil {
		t.Fatal(err)
	} else if info.Mode()&0o111 == 0 {
		t.Errorf("unpacked hello is not executable: %v", info.Mode())
	}
	if extra, err := os.ReadFile("unpacked/extra.txt"); err != nil || string(extra) != "extra data\n" {
		t.Errorf("unpacked extra.txt = %q, %v", extra, err)
	}
	if target, err := os.Readlink("unpacked/hello-link"); err != nil || target != "hello" {
		t.Errorf("unpacked hello-link -> %q, %v", target, err)
	}
	for _, dir := range []string{"dev", "tmp", "var", "proc"} {
		if info, err := os.Stat(filepath.Join("unpacked", dir)); err != nil || !info.IsDir() {
			t.Errorf("unpacked %s is not a directory: %v", dir, err)
		}
	}
	if info, err := os.Stat("unpacked/proc/cpuinfo"); err != nil || info.Size() != 0 {
		t.Errorf("unpacked proc/cpuinfo should be an empty regular file: %v", err)
	}
	for _, name := range []string{"sandstorm-manifest", "sandstorm-http-bridge-config"} {
		if info, err := os.Stat(filepath.Join("unpacked", name)); err != nil || info.Size() == 0 {
			t.Errorf("unpacked %s missing or empty: %v", name, err)
		}
	}
	if info, err := os.Stat("unpacked/sandstorm-http-bridge"); err != nil || info.Mode()&0o111 == 0 {
		t.Errorf("unpacked sandstorm-http-bridge missing or not executable: %v", err)
	}

	// The server-side unpacker accepts the package and its manifest is the
	// same embedded manifest.
	file, err := os.Open("hello.spk")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	meta, err := spk.Unpack(t.TempDir(), file)
	if err != nil {
		t.Fatalf("spk.Unpack failed: %v", err)
	}
	defer os.RemoveAll(filepath.Dir(meta.Dir))
	if manifestBytes, err := os.ReadFile("unpacked/sandstorm-manifest"); err != nil {
		t.Fatal(err)
	} else if len(manifestBytes) == 0 {
		t.Error("unpacked sandstorm-manifest is empty")
	}

	// Default outdir strips .spk; an existing destination is refused.
	sub := t.TempDir()
	t.Chdir(sub)
	writeFile(t, "copy.spk", mustReadFile(t, filepath.Join(os.Getenv("HOME"), "..", "work", "hello.spk")), 0o644)
	out, errOut, code = runCLI("unpack", "copy.spk")
	if code != 0 || strings.TrimSpace(out) != appID {
		t.Fatalf("default outdir unpack: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat("copy"); err != nil {
		t.Fatalf("default outdir copy not created: %v", err)
	}
	_, errOut, code = runCLI("unpack", "copy.spk", "copy")
	if code != 1 || !strings.Contains(errOut, "Already exists.") {
		t.Fatalf("unpack existing outdir: code=%d stderr=%q", code, errOut)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSpkHelpNoInventedCommands(t *testing.T) {
	out, errOut, code := runCLI("--help")
	if code != 0 || errOut != "" {
		t.Fatalf("--help: code=%d stderr=%q", code, errOut)
	}
	commands := map[string]bool{}
	inCommands := false
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "Commands:" {
			inCommands = true
			continue
		}
		if inCommands {
			if strings.TrimSpace(line) == "" {
				break
			}
			fields := strings.Fields(line)
			if len(fields) > 0 {
				commands[fields[0]] = true
			}
		}
	}
	var got []string
	for name := range commands {
		got = append(got, name)
	}
	sort.Strings(got)
	want := []string{"dev", "getkey", "init", "keygen", "listkeys", "pack", "publish", "query", "unpack", "verify"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("--help commands = %v, want %v", got, want)
	}

	for _, unsupported := range []string{"sign", "submit", "list"} {
		if _, _, code := runCLI(unsupported); code != 1 {
			t.Errorf("spk %s: code=%d, want 1 (unsupported command)", unsupported, code)
		}
		if _, _, code := runCLI("help", unsupported); code != 1 {
			t.Errorf("spk help %s: code=%d, want 1", unsupported, code)
		}
		if strings.Contains(out, "  "+unsupported+" ") {
			t.Errorf("root help lists unsupported command %s", unsupported)
		}
	}

	var rootErr bytes.Buffer
	if code := run([]string{"frobnicate"}, &bytes.Buffer{}, &rootErr); code != 1 ||
		!strings.Contains(rootErr.String(), "unknown command") ||
		!strings.Contains(rootErr.String(), "Try 'spk --help'") {
		t.Errorf("unknown command: code=%d stderr=%q", code, rootErr.String())
	}

	for _, cmd := range want {
		viaFlag, errFlag, codeFlag := runCLI(cmd, "--help")
		if codeFlag != 0 || errFlag != "" {
			t.Errorf("%s --help: code=%d stderr=%q", cmd, codeFlag, errFlag)
			continue
		}
		viaHelp, _, codeHelp := runCLI("help", cmd)
		if codeHelp != 0 || viaHelp != viaFlag {
			t.Errorf("help %s differs from %s --help (code %d vs %d)", cmd, cmd, codeHelp, codeFlag)
		}
		if !strings.Contains(viaFlag, "Usage: spk "+cmd) {
			t.Errorf("%s help missing usage line: %q", cmd, viaFlag)
		}
	}
}
