package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/bundle"
)

// serviceKind names the init system Tempest manages on this host (M17-27).
type serviceKind string

const (
	serviceSystemd  serviceKind = "systemd"
	serviceSysvinit serviceKind = "sysvinit"
	serviceOpenRC   serviceKind = "openrc"
	serviceNone     serviceKind = "none"
)

// initService is the service abstraction behind `tempest start|stop|restart|
// status|logs` (R1). The systemd implementation keeps the historical
// systemctl/journalctl behaviour; sysvinit and OpenRC run the configured
// service script (or rc-service when available); initNoService gives an
// actionable error when no supported init system is present.
type initService interface {
	Kind() serviceKind
	// Run dispatches one service verb (start, stop, restart, status) and
	// returns the process exit code.
	Run(verb string, stdout, stderr io.Writer, deps cliDeps) int
}

type initSystemdService struct{}

func (initSystemdService) Kind() serviceKind { return serviceSystemd }

func (initSystemdService) Run(verb string, stdout, stderr io.Writer, deps cliDeps) int {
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

type initSysvinitService struct {
	path string
}

func (initSysvinitService) Kind() serviceKind { return serviceSysvinit }

func (s initSysvinitService) Run(verb string, stdout, stderr io.Writer, deps cliDeps) int {
	return runServiceScript(s.path, verb, stdout, stderr, deps)
}

type initOpenRCService struct {
	path string
}

func (initOpenRCService) Kind() serviceKind { return serviceOpenRC }

func (s initOpenRCService) Run(verb string, stdout, stderr io.Writer, deps cliDeps) int {
	if _, err := deps.lookPath("rc-service"); err == nil {
		if err := deps.runCommand(stdout, stderr, "rc-service", "tempest", verb); err != nil {
			return commandExitCode(err)
		}
		return 0
	}
	return runServiceScript(s.path, verb, stdout, stderr, deps)
}

func runServiceScript(path, verb string, stdout, stderr io.Writer, deps cliDeps) int {
	if err := deps.runCommand(stdout, stderr, path, verb); err != nil {
		return commandExitCode(err)
	}
	return 0
}

type initNoService struct {
	systemdRunning bool
	initPath       string
}

func (initNoService) Kind() serviceKind { return serviceNone }

func (s initNoService) Run(verb string, stdout, stderr io.Writer, deps cliDeps) int {
	if s.systemdRunning {
		fmt.Fprintf(stderr, "tempest: %s: no supported init system found; install a service with `tempest install-service --type systemd|sysvinit|openrc`\n", verb)
		return 1
	}
	fmt.Fprintf(stderr, "tempest: %s: systemd is not running on this system (no /run/systemd/system) and no configured service script was found at %s; install one with `tempest install-service --type sysvinit` (or --type openrc)\n", verb, s.initPath)
	return 1
}

// serviceScriptPath returns the configured init script path. An explicit
// cliDeps.initScriptPath wins; otherwise /etc/init.d/tempest (the standard
// sysvinit and OpenRC location).
func serviceScriptPath(deps cliDeps) string {
	if deps.initScriptPath != "" {
		return deps.initScriptPath
	}
	return "/etc/init.d/tempest"
}

func serviceFileExists(deps cliDeps) func(string) bool {
	if deps.fileExists != nil {
		return deps.fileExists
	}
	return func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}
}

func serviceOpenRCRunning(deps cliDeps) bool {
	if deps.openrcRunning != nil {
		return deps.openrcRunning()
	}
	fi, err := os.Stat("/run/openrc")
	return err == nil && fi.IsDir()
}

// selectService chooses the host's init system: systemd when /run/systemd/system
// exists, otherwise a configured /etc/init.d/tempest script (OpenRC when
// /run/openrc exists, else sysvinit), otherwise initNoService.
func selectService(deps cliDeps) initService {
	running := deps.systemdRunning == nil || deps.systemdRunning()
	if running {
		return initSystemdService{}
	}
	script := serviceScriptPath(deps)
	if serviceFileExists(deps)(script) {
		if serviceOpenRCRunning(deps) {
			return initOpenRCService{path: script}
		}
		return initSysvinitService{path: script}
	}
	return initNoService{systemdRunning: false, initPath: script}
}

// serviceLogFile returns the bounded log file used by the non-systemd service
// templates (and read by `tempest logs` when journald is unavailable).
func serviceLogFile(deps cliDeps) string {
	if deps.logFilePath != "" {
		return deps.logFilePath
	}
	if p := os.Getenv("TEMPEST_LOG_FILE"); p != "" {
		return p
	}
	return filepath.Join(config.Prefix, "var", "sandstorm", "tempest.log")
}

// maxLogTailBytes bounds how much of a non-journald service log `tempest logs`
// reads, so a large log file does not dump unbounded output.
const maxLogTailBytes = 64 * 1024

// tailLogFile prints at most the last maxLogTailBytes of path. With follow it
// keeps printing appended bytes until writing fails or the process is
// interrupted.
func tailLogFile(path string, follow bool, out io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("reading service log %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	size := fi.Size()
	start := int64(0)
	if size > maxLogTailBytes {
		start = size - maxLogTailBytes
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	if start > 0 {
		// Skip the partial first line so the tail starts on a line boundary.
		var skip [1]byte
		for {
			n, err := f.Read(skip[:])
			if err != nil {
				return err
			}
			if n == 1 && skip[0] == '\n' {
				break
			}
		}
	}
	buf := make([]byte, 32*1024)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			if !follow {
				return nil
			}
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if err != nil {
			return err
		}
	}
}

// installServiceCommand implements `tempest install-service --type
// systemd|sysvinit|openrc` (R3). It writes the selected service template for
// the configured prefix and records the path in <prefix>/service-install.json
// so `tempest uninstall` removes only a service file this tool owns.
func installServiceCommand(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("install-service", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kind := fs.String("type", "systemd", "service type: systemd, sysvinit or openrc")
	prefix := fs.String("prefix", config.Prefix, "installation prefix")
	systemdDir := fs.String("systemd-dir", "/etc/systemd/system", "systemd unit directory")
	initDir := fs.String("init-dir", "/etc/init.d", "sysvinit/OpenRC script directory")
	userName := fs.String("user", "sandstorm", "service user")
	groupName := fs.String("group", "sandstorm", "service group")
	logFile := fs.String("log-file", "", "bounded log file path for sysvinit/OpenRC (default <prefix>/var/sandstorm/tempest.log)")
	force := fs.Bool("force", false, "overwrite an existing service file that Tempest does not own")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest install-service --type systemd|sysvinit|openrc [--prefix DIR] [--systemd-dir DIR] [--init-dir DIR] [--user USER] [--group GROUP] [--log-file PATH] [--force]")
		return 2
	}
	switch *kind {
	case string(serviceSystemd), string(serviceSysvinit), string(serviceOpenRC):
	default:
		usageError(stderr, "install-service: --type must be systemd, sysvinit or openrc")
		return 2
	}

	cleanPrefix := filepath.Clean(*prefix)
	bindir := filepath.Join(cleanPrefix, "bin")
	localstatedir := filepath.Join(cleanPrefix, "var")
	tempDir := filepath.Join(cleanPrefix, "tmp")
	envFile := filepath.Join(cleanPrefix, "tempest.conf")
	logPath := *logFile
	if logPath == "" {
		logPath = filepath.Join(localstatedir, "sandstorm", "tempest.log")
	}

	var target string
	var mode os.FileMode = 0644
	switch *kind {
	case string(serviceSystemd):
		target = filepath.Join(*systemdDir, "tempest.service")
	case string(serviceSysvinit), string(serviceOpenRC):
		target = filepath.Join(*initDir, "tempest")
		mode = 0755
	}
	target = filepath.Clean(target)

	content, ok := bundle.RenderServiceTemplate(*kind, bundle.ServiceConfig{
		User:          *userName,
		Group:         *groupName,
		Bindir:        bindir,
		Localstatedir: localstatedir,
		TempDir:       tempDir,
		EnvFile:       envFile,
		LogFile:       logPath,
	})
	if !ok {
		fmt.Fprintf(stderr, "tempest: install-service: unknown service type %q\n", *kind)
		return 2
	}

	own, err := bundle.ReadServiceOwnership(cleanPrefix)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: install-service: %v\n", err)
		return 1
	}
	owned := false
	for _, p := range own.ServicePaths {
		if filepath.Clean(p) == target {
			owned = true
			break
		}
	}
	if _, err := os.Stat(target); err == nil && !owned && !*force {
		fmt.Fprintf(stderr, "tempest: install-service: %s already exists and is not owned by Tempest (use --force to overwrite)\n", target)
		return 1
	} else if err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(stderr, "tempest: install-service: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		fmt.Fprintf(stderr, "tempest: install-service: %v\n", err)
		return 1
	}
	if err := os.WriteFile(target, []byte(content), mode); err != nil {
		fmt.Fprintf(stderr, "tempest: install-service: %v\n", err)
		return 1
	}
	if err := os.Chmod(target, mode); err != nil {
		fmt.Fprintf(stderr, "tempest: install-service: %v\n", err)
		return 1
	}
	if err := bundle.RecordServicePath(cleanPrefix, *kind, target); err != nil {
		fmt.Fprintf(stderr, "tempest: install-service: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Installed %s service at %s\n", *kind, target)
	switch *kind {
	case string(serviceSystemd):
		fmt.Fprintln(stdout, "run 'systemctl daemon-reload && systemctl enable --now tempest' to start the service")
	case string(serviceSysvinit):
		fmt.Fprintf(stdout, "run 'update-rc.d tempest defaults && service tempest start' to start the service (logs: %s)\n", logPath)
	case string(serviceOpenRC):
		fmt.Fprintf(stdout, "run 'rc-update add tempest default && rc-service tempest start' to start the service (logs: %s)\n", logPath)
	}
	return 0
}
