// Package container manages spawning containers/sandboxes
package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	"golang.org/x/sys/unix"
	"log/slog"

	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/capnplimit"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/diskquota"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/util"
	"zenhack.net/go/util/exn"
)

// sandboxLauncherPath returns the tempest-sandbox-launcher executable. The
// binaries live together in the versioned release directory
// (<prefix>/tempest-<version>/), so the launcher is a sibling of the running
// tempest binary. The <prefix>/latest fallback covers a binary run outside that
// layout (tests, _build).
func sandboxLauncherPath() string {
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "tempest-sandbox-launcher")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return config.Prefix + "/latest/tempest-sandbox-launcher"
}

// ApplyProjectQuota assigns a filesystem project quota id and hard quota
// limit to a grain's sandbox directory (M6-05b R1) by invoking the sandbox
// launcher in its --assign-project helper mode. Only the launcher carries
// CAP_SYS_ADMIN (file capabilities), so the unprivileged server cannot do the
// project-quota syscalls itself. recursive tags existing entries under dir as
// well (needed the first time a directory is assigned, e.g. restored or
// imported data); pass false to only update the directory and its quota limit.
func ApplyProjectQuota(dir string, projid uint32, quota string, recursive bool) error {
	if projid == 0 {
		return errors.New("project id must be positive")
	}
	if err := diskquota.ValidateQuota(quota); err != nil {
		return err
	}
	args := []string{"--assign-project", dir, strconv.FormatUint(uint64(projid), 10), quota}
	if recursive {
		args = append(args, "--recursive")
	}
	cmd := exec.Command(sandboxLauncherPath(), args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("assign-project %s: %w: %s", dir, err, string(out))
	}
	return nil
}

// A Container is a reference to a running container/sandboxed grain.
type Container struct {
	Bootstrap capnp.Client       // Bootstrap interface for the Container.
	pid       int                // Host-visible pid of the grain's init process.
	cancel    context.CancelFunc // cancel causes the container to shut down.
	exited    <-chan struct{}    // closed when the container has exited.
	oomKills  *uint64            // memory.events oom_kill count read on exit.
}

// CgroupOOMKills returns the memory.events oom_kill count the supervisor read
// when the container exited (M6-05a R3). It is meaningful only after Wait
// returns; zero means no OOM kill was recorded (or cgroup v2 was unavailable).
func (c Container) CgroupOOMKills() uint64 {
	if c.oomKills == nil {
		return 0
	}
	return *c.oomKills
}

// Pid returns the host-visible pid of the grain's init process (pid 1 inside
// the grain's pid namespace). It is 0 for containers not started by us, such
// as the test doubles that stand in for a sandbox.
func (c Container) Pid() int { return c.pid }

// Kill forcably shuts down the container. (Note: we do not provide a way
// to ask nicely via SIGTERM or such; apps are expected to be crash-only
// software).
//
// Does not wait for shutdown to complete; see Wait().
//
// Kill is safe on the zero value and on test doubles, which have no process
// to signal (see the Pid field): there may be no bootstrap client and no
// cancel func.
func (c Container) Kill() {
	if c.Bootstrap.IsValid() {
		c.Bootstrap.Release()
	}
	if c.cancel != nil {
		c.cancel()
	}
}

// Wait blocks until the container has shut down and then returns.
//
// Wait is safe on the zero value and on test doubles, which have no process to
// wait for: a nil exited channel means there is nothing to wait on.
func (c Container) Wait() {
	if c.exited == nil {
		return
	}
	<-c.exited
}

// NewTestContainer returns a Container that behaves like one started by us but
// without spawning a sandbox: Kill releases the bootstrap client and closes the
// exited channel Wait blocks on. Tests in other packages use it to exercise
// code that stops a container and waits for it to exit.
func NewTestContainer(bootstrap capnp.Client) Container {
	return NewTestContainerWithPid(bootstrap, 0)
}

// NewTestContainerWithPid is NewTestContainer with a caller-chosen synthetic
// pid (M7-01b). No process exists behind the test double, so the pid is only
// an identity handle that lets a test tell one container instance from another
// across a restart. It never reaches the OS.
func NewTestContainerWithPid(bootstrap capnp.Client, pid int) Container {
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(exited)
	}()
	return Container{
		Bootstrap: bootstrap,
		pid:       pid,
		cancel:    cancel,
		exited:    exited,
	}
}

// A Command specifies a task to start in a container.
type Command struct {
	Log *slog.Logger
	DB  database.DB

	// LogSink, if non-nil, receives the sandbox launcher's stdout and
	// stderr, which carry both the app's output and the launcher's own
	// startup failures. This is the per-grain debug log; nil means write
	// to the server's own stdout/stderr, as before.
	LogSink *logging.Ring

	// GrainID is the ID of the grain to start
	GrainID types.GrainID

	// Limits are the cgroup v2 limits passed to the sandbox launcher
	// (M6-05a). The zero value means the server defaults.
	Limits cgroup.Limits

	// Api will be provided to the grain as our bootstrap interface.
	Api grain.SandstormApi

	// OnBootstrap, if non-nil, is called with the container's bootstrap
	// client as soon as the RPC connection exists, before the app can make
	// its first call. It is how the caller records a MainView for the
	// bootstrap server to use.
	OnBootstrap func(capnp.Client)

	// OnCgroupExit, if non-nil, is called with the grain's final cgroup
	// usage just before the cgroup directory is removed as the container
	// exits (M9-03). It is called only when the usage is Available.
	OnCgroupExit func(grainID types.GrainID, usage cgroup.Usage)

	// Args will be passed to the grain agent as extra arguments.
	Args []string
}

// Start starts the container. It will shut down when ctx is canceled or
// Kill() is called.
func (cmd Command) Start(ctx context.Context) (Container, error) {
	cmd.Log.Info("Starting grain",
		"grainID", cmd.GrainID,
	)
	return exn.Try(func(throw exn.Thrower) Container {
		tx, err := cmd.DB.BeginTx(ctx)
		throw(err)
		defer tx.Rollback()
		pkgID, err := tx.GrainPackageID(cmd.GrainID)
		throw(err)
		throw(tx.Commit())
		ret, err := pkgCommand{
			Command: cmd,
			PkgID:   pkgID,
		}.Start(ctx)
		throw(err)
		return ret
	})
}

// pkgCommand is like Command, but it also includes the package ID, so looking that
// up in the database is unnecessary.
type pkgCommand struct {
	Command
	PkgID string
}

// Start is like Command.Start
func (cmd pkgCommand) Start(ctx context.Context) (ret Container, err error) {
	// See the comments at the top of sandbox-launcher.c for the details
	// of how the sandbox launcher is supposed to be used.
	var cancel context.CancelFunc
	ctx, cancel = context.WithCancel(ctx)
	// Release the context on every error path; the success path hands cancel
	// to the Container so Kill/Shutdown can use it.
	defer func() {
		if err != nil {
			cancel()
		}
	}()
	// RPC socket:
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		cmd.Api.Release()
		return Container{}, err
	}

	grainSock := os.NewFile(uintptr(fds[0]), "grain api socket")
	defer func() { _ = grainSock.Close() }()
	supervisorSock := os.NewFile(uintptr(fds[1]), "supervisor api socket")

	// Pipe to communicate the grain's PID:
	pidR, pidW, err := os.Pipe()
	if err != nil {
		_ = supervisorSock.Close()
		return Container{}, err
	}
	defer func() { _ = pidR.Close() }()

	limits := cmd.Limits
	defaults := cgroup.DefaultLimits()
	if limits.MemoryMax == "" {
		limits.MemoryMax = defaults.MemoryMax
	}
	if limits.CPUMax == "" {
		limits.CPUMax = defaults.CPUMax
	}
	if limits.PidsMax == "" {
		limits.PidsMax = defaults.PidsMax
	}
	args := append([]string{
		cmd.PkgID,
		string(cmd.GrainID),
		limits.MemoryMax,
		limits.CPUMax,
		limits.PidsMax,
	}, cmd.Args...)
	osCmd := exec.Command(
		sandboxLauncherPath(),
		args...,
	)
	// Tell the launcher the same cgroup base this process uses (a systemd
	// delegated unit cgroup, or the legacy fixed path outside systemd), so
	// the launcher and the supervisor always agree on the grain cgroup path.
	osCmd.Env = append(os.Environ(), "TEMPEST_CGROUP_BASE="+cgroup.BasePath)

	// Capture the launcher's output per grain. The launcher forwards the
	// app's stdout/stderr and prints its own startup failures, which is
	// exactly what a user needs when an app will not start. TEMPEST_LOG_STDIO
	// tees to the server's stdout as well; it is off by default because
	// that duplicates every line in `make dev`.
	if cmd.LogSink != nil {
		var stdout, stderr io.Writer
		stdout = cmd.LogSink.WriterFor("stdout")
		stderr = cmd.LogSink.WriterFor("stderr")
		if os.Getenv("TEMPEST_LOG_STDIO") == "1" {
			stdout = io.MultiWriter(stdout, os.Stdout)
			stderr = io.MultiWriter(stderr, os.Stderr)
		}
		osCmd.Stdout = stdout
		osCmd.Stderr = stderr
	} else {
		osCmd.Stdout = os.Stdout
		osCmd.Stderr = os.Stderr
	}

	osCmd.ExtraFiles = []*os.File{grainSock, pidW}
	err = osCmd.Start()
	_ = pidW.Close() // Close this now, so when the child closes it we hit EOF.
	if err != nil {
		cmd.Log.Error("Starting sandbox launcher failed",
			"error", err,
			"grainID", cmd.GrainID,
		)
		cmd.Api.Release()
		_ = supervisorSock.Close()
		return Container{}, err
	}
	cmd.Log.Debug("Started launcher process",
		"launcher-pid", osCmd.Process.Pid,
		"grainID", cmd.GrainID,
	)

	pidBuf, err := io.ReadAll(pidR)
	launcherPid := osCmd.Process.Pid
	if err != nil {
		cmd.Log.Error("Failed to read grain pid",
			"error", err,
			"read", string(pidBuf),
			"grainID", cmd.GrainID,
			"launcher-pid", launcherPid,
		)
		return Container{}, err
	}

	grainPid, err := strconv.Atoi(string(pidBuf))
	if err != nil {
		cmd.Log.Error("bug: sandbox-launcher returned invalid pid",
			"error", err,
			"grainID", cmd.GrainID,
			"launcher-pid", launcherPid,
			"bad-pid", strconv.Quote(string(pidBuf)),
		)
		_ = supervisorSock.Close()
		util.Chkfatal(osCmd.Process.Kill())
		util.Must(osCmd.Process.Wait())
		if err := cgroup.Remove(cmd.GrainID); err != nil {
			cmd.Log.Warn("cleaning up grain cgroup after failed start",
				"grainID", cmd.GrainID, "error", err)
		}
		return Container{}, err
	}
	grainProc, err := os.FindProcess(grainPid)
	util.Chkfatal(err) // Can't fail on unix
	cmd.Log.Debug("Started grain process",
		"grainID", cmd.GrainID,
		"packageId", cmd.PkgID,
		"launcher-pid", launcherPid,
		"grain-pid", grainPid,
	)
	// M6-06 R2: capnp-rpc messages in both directions (server -> grain and
	// grain -> server) are capped at 16 MiB with a 64 MiB traversal limit.
	trans := capnplimit.NewStreamTransport(supervisorSock)
	options := &rpc.Options{
		BootstrapClient: capnp.Client(cmd.Api),
	}
	conn := rpc.NewConn(trans, options)
	grainBootstrap := conn.Bootstrap(ctx)
	if cmd.OnBootstrap != nil {
		cmd.OnBootstrap(grainBootstrap)
	}
	exited := make(chan struct{})
	var oomKills uint64
	go func() {
		<-ctx.Done()
		// I(isd) don't see a sensible behavior if we fail to shut down the
		// container, so panic I guess.
		if err := grainProc.Kill(); err != nil {
			logging.Panic(cmd.Log, "Failed to kill grain",
				"error", err,
				"grainID", cmd.GrainID,
				"launcher-pid", launcherPid,
				"grain-pid", grainPid,
			)
		}
		cmd.Log.Debug("Killed grain",
			"pid", grainPid,
		)
		// osCmd.Wait, not Process.Wait: it also waits for the stdout and
		// stderr copiers, so every line the app printed is in the log ring
		// by the time the container is considered exited (Restart and
		// backup wait on this before reusing the sandbox directory), and it
		// closes the pipes those copiers read from.
		//
		// Exit status 2 is documented by c/sandbox-launcher.c as "the grain
		// agent exited" (normal exit or crash); it is not a launcher
		// failure. A signal-terminated init (the Kill path) exits 0; any
		// other failure still panics.
		if err := osCmd.Wait(); err != nil {
			if isGrainExitStatus(err) {
				cmd.Log.Debug("grain agent exited",
					"grainID", cmd.GrainID,
					"launcher-pid", launcherPid,
					"grain-pid", grainPid,
				)
			} else {
				logging.Panic(cmd.Log, "Failed to wait() on launcher",
					"error", err,
					"grainID", cmd.GrainID,
					"launcher-pid", launcherPid,
					"grain-pid", grainPid,
				)
			}
		}
		cmd.Log.Debug("Wait()ed for launcher",
			"pid", launcherPid,
		)
		oomKills = cmd.reportCgroupExit()
		<-conn.Done()
		close(exited)
	}()
	return Container{
		Bootstrap: grainBootstrap,
		pid:       grainPid,
		cancel:    cancel,
		exited:    exited,
		oomKills:  &oomKills,
	}, nil
}

// isGrainExitStatus reports whether err from osCmd.Wait is the launcher's
// documented exit status 2 ("the grain agent exited", normal exit or crash).
// That is a grain lifetime event, not a launcher failure (M6-06 R3); a
// signal-terminated init (the Kill path) exits 0, and any other status is
// still treated as a fatal launcher error.
func isGrainExitStatus(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 2
}

// reportCgroupExit reads the grain's final cgroup usage, logs its
// memory.events oom_kill counters, hands the usage to OnCgroupExit, and
// removes the cgroup directory after the launcher has exited (M6-05a R2/R3,
// M9-03 R3). It returns the oom_kill count for Container.CgroupOOMKills.
//
// The final usage must be captured before Remove destroys the directory. When
// ReadUsage cannot read the required files (for example a minimal fake cgroup
// that only has memory.events, or a concurrent removal), the events are read
// the old way through ReadOOMEvents so the OOM-kill reporting still works. A
// host without cgroup v2 has no directory: every step is a no-op.
func (cmd pkgCommand) reportCgroupExit() uint64 {
	var oomKills uint64
	var events map[string]uint64
	usage, usageErr := cgroup.ReadUsage(cmd.GrainID)
	if usageErr == nil && usage.Available {
		events = map[string]uint64{
			"oom_kill":       usage.MemoryEventsOOMKill,
			"oom_group_kill": usage.MemoryEventsOOMGroupKill,
		}
		if cmd.OnCgroupExit != nil {
			cmd.OnCgroupExit(cmd.GrainID, usage)
		}
	} else {
		var err error
		events, err = cgroup.ReadOOMEvents(cmd.GrainID)
		if err != nil {
			cmd.Log.Warn("reading grain cgroup memory.events",
				"grainID", cmd.GrainID, "error", err)
		}
	}
	if events != nil {
		oomKills = events["oom_kill"]
		if events["oom_kill"] > 0 || events["oom_group_kill"] > 0 {
			cmd.Log.Warn("grain killed by cgroup OOM policy",
				"grainID", cmd.GrainID,
				"oom_kill", events["oom_kill"],
				"oom_group_kill", events["oom_group_kill"],
			)
		} else {
			cmd.Log.Debug("grain exited with cgroup memory events",
				"grainID", cmd.GrainID,
				"oom_kill", events["oom_kill"],
				"oom_group_kill", events["oom_group_kill"],
			)
		}
	}
	if err := cgroup.Remove(cmd.GrainID); err != nil {
		cmd.Log.Warn("removing grain cgroup directory",
			"grainID", cmd.GrainID, "error", err)
	}
	return oomKills
}
