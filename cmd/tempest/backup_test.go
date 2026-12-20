package main

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// newCLITestEnv creates a minimal installation layout: an empty (but
// initialised) database, a data directory and an env file.
func newCLITestEnv(t *testing.T) (sandstormDir, envFile, archive string) {
	t.Helper()
	root := t.TempDir()
	sandstormDir = filepath.Join(root, "sandstorm")
	require.NoError(t, os.MkdirAll(sandstormDir, 0755))
	db, err := database.OpenPath(filepath.Join(sandstormDir, "sandstorm.sqlite3"))
	require.NoError(t, err)
	require.NoError(t, db.Close())
	envFile = filepath.Join(root, "etc", "env")
	require.NoError(t, os.MkdirAll(filepath.Dir(envFile), 0755))
	require.NoError(t, os.WriteFile(envFile, []byte("PORT=8080\n"), 0644))
	return sandstormDir, envFile, filepath.Join(root, "backup.tar.zst")
}

// TestBackupAndRestoreCommands runs the two subcommands end to end through
// their flag parsing, the same way an operator would.
func TestBackupAndRestoreCommands(t *testing.T) {
	stubServiceInactive(t)
	sandstormDir, envFile, archive := newCLITestEnv(t)

	var stdout, stderr bytes.Buffer
	code := backupCommand(&stdout, &stderr,
		[]string{"--sandstorm-dir", sandstormDir, "--env-file", envFile,
			"--stop-grains=false", archive})
	require.Equal(t, 0, code, stderr.String())
	require.FileExists(t, archive)
	require.Contains(t, stdout.String(), "0 grains")
	require.Contains(t, stdout.String(), "0 package(s)")
	require.Contains(t, stdout.String(), "keep it private")

	// A restore over the existing database is refused without --force.
	stdout.Reset()
	stderr.Reset()
	code = restoreCommand(&stdout, &stderr,
		[]string{"--sandstorm-dir", sandstormDir, "--env-file", envFile, archive})
	require.Equal(t, 1, code)
	require.Contains(t, stderr.String(), "--force")

	stdout.Reset()
	stderr.Reset()
	code = restoreCommand(&stdout, &stderr,
		[]string{"--sandstorm-dir", sandstormDir, "--env-file", envFile, "--force", archive})
	require.Equal(t, 0, code, stderr.String())
	require.Contains(t, stdout.String(), "Restored 0 grains")
	require.Contains(t, stdout.String(), "moved to")

	// The env file existed before the restore, so it was replaced.
	body, err := os.ReadFile(envFile)
	require.NoError(t, err)
	require.Equal(t, "PORT=8080\n", string(body))
}

// stubServiceInactive keeps command tests hermetic when the real tempest
// systemd unit happens to be running on the test host.
func stubServiceInactive(t *testing.T) {
	t.Helper()
	prev := serviceIsActive
	serviceIsActive = func() (bool, error) { return false, nil }
	t.Cleanup(func() { serviceIsActive = prev })
}

// TestRestoreCommandRefusesRunningService: restoring over a live server
// corrupts it, so the check happens before anything is extracted (Pitfalls).
func TestRestoreCommandRefusesRunningService(t *testing.T) {
	sandstormDir, envFile, archive := newCLITestEnv(t)
	require.FileExists(t, filepath.Join(sandstormDir, "sandstorm.sqlite3"))

	prev := serviceIsActive
	serviceIsActive = func() (bool, error) { return true, nil }
	t.Cleanup(func() { serviceIsActive = prev })

	var stdout, stderr bytes.Buffer
	code := restoreCommand(&stdout, &stderr,
		[]string{"--sandstorm-dir", sandstormDir, "--env-file", envFile, "--force", archive})
	require.Equal(t, 1, code)
	require.Contains(t, stderr.String(), "service is running")
	require.Contains(t, stderr.String(), "tempest stop")
	// The live database is untouched, and no archive was needed.
	require.FileExists(t, filepath.Join(sandstormDir, "sandstorm.sqlite3"))
}

// TestBackupRestoreUsage covers the flag parser's obvious failures.
func TestBackupRestoreUsage(t *testing.T) {
	stubServiceInactive(t)
	var stdout, stderr bytes.Buffer
	cases := map[string][]string{
		"no-argument":   {},
		"two-arguments": {"a", "b"},
		"unknown-flag":  {"--nope", "a"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			require.Equal(t, 2, backupCommand(&stdout, &stderr, args))
			stdout.Reset()
			stderr.Reset()
			require.Equal(t, 2, restoreCommand(&stdout, &stderr, args))
		})
	}

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 2, restoreCommand(&stdout, &stderr, []string{"--owner", "nonsense", "a"}))
}

// TestBackupRefusesStoppingWithoutServer: with the default --stop-grains and no
// control socket, the CLI warns loudly and copies live data rather than
// failing (an offline backup has nothing to stop).
func TestBackupRefusesStoppingWithoutServer(t *testing.T) {
	sandstormDir, envFile, archive := newCLITestEnv(t)
	var stdout, stderr bytes.Buffer
	code := backupCommand(&stdout, &stderr,
		[]string{"--sandstorm-dir", sandstormDir, "--env-file", envFile,
			"--control-socket", filepath.Join(t.TempDir(), "missing.sock"), archive})
	require.Equal(t, 0, code, stderr.String())
	require.Contains(t, stderr.String(), "no running tempest server")
	require.Contains(t, stderr.String(), "may be inconsistent")
	require.FileExists(t, archive)
}

// TestControlStopper sends commands over a fake control socket and checks the
// wire form the server expects.
func TestControlStopper(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.sock")
	ln, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()

	requests := make(chan string, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				line, _ := bufio.NewReader(conn).ReadString('\n')
				requests <- strings.TrimSpace(line)
				if strings.HasPrefix(strings.TrimSpace(line), "stop-grain grainB") {
					fmt.Fprintln(conn, "error: unknown command")
					return
				}
				fmt.Fprintln(conn, "ok")
			}(conn)
		}
	}()

	stopper, err := openControlStopper(path)
	require.NoError(t, err)
	require.Equal(t, "ping", <-requests)

	require.NoError(t, stopper.StopGrain(types.GrainID("grainA")))
	require.Equal(t, "stop-grain grainA", <-requests)

	// An error reply is reported, not swallowed: the backup must not copy a
	// grain the server refused to stop.
	err = stopper.StopGrain(types.GrainID("grainB"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "refused to stop grain grainB")
}

// TestOpenControlStopperRequiresServer: a socket nobody listens on is an error
// the caller can fall back from.
func TestOpenControlStopperRequiresServer(t *testing.T) {
	_, err := openControlStopper(filepath.Join(t.TempDir(), "missing.sock"))
	require.Error(t, err)
	require.True(t, os.IsNotExist(err) || strings.Contains(err.Error(), "connect"),
		"unexpected error: %v", err)
}

// TestParseOwner accepts numeric ids and names.
func TestParseOwner(t *testing.T) {
	uid, gid, err := parseOwner("0:0")
	require.NoError(t, err)
	require.Equal(t, 0, uid)
	require.Equal(t, 0, gid)

	// The current user always exists; its name must resolve to its id.
	current := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	uid, gid, err = parseOwner(current)
	require.NoError(t, err)
	require.Equal(t, os.Getuid(), uid)
	require.Equal(t, os.Getgid(), gid)

	_, _, err = parseOwner("nobody:nosuchgroup-xyz")
	require.Error(t, err)
	_, _, err = parseOwner("nocolon")
	require.Error(t, err)
}

// TestHumanBytes is a small unit check for the summary line.
func TestHumanBytes(t *testing.T) {
	require.Equal(t, "512 B", humanBytes(512))
	require.Equal(t, "1.0 KiB", humanBytes(1024))
	require.Equal(t, "1.5 MiB", humanBytes(1024*1024*3/2))
	require.Equal(t, "2.0 GiB", humanBytes(2*1024*1024*1024))
}
