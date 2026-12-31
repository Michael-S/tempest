package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"zenhack.net/go/tempest/internal/server/bundle"
)

func fileExistsOnDisk(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// TestServiceSelectsSystemdThenSysvinit: systemd wins whenever
// /run/systemd/system exists; otherwise the configured init script selects
// OpenRC (when /run/openrc exists) or sysvinit, and no script yields initNoService.
func TestServiceSelectsSystemdThenSysvinit(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "tempest")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}

	f := newFakeCLI()
	deps := f.deps()
	deps.initScriptPath = script
	deps.fileExists = fileExistsOnDisk
	deps.openrcRunning = func() bool { return false }

	deps.systemdRunning = func() bool { return true }
	if got := selectService(deps).Kind(); got != serviceSystemd {
		t.Errorf("systemd running: selected %q, want systemd", got)
	}

	deps.systemdRunning = func() bool { return false }
	if got := selectService(deps).Kind(); got != serviceSysvinit {
		t.Errorf("systemd absent with init script: selected %q, want sysvinit", got)
	}

	deps.openrcRunning = func() bool { return true }
	if got := selectService(deps).Kind(); got != serviceOpenRC {
		t.Errorf("systemd absent with OpenRC: selected %q, want openrc", got)
	}

	deps.openrcRunning = func() bool { return false }
	deps.initScriptPath = filepath.Join(dir, "does-not-exist")
	if got := selectService(deps).Kind(); got != serviceNone {
		t.Errorf("no init script: selected %q, want none", got)
	}
}

// TestServiceMissingInitGivesActionableError checks the no-service message
// names the missing systemd state, the script path, and install-service.
func TestServiceMissingInitGivesActionableError(t *testing.T) {
	f := newFakeCLI()
	deps := f.deps()
	deps.systemdRunning = func() bool { return false }
	deps.initScriptPath = filepath.Join(t.TempDir(), "init.d", "tempest")
	deps.fileExists = func(string) bool { return false }

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"start"}, &stdout, &stderr, deps)
	if code != 1 {
		t.Fatalf("start exit = %d, want 1 (stderr %q)", code, stderr.String())
	}
	msg := stderr.String()
	for _, want := range []string{"systemd is not running", "install-service", "sysvinit", deps.initScriptPath} {
		if !strings.Contains(msg, want) {
			t.Errorf("stderr %q missing %q", msg, want)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("ran commands with no service: %v", f.calls)
	}
}

// TestInstallServiceWritesOwnedTemplateAndUninstallRemoves: install-service
// writes the selected template, records ownership, refuses to overwrite an
// unowned file without --force, and `tempest uninstall` removes it afterwards.
func TestInstallServiceWritesOwnedTemplateAndUninstallRemoves(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "opt", "tempest")
	initDir := filepath.Join(root, "etc", "init.d")
	target := filepath.Join(initDir, "tempest")

	// A pre-existing unowned file must not be clobbered silently.
	if err := os.MkdirAll(initDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("user's own script\n"), 0755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"install-service", "--type", "sysvinit", "--prefix", prefix, "--init-dir", initDir},
		&stdout, &stderr, newFakeCLI().deps())
	if code != 1 {
		t.Fatalf("install-service over unowned file exit = %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--force") {
		t.Errorf("stderr %q does not mention --force", stderr.String())
	}
	if data, _ := os.ReadFile(target); string(data) != "user's own script\n" {
		t.Errorf("unowned file was modified: %q", data)
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"install-service", "--type", "sysvinit", "--prefix", prefix, "--init-dir", initDir, "--force"},
		&stdout, &stderr, newFakeCLI().deps())
	if code != 0 {
		t.Fatalf("install-service --force exit = %d, stderr %q", code, stderr.String())
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("service script not written: %v", err)
	}
	for _, want := range []string{
		"### BEGIN INIT INFO",
		"USER=sandstorm",
		"GROUP=sandstorm",
		"DAEMON=" + filepath.Join(prefix, "bin", "tempest"),
		"LOGFILE=" + filepath.Join(prefix, "var", "sandstorm", "tempest.log"),
		"serve",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("sysvinit script missing %q", want)
		}
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&0111 == 0 {
		t.Errorf("service script is not executable: mode %v", fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(prefix, bundle.ServiceOwnershipFileName)); err != nil {
		t.Errorf("service ownership manifest missing: %v", err)
	}

	// An OpenRC template write for a second prefix is also owned.
	root2 := t.TempDir()
	prefix2 := filepath.Join(root2, "opt", "tempest")
	initDir2 := filepath.Join(root2, "etc", "init.d")
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"install-service", "--type", "openrc", "--prefix", prefix2, "--init-dir", initDir2},
		&stdout, &stderr, newFakeCLI().deps()); code != 0 {
		t.Fatalf("openrc install-service exit = %d, stderr %q", code, stderr.String())
	}
	openrcData, err := os.ReadFile(filepath.Join(initDir2, "tempest"))
	if err != nil {
		t.Fatalf("OpenRC script not written: %v", err)
	}
	for _, want := range []string{"#!/sbin/openrc-run", `command_user="sandstorm:sandstorm"`, `command_args="serve"`} {
		if !strings.Contains(string(openrcData), want) {
			t.Errorf("OpenRC script missing %q", want)
		}
	}

	// Uninstall removes the owned service file and ownership manifest.
	stdout.Reset()
	stderr.Reset()
	if code := uninstallCommand(&stdout, &stderr, []string{"--prefix", prefix}); code != 0 {
		t.Fatalf("uninstall exit = %d, stderr %q", code, stderr.String())
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("uninstall left owned service file %s: %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(prefix, bundle.ServiceOwnershipFileName)); !os.IsNotExist(err) {
		t.Errorf("uninstall left service ownership manifest: %v", err)
	}
}

// TestServiceStartStopStatusDispatch checks sysvinit and OpenRC command
// dispatch and exit-code propagation without touching the host manager.
func TestServiceStartStopStatusDispatch(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "etc", "init.d", "tempest")
	if err := os.MkdirAll(filepath.Dir(script), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}

	f := newFakeCLI()
	deps := f.deps()
	deps.systemdRunning = func() bool { return false }
	deps.initScriptPath = script
	deps.fileExists = fileExistsOnDisk
	deps.openrcRunning = func() bool { return false }
	for _, verb := range []string{"start", "stop", "restart", "status"} {
		var stdout, stderr bytes.Buffer
		if code := runCLI([]string{verb}, &stdout, &stderr, deps); code != 0 {
			t.Fatalf("sysvinit %s exit = %d, stderr %q", verb, code, stderr.String())
		}
	}
	want := [][]string{
		{script, "start"},
		{script, "stop"},
		{script, "restart"},
		{script, "status"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("sysvinit calls = %v, want %v", f.calls, want)
	}

	// Exit-code propagation from the init script.
	f = newFakeCLI()
	f.runErr = exec.Command("sh", "-c", "exit 3").Run()
	deps = f.deps()
	deps.systemdRunning = func() bool { return false }
	deps.initScriptPath = script
	deps.fileExists = fileExistsOnDisk
	deps.openrcRunning = func() bool { return false }
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"status"}, &stdout, &stderr, deps); code != 3 {
		t.Fatalf("sysvinit status exit = %d, want 3", code)
	}

	// OpenRC prefers rc-service when it is on PATH.
	f = newFakeCLI()
	deps = f.deps()
	deps.systemdRunning = func() bool { return false }
	deps.initScriptPath = script
	deps.fileExists = fileExistsOnDisk
	deps.openrcRunning = func() bool { return true }
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"start"}, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("openrc start exit = %d, stderr %q", code, stderr.String())
	}
	if !reflect.DeepEqual(f.calls, [][]string{{"rc-service", "tempest", "start"}}) {
		t.Errorf("openrc calls = %v", f.calls)
	}

	// Without rc-service it runs the configured script directly.
	f = newFakeCLI()
	deps = f.deps()
	deps.lookPath = func(name string) (string, error) {
		if name == "rc-service" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	deps.systemdRunning = func() bool { return false }
	deps.initScriptPath = script
	deps.fileExists = fileExistsOnDisk
	deps.openrcRunning = func() bool { return true }
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"restart"}, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("openrc fallback restart exit = %d, stderr %q", code, stderr.String())
	}
	if !reflect.DeepEqual(f.calls, [][]string{{script, "restart"}}) {
		t.Errorf("openrc fallback calls = %v", f.calls)
	}
}

// TestLogsFallbackBoundAndReadable: without journald, `tempest logs` prints a
// bounded tail of the configured log file, aligned to a line boundary, and
// errors clearly when the file is missing.
func TestLogsFallbackBoundAndReadable(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "tempest.log")
	var content strings.Builder
	content.WriteString("oldest-line-marker\n")
	line := "padding-line-0123456789\n"
	for content.Len() < 4*maxLogTailBytes {
		content.WriteString(line)
	}
	content.WriteString("newest-line-marker\n")
	if err := os.WriteFile(logPath, []byte(content.String()), 0640); err != nil {
		t.Fatal(err)
	}

	f := newFakeCLI()
	deps := f.deps()
	deps.systemdRunning = func() bool { return false }
	deps.initScriptPath = filepath.Join(dir, "no-script")
	deps.fileExists = func(string) bool { return false }
	deps.logFilePath = logPath

	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"logs"}, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("logs exit = %d, stderr %q", code, stderr.String())
	}
	out := stdout.String()
	if len(out) > maxLogTailBytes {
		t.Errorf("logs output = %d bytes, want <= %d", len(out), maxLogTailBytes)
	}
	if strings.Contains(out, "oldest-line-marker") {
		t.Errorf("logs output includes the start of a large file")
	}
	if !strings.Contains(out, "newest-line-marker") {
		t.Errorf("logs output does not include the newest line")
	}
	if !strings.HasPrefix(out, "padding-line-") {
		t.Errorf("logs output does not start on a line boundary: %q", out[:min(len(out), 40)])
	}
	if len(f.calls) != 0 {
		t.Errorf("fallback logs invoked commands: %v", f.calls)
	}

	// Explicit --log-file also works.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"logs", "--log-file", logPath}, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("logs --log-file exit = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "newest-line-marker") {
		t.Errorf("logs --log-file did not read %s", logPath)
	}

	// systemd host with no journalctl falls back to the log file too.
	f = newFakeCLI()
	deps = f.deps()
	deps.lookPath = func(name string) (string, error) {
		if name == "journalctl" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	deps.systemdRunning = func() bool { return true }
	deps.logFilePath = logPath
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"logs"}, &stdout, &stderr, deps); code != 0 {
		t.Fatalf("logs journald-fallback exit = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "newest-line-marker") {
		t.Errorf("journald fallback did not read the log file")
	}

	// Missing log file gives a clear error.
	deps.logFilePath = filepath.Join(dir, "missing.log")
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"logs"}, &stdout, &stderr, deps); code != 1 {
		t.Fatalf("logs missing file exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "reading service log") {
		t.Errorf("stderr %q does not explain the missing log", stderr.String())
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
