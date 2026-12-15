package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"

	servermain "zenhack.net/go/tempest/internal/server/main"
)

// cliDeps holds the side-effecting operations the CLI needs. They are
// injectable so dispatch can be tested without starting a server or invoking
// systemd.
type cliDeps struct {
	serve          func()
	migrate        func(stdout, stderr io.Writer, args []string) int
	backup         func(stdout, stderr io.Writer, args []string) int
	restore        func(stdout, stderr io.Writer, args []string) int
	lookPath       func(string) (string, error)
	systemdRunning func() bool
	runCommand     func(stdout, stderr io.Writer, name string, args ...string) error
	version        string
}

func defaultDeps() cliDeps {
	return cliDeps{
		serve:    servermain.Main,
		migrate:  migrateCommand,
		backup:   backupCommand,
		restore:  restoreCommand,
		lookPath: exec.LookPath,
		systemdRunning: func() bool {
			fi, err := os.Stat("/run/systemd/system")
			return err == nil && fi.IsDir()
		},
		runCommand: func(stdout, stderr io.Writer, name string, args ...string) error {
			cmd := exec.Command(name, args...)
			cmd.Stdin = os.Stdin
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			return cmd.Run()
		},
		version: buildVersion(),
	}
}

const usageText = `Usage: tempest [command]

Runs the Tempest server when given no command.

Commands:
  serve          run the server in the foreground (default)
  start          start the tempest systemd service
  stop           stop the tempest systemd service
  restart        restart the tempest systemd service
  status         show the tempest systemd service status
  logs [-f]      show the service's journal log
  version        print the Tempest version
  migrate        apply pending migrations; --dry-run lists them
  backup PATH    back up the server
  restore PATH   restore from a backup
  check-update   check for a newer release
  update         update to the newest release
  help           show this help
`

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr, defaultDeps()))
}

// runCLI dispatches a tempest command line and returns the process exit code.
// An empty command line keeps the historical behaviour of serving.
func runCLI(args []string, stdout, stderr io.Writer, deps cliDeps) int {
	if len(args) == 0 {
		deps.serve()
		return 0
	}

	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		if len(rest) != 0 {
			usageError(stderr, "serve takes no arguments")
			return 2
		}
		deps.serve()
		return 0
	case "start", "stop", "restart", "status":
		return systemctlCommand(cmd, rest, stdout, stderr, deps)
	case "logs":
		return logsCommand(rest, stdout, stderr, deps)
	case "version":
		fmt.Fprintf(stdout, "tempest %s\n", deps.version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "migrate":
		if deps.migrate == nil {
			deps.migrate = migrateCommand
		}
		return deps.migrate(stdout, stderr, rest)
	case "backup":
		if deps.backup == nil {
			deps.backup = backupCommand
		}
		return deps.backup(stdout, stderr, rest)
	case "restore":
		if deps.restore == nil {
			deps.restore = restoreCommand
		}
		return deps.restore(stdout, stderr, rest)
	case "check-update", "update":
		// These subcommands are specified by later M5 steps; the names are
		// reserved here so operators get a clear message instead of
		// "unknown command".
		fmt.Fprintf(stderr, "tempest: %q is not implemented yet\n", cmd)
		return 1
	default:
		fmt.Fprintf(stderr, "tempest: unknown command %q\n", cmd)
		fmt.Fprint(stderr, usageText)
		return 2
	}
}

func usageError(stderr io.Writer, msg string) {
	fmt.Fprintf(stderr, "tempest: %s\n", msg)
	fmt.Fprint(stderr, usageText)
}

func systemctlCommand(verb string, rest []string, stdout, stderr io.Writer, deps cliDeps) int {
	if len(rest) != 0 {
		usageError(stderr, verb+" takes no arguments")
		return 2
	}
	if _, err := deps.lookPath("systemctl"); err != nil {
		fmt.Fprintln(stderr, "tempest: systemd is not available: systemctl not found")
		return 1
	}
	if deps.systemdRunning != nil && !deps.systemdRunning() {
		fmt.Fprintln(stderr, "tempest: systemd is not running on this system (no /run/systemd/system)")
		return 1
	}
	if err := deps.runCommand(stdout, stderr, "systemctl", verb, "tempest"); err != nil {
		return commandExitCode(err)
	}
	return 0
}

func logsCommand(rest []string, stdout, stderr io.Writer, deps cliDeps) int {
	follow := false
	switch {
	case len(rest) == 0:
	case len(rest) == 1 && rest[0] == "-f":
		follow = true
	default:
		usageError(stderr, "usage: tempest logs [-f]")
		return 2
	}
	if _, err := deps.lookPath("journalctl"); err != nil {
		fmt.Fprintln(stderr, "tempest: journalctl not found (systemd is not available)")
		return 1
	}
	args := []string{"-u", "tempest"}
	if follow {
		args = append(args, "-f")
	}
	if err := deps.runCommand(stdout, stderr, "journalctl", args...); err != nil {
		return commandExitCode(err)
	}
	return 0
}

// commandExitCode preserves the child's exit status (systemctl status exits 3
// for an inactive service) and falls back to 1 for a non-exit error.
func commandExitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if code := exitErr.ExitCode(); code >= 0 {
			return code
		}
	}
	return 1
}

// buildVersion renders the module version and VCS revision embedded by the Go
// toolchain. A source tree built without module/VCS information reports
// "dev".
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	v := info.Main.Version
	if v == "" || v == "(devel)" {
		v = "dev"
	}
	rev := ""
	modified := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
			if len(rev) > 12 {
				rev = rev[:12]
			}
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	switch {
	case rev != "" && modified:
		v += " (" + rev + ", dirty)"
	case rev != "":
		v += " (" + rev + ")"
	}
	return v
}
