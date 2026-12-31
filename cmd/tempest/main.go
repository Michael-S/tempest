package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"

	servermain "zenhack.net/go/tempest/internal/server/main"
)

// buildDate is the UTC timestamp of the build, stamped by internal/make via
// -ldflags "-X main.buildDate=..." (M5-05a R3). "unknown" outside that path.
var buildDate = "unknown"

// versionInfo is the running build's version, commit and build date, reported
// by `tempest version` (plain text) and `tempest version --json` (R3).
type versionInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"buildDate"`
	// Dirty marks a build from a modified working tree; it only affects the
	// plain-text rendering.
	Dirty bool `json:"-"`
}

// String renders the historical plain-text form: "1.2.3 (abc123456789, dirty)"
// or "dev" when built without module/VCS information.
func (v versionInfo) String() string {
	version := v.Version
	if version == "" {
		version = "dev"
	}
	if v.Commit == "" {
		return version
	}
	rev := v.Commit
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if v.Dirty {
		return version + " (" + rev + ", dirty)"
	}
	return version + " (" + rev + ")"
}

// cliDeps holds the side-effecting operations the CLI needs. They are
// injectable so dispatch can be tested without starting a server or invoking
// systemd.
type cliDeps struct {
	serve           func()
	migrate         func(stdout, stderr io.Writer, args []string) int
	backup          func(stdout, stderr io.Writer, args []string) int
	restore         func(stdout, stderr io.Writer, args []string) int
	checkUpdate     func(stdout, stderr io.Writer, args []string) int
	update          func(stdout, stderr io.Writer, args []string) int
	installBundle   func(stdout, stderr io.Writer, args []string) int
	uninstallBundle func(stdout, stderr io.Writer, args []string) int
	installPackage  func(stdout, stderr io.Writer, args []string) int
	importSnapshot  func(stdout, stderr io.Writer, args []string) int
	cert            func(stdout, stderr io.Writer, args []string) int
	stats           func(stdout, stderr io.Writer, args []string) int
	installService  func(stdout, stderr io.Writer, args []string) int
	lookPath        func(string) (string, error)
	systemdRunning  func() bool
	runCommand      func(stdout, stderr io.Writer, name string, args ...string) error
	// Service detection seams for tests (M17-27): an explicit init script
	// path, an OpenRC presence probe, a file-existence check, and the log file
	// `tempest logs` reads when journald is unavailable.
	initScriptPath string
	openrcRunning  func() bool
	fileExists     func(string) bool
	logFilePath    string
	version        versionInfo
}

func defaultDeps() cliDeps {
	return cliDeps{
		serve:           servermain.Main,
		migrate:         migrateCommand,
		backup:          backupCommand,
		restore:         restoreCommand,
		checkUpdate:     checkUpdateCommand,
		update:          updateCommand,
		installBundle:   installCommand,
		uninstallBundle: uninstallCommand,
		installPackage:  installPackageCommand,
		importSnapshot:  importCommand,
		cert:            certCommand,
		stats:           statsCommand,
		installService:  installServiceCommand,
		lookPath:        exec.LookPath,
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
		version: readVersionInfo(),
	}
}

const usageText = `Usage: tempest [command]

Runs the Tempest server when given no command.

Commands:
  serve          run the server in the foreground (default)
  start          start the tempest service
  stop           stop the tempest service
  restart        restart the tempest service
  status         show the tempest service status
  logs [-f]      show the service's journal or log file (--log-file PATH)
  install-service  write a systemd, sysvinit or OpenRC service definition (--type)
  version        print the Tempest version; --json adds commit and build date
  migrate        apply pending migrations; --dry-run lists them
  backup PATH    back up the server
  restore PATH   restore from a backup
  check-update   check for a newer release (--channel, --manifest-url)
  update         update to the newest release (--check-only, --yes, --allow-major)
  install        install a release bundle (--bundle PATH, --prefix DIR, --upgrade)
  uninstall      uninstall a bundle install (--purge, --yes, --prefix DIR)
  install-package FILE.spk  install an app package from a local file (offline installs)
  import         import a Sandstorm MongoDB snapshot (--snapshot-dir, --sqlite-path, --dry-run)
  stats [--format table|json|prometheus] [--control-socket PATH]  show the running server's resource usage
  cert self-signed  generate a self-signed certificate for testing
  cert show      show the stored certificate (subject, SANs, expiry, issuer)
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
		return serviceCommand(cmd, rest, stdout, stderr, deps)
	case "logs":
		return logsCommand(rest, stdout, stderr, deps)
	case "version":
		jsonOut := false
		switch {
		case len(rest) == 0:
		case len(rest) == 1 && rest[0] == "--json":
			jsonOut = true
		default:
			usageError(stderr, "usage: tempest version [--json]")
			return 2
		}
		if jsonOut {
			buf, err := json.Marshal(deps.version)
			if err != nil {
				fmt.Fprintf(stderr, "tempest: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, string(buf))
			return 0
		}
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
	case "check-update":
		if deps.checkUpdate == nil {
			deps.checkUpdate = checkUpdateCommand
		}
		return deps.checkUpdate(stdout, stderr, rest)
	case "update":
		if deps.update == nil {
			deps.update = updateCommand
		}
		return deps.update(stdout, stderr, rest)
	case "install":
		if deps.installBundle == nil {
			deps.installBundle = installCommand
		}
		return deps.installBundle(stdout, stderr, rest)
	case "uninstall":
		if deps.uninstallBundle == nil {
			deps.uninstallBundle = uninstallCommand
		}
		return deps.uninstallBundle(stdout, stderr, rest)
	case "install-package":
		if deps.installPackage == nil {
			deps.installPackage = installPackageCommand
		}
		return deps.installPackage(stdout, stderr, rest)
	case "import":
		if deps.importSnapshot == nil {
			deps.importSnapshot = importCommand
		}
		return deps.importSnapshot(stdout, stderr, rest)
	case "cert":
		if deps.cert == nil {
			deps.cert = certCommand
		}
		return deps.cert(stdout, stderr, rest)
	case "stats":
		if deps.stats == nil {
			deps.stats = statsCommand
		}
		return deps.stats(stdout, stderr, rest)
	case "install-service":
		if deps.installService == nil {
			deps.installService = installServiceCommand
		}
		return deps.installService(stdout, stderr, rest)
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

func serviceCommand(verb string, rest []string, stdout, stderr io.Writer, deps cliDeps) int {
	if len(rest) != 0 {
		usageError(stderr, verb+" takes no arguments")
		return 2
	}
	return selectService(deps).Run(verb, stdout, stderr, deps)
}

func logsCommand(rest []string, stdout, stderr io.Writer, deps cliDeps) int {
	follow := false
	logFile := ""
	for i := 0; i < len(rest); i++ {
		switch {
		case rest[i] == "-f":
			follow = true
		case rest[i] == "--log-file":
			if i+1 >= len(rest) {
				usageError(stderr, "usage: tempest logs [-f] [--log-file PATH]")
				return 2
			}
			i++
			logFile = rest[i]
		case strings.HasPrefix(rest[i], "--log-file="):
			logFile = strings.TrimPrefix(rest[i], "--log-file=")
		default:
			usageError(stderr, "usage: tempest logs [-f] [--log-file PATH]")
			return 2
		}
	}
	if logFile == "" {
		logFile = serviceLogFile(deps)
	}
	svc := selectService(deps)
	if svc.Kind() == serviceSystemd {
		if _, err := deps.lookPath("journalctl"); err == nil {
			args := []string{"-u", "tempest"}
			if follow {
				args = append(args, "-f")
			}
			if err := deps.runCommand(stdout, stderr, "journalctl", args...); err != nil {
				return commandExitCode(err)
			}
			return 0
		}
	}
	if err := tailLogFile(logFile, follow, stdout); err != nil {
		fmt.Fprintf(stderr, "tempest: logs: %v\n", err)
		return 1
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

// readVersionInfo collects the running build's version and VCS revision from
// the Go toolchain's embedded build info and the build date stamped via
// -ldflags. A source tree built without module/VCS information reports "dev".
func readVersionInfo() versionInfo {
	vi := versionInfo{Version: "dev", BuildDate: buildDate}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return vi
	}
	if info.Main.Version != "" && info.Main.Version != "(devel)" {
		vi.Version = info.Main.Version
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			vi.Commit = s.Value
		case "vcs.modified":
			vi.Dirty = s.Value == "true"
		}
	}
	return vi
}
