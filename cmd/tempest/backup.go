package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/backup"
)

// serviceIsActive reports whether the tempest systemd unit is running. It is a
// variable so tests can answer without systemd.
var serviceIsActive = systemdServiceIsActive

// systemdServiceIsActive asks systemctl. Without systemd (a container, a
// foreground `make dev`) the answer is "not active": there is nothing else that
// could hold the database open.
func systemdServiceIsActive() (bool, error) {
	if fi, err := os.Stat("/run/systemd/system"); err != nil || !fi.IsDir() {
		return false, nil
	}
	err := exec.Command("systemctl", "is-active", "--quiet", "tempest").Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		// systemctl exits 3 for an inactive unit; anything it says other
		// than "active" is what we want to hear.
		return false, nil
	}
	return false, err
}

// backupCommand implements `tempest backup [flags] PATH` (M5-04).
func backupCommand(stdout, stderr io.Writer, args []string) int {
	opts := backup.DefaultOptions()
	var (
		stopGrains    bool
		excludeGrains bool
		pruneOrphans  bool
		pause         time.Duration
		controlSocket string
		sandstormDir  string
	)
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&stopGrains, "stop-grains", true,
		"stop each grain before copying its data; false copies live data and warns")
	fs.BoolVar(&excludeGrains, "exclude-grains", false,
		"skip all grain data: database and packages only")
	fs.BoolVar(&pruneOrphans, "prune-orphans", false,
		"skip apps/<package-id> directories with no database row")
	fs.DurationVar(&pause, "pause", 0,
		"wait this long between grains (e.g. 1s) to leave the server idle gaps")
	fs.StringVar(&controlSocket, "control-socket", config.ControlSocket,
		"the running server's control socket")
	fs.StringVar(&sandstormDir, "sandstorm-dir", opts.SandstormDir,
		"the server's data directory")
	fs.StringVar(&opts.EnvFile, "env-file", opts.EnvFile,
		"the env file to include in the archive")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		usageError(stderr, "usage: tempest backup [flags] PATH")
		return 2
	}
	dest := fs.Arg(0)

	if sandstormDir != opts.SandstormDir {
		opts.SandstormDir = sandstormDir
		opts.DBPath = ""
		opts.GrainsDir = ""
		opts.PackagesDir = ""
	}

	opts.Log = slog.New(slog.NewTextHandler(stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	opts.Version = readVersionInfo().String()
	opts.ExcludeGrains = excludeGrains
	opts.PruneOrphans = pruneOrphans
	opts.Pause = pause
	opts.StopGrains = stopGrains && !excludeGrains

	// M5-07 R3: hold the shared backup lock for the whole backup so a demo
	// reset cannot delete grains while they are being copied. The lock is
	// released on exit (and by the kernel if this process dies).
	lock, err := backup.AcquireLock(opts.SandstormDir)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: backup: %v\n", err)
		return 1
	}
	defer func() { _ = lock.Release() }()

	if opts.StopGrains {
		stopper, err := openControlStopper(controlSocket)
		if err != nil {
			// Falling back to a live copy is a real loss of consistency, so
			// say so; the operator can stop the service and rerun instead.
			fmt.Fprintf(stderr, "tempest: warning: %v\n", err)
			fmt.Fprintln(stderr,
				"tempest: warning: copying live data; the archive may be inconsistent. "+
					"Stop the service (tempest stop) and back up again for a consistent copy, "+
					"or pass --stop-grains=false to silence this.")
			// Nothing this process can stop is running, so the
			// consistent-copy attempt is off; the warning above already
			// told the operator what that costs.
			opts.StopGrains = false
		} else {
			opts.Stopper = stopper
		}
	}

	sum, err := backup.Backup(dest, opts)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: backup: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Backed up %s and %d package(s) (%d files, %s) to %s in %s\n",
		pluralGrains(sum.Grains),
		sum.Packages,
		sum.Files,
		humanBytes(sum.Bytes),
		sum.Archive,
		sum.Duration.Round(time.Millisecond),
	)
	if sum.SkippedOrphans > 0 {
		fmt.Fprintf(stdout, "Skipped %d orphaned package directory/directories\n", sum.SkippedOrphans)
	}
	fmt.Fprintln(stdout,
		"The archive contains the session key and every grain's data: keep it private (mode 0600).")
	return 0
}

// restoreCommand implements `tempest restore [flags] PATH` (M5-04).
func restoreCommand(stdout, stderr io.Writer, args []string) int {
	opts := backup.DefaultOptions()
	var (
		owner        string
		sandstormDir string
	)
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&opts.Force, "force", false,
		"replace an existing database (the old data is moved aside, not deleted)")
	fs.StringVar(&owner, "owner", "",
		"user:group that owns the restored tree (default: the account that owns the data being replaced)")
	fs.StringVar(&sandstormDir, "sandstorm-dir", opts.SandstormDir,
		"the server's data directory")
	fs.StringVar(&opts.EnvFile, "env-file", opts.EnvFile,
		"env file to write, when the target already has one")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		usageError(stderr, "usage: tempest restore [flags] PATH")
		return 2
	}
	archive := fs.Arg(0)

	if sandstormDir != opts.SandstormDir {
		opts.SandstormDir = sandstormDir
		opts.DBPath = ""
		opts.GrainsDir = ""
		opts.PackagesDir = ""
	}

	// Restoring over a running server corrupts it: the server holds the
	// database open and its containers are writing into the tree that is
	// about to be replaced. Even --force does not override this.
	active, err := serviceIsActive()
	if err != nil {
		fmt.Fprintf(stderr, "tempest: warning: cannot tell whether the service is running: %v\n", err)
	} else if active {
		fmt.Fprintln(stderr,
			"tempest: the tempest service is running; stop it first (tempest stop) and run restore again")
		return 1
	}

	if owner != "" {
		uid, gid, err := parseOwner(owner)
		if err != nil {
			fmt.Fprintf(stderr, "tempest: %v\n", err)
			return 2
		}
		opts.OwnerUID, opts.OwnerGID = uid, gid
	}

	opts.Log = slog.New(slog.NewTextHandler(stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	sum, err := backup.Restore(archive, opts)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: restore: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Restored %s and %d package(s) from %s in %s\n",
		pluralGrains(sum.Grains),
		sum.Packages,
		sum.Archive,
		sum.Duration.Round(time.Millisecond),
	)
	if sum.MovedAside != "" {
		fmt.Fprintf(stdout, "The previous data directory was moved to %s (delete it once the restore checks out)\n",
			sum.MovedAside)
	}
	if sum.Migrated {
		fmt.Fprintln(stdout, "The restored database was migrated to this release's schema.")
	}
	switch {
	case sum.EnvInstalled:
		fmt.Fprintf(stdout, "The env file was restored to %s\n", opts.EnvFile)
	case sum.StagedEnvPath != "":
		fmt.Fprintf(stdout,
			"The archive's env file was left at %s; copy it to %s if this server uses it\n",
			sum.StagedEnvPath, opts.EnvFile)
	}
	fmt.Fprintln(stdout, "Next: start the server (tempest start) and open a grain to check its data.")
	return 0
}

// pluralGrains renders "1 grain" / "3 grains".
func pluralGrains(n int) string {
	if n == 1 {
		return "1 grain"
	}
	return fmt.Sprintf("%d grains", n)
}

// humanBytes renders a byte count compactly.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value := float64(n)
	for _, suffix := range []string{"KiB", "MiB", "GiB", "TiB"} {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
	}
	return fmt.Sprintf("%.1f PiB", value/unit)
}

// parseOwner parses "user:group", where each half may be a name or a numeric
// id.
func parseOwner(spec string) (int, int, error) {
	userPart, groupPart, ok := strings.Cut(spec, ":")
	if !ok || userPart == "" || groupPart == "" {
		return 0, 0, fmt.Errorf("--owner takes user:group, got %q", spec)
	}
	uid, err := lookupID(userPart, false)
	if err != nil {
		return 0, 0, err
	}
	gid, err := lookupID(groupPart, true)
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}

func lookupID(name string, group bool) (int, error) {
	if id, err := strconv.Atoi(name); err == nil {
		if id < 0 {
			return 0, fmt.Errorf("%q is not a valid id", name)
		}
		return id, nil
	}
	if group {
		g, err := user.LookupGroup(name)
		if err != nil {
			return 0, fmt.Errorf("unknown group %q: %w", name, err)
		}
		return strconv.Atoi(g.Gid)
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, fmt.Errorf("unknown user %q: %w", name, err)
	}
	return strconv.Atoi(u.Uid)
}

// controlStopper implements backup.Stopper by asking the running server to stop
// a grain over the local control socket.
//
// The socket belongs to the server (M5-04): the CLI cannot stop a container
// itself, because the container and its launcher are children of the server.
type controlStopper struct {
	path string
	// replyWait bounds how long a stop may take. The server kills the
	// container, so this is a generous ceiling, not an expected wait.
	replyWait time.Duration
}

// openControlStopper connects to the server's control socket and proves the
// server answers before the backup starts.
func openControlStopper(path string) (controlStopper, error) {
	s := controlStopper{path: path, replyWait: 2 * time.Minute}
	reply, err := s.request("ping", 5*time.Second)
	if err != nil {
		return s, fmt.Errorf("no running tempest server on %s: %w", path, err)
	}
	if reply != "ok" {
		return s, fmt.Errorf("the server on %s refused a ping: %s", path, reply)
	}
	return s, nil
}

// StopGrain asks the server to stop one grain and waits for its reply.
func (s controlStopper) StopGrain(id types.GrainID) error {
	reply, err := s.request("stop-grain "+string(id), s.replyWait)
	if err != nil {
		return err
	}
	if reply != "ok" {
		return fmt.Errorf("the server refused to stop grain %s: %s", id, reply)
	}
	return nil
}

// request sends one line and returns the reply line.
func (s controlStopper) request(command string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("unix", s.path, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return "", err
	}
	if _, err := fmt.Fprintf(conn, "%s\n", command); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 4096)).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
