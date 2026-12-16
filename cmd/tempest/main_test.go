package main

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

type fakeCLI struct {
	served          bool
	migrateArgs     []string
	migrateCode     int
	backupArgs      []string
	backupCalls     int
	restoreArgs     []string
	restoreCalls    int
	checkUpdateArgs []string
	checkUpdateCode int
	checkUpdateCall int
	updateArgs      []string
	updateCall      int
	statsArgs       []string
	statsCalls      int
	calls           [][]string
	systemctlFound  bool
	systemdRunning  bool
	runErr          error
	version         versionInfo
}

func (f *fakeCLI) backupCommand(stdout, stderr io.Writer, args []string) int {
	f.backupCalls++
	f.backupArgs = args
	return 0
}

func (f *fakeCLI) restoreCommand(stdout, stderr io.Writer, args []string) int {
	f.restoreCalls++
	f.restoreArgs = args
	return 0
}

func (f *fakeCLI) checkUpdateCommand(stdout, stderr io.Writer, args []string) int {
	f.checkUpdateCall++
	f.checkUpdateArgs = args
	return f.checkUpdateCode
}

func (f *fakeCLI) updateCommand(stdout, stderr io.Writer, args []string) int {
	f.updateCall++
	f.updateArgs = args
	return 0
}

func (f *fakeCLI) statsCommand(stdout, stderr io.Writer, args []string) int {
	f.statsCalls++
	f.statsArgs = args
	return 0
}

func newFakeCLI() *fakeCLI {
	return &fakeCLI{
		systemctlFound: true,
		systemdRunning: true,
		version:        versionInfo{Version: "1.2.3"},
	}
}

func (f *fakeCLI) deps() cliDeps {
	return cliDeps{
		serve: func() { f.served = true },
		migrate: func(stdout, stderr io.Writer, args []string) int {
			f.migrateArgs = args
			return f.migrateCode
		},
		backup:      f.backupCommand,
		restore:     f.restoreCommand,
		checkUpdate: f.checkUpdateCommand,
		update:      f.updateCommand,
		stats:       f.statsCommand,
		lookPath: func(name string) (string, error) {
			if name == "systemctl" && !f.systemctlFound {
				return "", errors.New("not found")
			}
			return "/usr/bin/" + name, nil
		},
		systemdRunning: func() bool { return f.systemdRunning },
		runCommand: func(stdout, stderr io.Writer, name string, args ...string) error {
			f.calls = append(f.calls, append([]string{name}, args...))
			return f.runErr
		},
		version: f.version,
	}
}

// TestCLINoArgsServes checks backwards compatibility: `tempest` with no
// arguments still runs the server.
func TestCLINoArgsServes(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	code := runCLI(nil, &stdout, &stderr, f.deps())
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if !f.served {
		t.Fatal("serve was not called for an empty command line")
	}
}

func TestCLIServeSubcommandServes(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"serve"}, &stdout, &stderr, f.deps()); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !f.served {
		t.Fatal("serve was not called for `tempest serve`")
	}
}

// TestCLIUnknownSubcommandExits2 requires usage on stderr and exit 2.
func TestCLIUnknownSubcommandExits2(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"frobnicate"}, &stdout, &stderr, f.deps())
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("stderr %q does not contain usage", stderr.String())
	}
	if !strings.Contains(stderr.String(), "frobnicate") {
		t.Errorf("stderr %q does not name the unknown subcommand", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("unknown subcommand wrote to stdout: %q", stdout.String())
	}
	if f.served {
		t.Fatal("unknown subcommand must not start the server")
	}
}

func TestCLIStatusInvokesSystemctl(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"status"}, &stdout, &stderr, f.deps())
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	want := [][]string{{"systemctl", "status", "tempest"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("commands = %v, want %v", f.calls, want)
	}
}

func TestCLIStartFailsWithoutSystemd(t *testing.T) {
	f := newFakeCLI()
	f.systemctlFound = false
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"start"}, &stdout, &stderr, f.deps())
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "systemd is not available") {
		t.Errorf("stderr %q does not explain systemd is missing", stderr.String())
	}
	if len(f.calls) != 0 {
		t.Errorf("ran commands despite missing systemctl: %v", f.calls)
	}
}

func TestCLIStartFailsWhenSystemdNotRunning(t *testing.T) {
	f := newFakeCLI()
	f.systemdRunning = false
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"restart"}, &stdout, &stderr, f.deps())
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "systemd is not running") {
		t.Errorf("stderr %q does not explain systemd is not running", stderr.String())
	}
	if len(f.calls) != 0 {
		t.Errorf("ran commands despite systemd not running: %v", f.calls)
	}
}

func TestCLILogsFollowUsesJournalctl(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"logs", "-f"}, &stdout, &stderr, f.deps())
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	want := [][]string{{"journalctl", "-u", "tempest", "-f"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("commands = %v, want %v", f.calls, want)
	}

	f = newFakeCLI()
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"logs"}, &stdout, &stderr, f.deps()); code != 0 {
		t.Fatalf("logs exit code = %d", code)
	}
	want = [][]string{{"journalctl", "-u", "tempest"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("commands = %v, want %v", f.calls, want)
	}

	f = newFakeCLI()
	if code := runCLI([]string{"logs", "--nope"}, &stdout, &stderr, f.deps()); code != 2 {
		t.Errorf("logs --nope exit code = %d, want 2", code)
	}
}

func TestCLIVersionPrintsVersion(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"version"}, &stdout, &stderr, f.deps()); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got, want := stdout.String(), "tempest 1.2.3\n"; got != want {
		t.Errorf("version output = %q, want %q", got, want)
	}
}

// TestCLIDelegatesBackupAndRestore checks that the two implemented
// subcommands are dispatched to their own functions (M5-04); check-update and
// update stay reserved for M5-05.
func TestCLIDelegatesBackupAndRestore(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"backup", "/tmp/b.tar.zst"}, &stdout, &stderr, f.deps()); code != 0 {
		t.Fatalf("backup exit code = %d, want 0", code)
	}
	if code := runCLI([]string{"restore", "--force", "/tmp/b.tar.zst"}, &stdout, &stderr, f.deps()); code != 0 {
		t.Fatalf("restore exit code = %d, want 0", code)
	}
	if f.backupCalls != 1 || len(f.backupArgs) != 1 || f.backupArgs[0] != "/tmp/b.tar.zst" {
		t.Errorf("backup called %d times with %v", f.backupCalls, f.backupArgs)
	}
	if f.restoreCalls != 1 || len(f.restoreArgs) != 2 || f.restoreArgs[0] != "--force" {
		t.Errorf("restore called %d times with %v", f.restoreCalls, f.restoreArgs)
	}
}

// TestCLIUpdateDelegates checks that the `update` subcommand reaches the
// updater with its arguments (M5-05b).
func TestCLIUpdateDelegates(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"update", "--yes", "--allow-major"}, &stdout, &stderr, f.deps())
	if code != 0 {
		t.Fatalf("update exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	want := []string{"--yes", "--allow-major"}
	if !reflect.DeepEqual(f.updateArgs, want) {
		t.Errorf("update args = %v, want %v", f.updateArgs, want)
	}
	if f.updateCall != 1 {
		t.Errorf("update called %d times, want 1", f.updateCall)
	}
}

func TestCLICheckUpdateDelegates(t *testing.T) {
	f := newFakeCLI()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"check-update", "--channel", "beta", "--manifest-url", "https://example.com/m.json"},
		&stdout, &stderr, f.deps())
	if code != 0 {
		t.Fatalf("check-update exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	want := []string{"--channel", "beta", "--manifest-url", "https://example.com/m.json"}
	if !reflect.DeepEqual(f.checkUpdateArgs, want) {
		t.Errorf("check-update args = %v, want %v", f.checkUpdateArgs, want)
	}
	if f.checkUpdateCall != 1 {
		t.Errorf("check-update called %d times, want 1", f.checkUpdateCall)
	}
}

func TestCLIVersionJSON(t *testing.T) {
	f := newFakeCLI()
	f.version = versionInfo{
		Version:   "1.2.3",
		Commit:    "abcdef0123456789",
		BuildDate: "2026-01-02T03:04:05Z",
	}
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"version", "--json"}, &stdout, &stderr, f.deps()); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
	}
	want := `{"version":"1.2.3","commit":"abcdef0123456789","buildDate":"2026-01-02T03:04:05Z"}` + "\n"
	if got := stdout.String(); got != want {
		t.Errorf("version --json output = %q, want %q", got, want)
	}

	f = newFakeCLI()
	stdout.Reset()
	stderr.Reset()
	if code := runCLI([]string{"version", "--nope"}, &stdout, &stderr, f.deps()); code != 2 {
		t.Errorf("version --nope exit code = %d, want 2", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("version --nope wrote to stdout: %q", stdout.String())
	}
}

// TestVersionInfoString keeps the plain `tempest version` rendering: the
// pre-M5-05a short revision and dirty marker survive the --json addition.
func TestVersionInfoString(t *testing.T) {
	for _, tc := range []struct {
		v    versionInfo
		want string
	}{
		{versionInfo{Version: "1.2.3"}, "1.2.3"},
		{versionInfo{Version: "1.2.3", Commit: "abcdef0123456789"}, "1.2.3 (abcdef012345)"},
		{versionInfo{Version: "dev", Commit: "abcdef0123456789", Dirty: true}, "dev (abcdef012345, dirty)"},
		{versionInfo{}, "dev"},
	} {
		if got := tc.v.String(); got != tc.want {
			t.Errorf("versionInfo%+v.String() = %q, want %q", tc.v, got, tc.want)
		}
	}
}

// TestCLIPropagatesSystemctlExitCode keeps `systemctl status`'s exit status
// (3 for an inactive unit) intact.
func TestCLIPropagatesSystemctlExitCode(t *testing.T) {
	f := newFakeCLI()
	f.runErr = exec.Command("sh", "-c", "exit 3").Run()
	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"status"}, &stdout, &stderr, f.deps()); code != 3 {
		t.Fatalf("exit code = %d, want 3", code)
	}
}
