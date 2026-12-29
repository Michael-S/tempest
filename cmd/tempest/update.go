package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/tempest/internal/server/update"
)

// updateDeps holds the side-effecting collaborators of `tempest update` so
// the command can be tested without systemd, setcap(8), a real database or a
// live server.
type updateDeps struct {
	isTTY       func() bool
	stdin       io.Reader
	service     update.ServiceManager
	setCap      func(path, caps string) error
	backup      func(dest string, opts backup.Options) error
	healthCheck func(sandstormDir, envFile string) (func(context.Context) error, error)
}

func defaultUpdateDeps() updateDeps {
	return updateDeps{
		isTTY:   stdinIsTTY,
		stdin:   os.Stdin,
		service: systemdService{},
		setCap: func(path, caps string) error {
			cmd := exec.Command("setcap", caps, path)
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("setcap %s %s: %w", caps, path, err)
			}
			return nil
		},
		backup: func(dest string, opts backup.Options) error {
			// R2: the pre-update backup is database-only, taken in process
			// so no control socket is involved.
			opts.ExcludeGrains = true
			opts.StopGrains = false
			if _, err := backup.Backup(dest, opts); err != nil {
				return err
			}
			return nil
		},
		healthCheck: localHealthCheck,
	}
}

func stdinIsTTY() bool {
	return isTerminal(os.Stdin)
}

// isTerminal reports whether f is an interactive terminal. A character-device
// check is not enough: /dev/null is a character device too, and cron runs with
// stdin redirected there (R4).
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}

// updateRunningVersion reports the running binary's version for the update
// command. It is a variable so tests can act as a release build.
var updateRunningVersion = func() string { return readVersionInfo().Version }

// updateCommand implements `tempest update [flags]` (M5-05b R2-R4): verify the
// signed manifest, check the upgrade restrictions, back up the database, swap
// the versioned directory atomically, restart the service and roll back if the
// new version fails its health check.
func updateCommand(stdout, stderr io.Writer, args []string) int {
	return runUpdate(stdout, stderr, args, defaultUpdateDeps())
}

func runUpdate(stdout, stderr io.Writer, args []string, deps updateDeps) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	channelFlag := fs.String("channel", "", `release channel: "stable" (default) or "beta"`)
	manifestURL := fs.String("manifest-url", "", "URL of the signed release manifest (default $TEMPEST_MANIFEST_URL, then UPDATE_MANIFEST_URL)")
	checkOnly := fs.Bool("check-only", false, "same as check-update: report only and write nothing")
	yes := fs.Bool("yes", false, "apply without prompting (required when stdin is not a TTY)")
	allowMajor := fs.Bool("allow-major", false, "allow a major-version jump")
	prefix := fs.String("prefix", config.Prefix, "installation prefix (releases live in <prefix>/tempest-<version>)")
	sandstormDir := fs.String("sandstorm-dir", config.Localstatedir+"/sandstorm", "the server's data directory")
	envFile := fs.String("env-file", backup.DefaultEnvFile, "the service environment file read for the health-check address")
	healthURL := fs.String("health-url", "", "override the health-check URL (default: probe the server locally from its settings)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest update [--check-only] [--yes] [--allow-major] [--channel stable|beta] [--manifest-url URL]")
		return 2
	}
	channel, err := update.ResolveChannel(*channelFlag, installSetting("UPDATE_CHANNEL", *sandstormDir, *envFile))
	if err != nil {
		usageError(stderr, err.Error())
		return 2
	}

	// R3: update --check-only is check-update.
	if *checkOnly {
		return checkUpdateCommand(stdout, stderr, []string{
			"--channel", channel,
			"--manifest-url", *manifestURL,
			"--sandstorm-dir", *sandstormDir,
			"--env-file", *envFile,
		})
	}

	// R4: cron-safe. Never apply without --yes on a non-TTY stdin.
	if !*yes && !deps.isTTY() {
		fmt.Fprintln(stderr,
			"tempest: update: refusing to apply an update without --yes when stdin is not a TTY")
		return 1
	}

	rel, code := fetchVerifiedRelease(stderr, "update", channel, *manifestURL, *sandstormDir, *envFile)
	if code != 0 {
		return code
	}
	m := rel.Manifest
	printReleaseAudit(stdout, channel, rel)

	current := updateRunningVersion()
	report := update.Check(current, m)
	fmt.Fprintln(stdout, report.String())
	if !report.UpToDate && m.NotesURL != "" {
		fmt.Fprintf(stdout, "release notes: %s\n", m.NotesURL)
	}
	if report.UpToDate {
		return 0
	}
	if !report.CurrentKnown {
		fmt.Fprintf(stderr,
			"tempest: update: running version %q is not a release; refusing to apply an update\n", current)
		return 1
	}

	if !*yes {
		fmt.Fprintf(stdout, "Update from %s to %s? [y/N] ", current, m.Version)
		line, _ := bufio.NewReader(deps.stdin).ReadString('\n')
		if !confirmYes(line) {
			fmt.Fprintln(stderr, "tempest: update: cancelled")
			return 1
		}
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	logger.Info("starting update", "from", current, "to", m.Version)

	var healthCheck func(context.Context) error
	if *healthURL != "" {
		healthCheck, err = httpHealthCheck(*healthURL, "")
	} else {
		healthCheck, err = deps.healthCheck(*sandstormDir, *envFile)
	}
	if err != nil {
		fmt.Fprintf(stderr, "tempest: update: health check setup: %v\n", err)
		return 1
	}

	backupFn := deps.backup
	if backupFn == nil {
		backupFn = defaultUpdateDeps().backup
	}
	opts := update.ApplyOptions{
		Layout:         update.DefaultLayout(*prefix),
		Manifest:       m,
		CurrentVersion: current,
		AllowMajor:     *allowMajor,
		Service:        deps.service,
		HealthCheck:    healthCheck,
		Backup: func(dest string) error {
			bo := backup.DefaultOptions()
			bo.SandstormDir = *sandstormDir
			bo.DBPath = ""
			bo.GrainsDir = ""
			bo.PackagesDir = ""
			bo.EnvFile = *envFile
			bo.ExcludeGrains = true
			bo.StopGrains = false
			bo.Version = readVersionInfo().String()
			bo.Log = logger
			return backupFn(dest, bo)
		},
		BackupDir: filepath.Join(*sandstormDir, "backups"),
		SetCap:    deps.setCap,
		Log:       logger,
	}
	res, err := update.Apply(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: update: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Updated to %s; the previous version is kept as %s.old\n", res.NewVersion, res.OldVersion)
	if res.BackupPath != "" {
		fmt.Fprintf(stdout, "Pre-update database backup: %s\n", res.BackupPath)
	}
	fmt.Fprintln(stdout, "The tempest service was restarted and passed its health check.")
	return 0
}

func confirmYes(line string) bool {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// systemdService controls the tempest systemd unit. M5-05b supports systemd
// only: the updater refuses when no service manager is present rather than
// signalling an unrelated process tree (R5).
type systemdService struct{}

func (systemdService) Available() error {
	if fi, err := os.Stat("/run/systemd/system"); err != nil || !fi.IsDir() {
		return errors.New("systemd is not running on this system (no /run/systemd/system)")
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemctl not found (no service manager)")
	}
	return nil
}

func (systemdService) Stop() error  { return runSystemctl("stop") }
func (systemdService) Start() error { return runSystemctl("start") }

func runSystemctl(verb string) error {
	cmd := exec.Command("systemctl", verb, "tempest")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl %s tempest: %w", verb, err)
	}
	return nil
}

// httpHealthCheck builds a GET <url> probe (200 = healthy). host, when
// non-empty, overrides the Host header (so the request reaches the root host
// on a loopback address).
func httpHealthCheck(urlStr, host string) (func(context.Context) error, error) {
	u, err := url.Parse(urlStr)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid health-check URL %q: want an http(s) URL", urlStr)
	}
	if host == "" {
		host = u.Host
	}
	client := &http.Client{Timeout: 2 * time.Second}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
		if err != nil {
			return err
		}
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s: HTTP %s", urlStr, resp.Status)
		}
		return nil
	}, nil
}

// localHealthCheck derives the local /health probe from the service's
// effective settings (process env, the systemd env file, then the database
// settings, then schema defaults): the server listens on HTTP_PORT, and the
// probe sends Host: <BASE_URL host> so it reaches the root host on a loopback
// address (M5-05b decision 3).
func localHealthCheck(sandstormDir, envFile string) (func(context.Context) error, error) {
	envVals := readEnvFile(envFile)
	dbPath := filepath.Join(sandstormDir, "sandstorm.sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("reading the server database: %w", err)
	}
	sqlDB, err := database.OpenSQL(dbPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sqlDB.Close() }()
	db := database.OpenExistingSQL(sqlDB)
	// SettingNames is a read-only probe that fails cleanly when the file is
	// not a Tempest database; settings.Layered would otherwise exit the
	// process on a query error.
	if _, err := db.SettingNames(); err != nil {
		return nil, fmt.Errorf("reading settings from %s: %w", dbPath, err)
	}
	src := settings.NewLayeredWithEnv(func(name string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return envVals[name]
	}, db)
	baseURLStr := src.GetString("BASE_URL")
	base, err := url.Parse(baseURLStr)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return nil, fmt.Errorf("invalid BASE_URL %q in the server settings", baseURLStr)
	}
	port := src.GetString("HTTP_PORT")
	if port == "" {
		return nil, errors.New("HTTP_PORT is empty in the server settings")
	}
	addr := localProbeAddr(src.GetString("BIND_ADDRESS"))
	return httpHealthCheck("http://"+net.JoinHostPort(addr, port)+"/health", base.Host)
}

// localProbeAddr picks an address to dial for the local health probe from
// BIND_ADDRESS: the first entry, except that an empty or wildcard entry means
// loopback (127.0.0.1 for IPv4, ::1 for an IPv6 wildcard).
func localProbeAddr(bindAddress string) string {
	b := strings.TrimSpace(strings.Split(bindAddress, ",")[0])
	if b == "" {
		return "127.0.0.1"
	}
	b = strings.TrimSuffix(strings.TrimPrefix(b, "["), "]")
	if ip := net.ParseIP(b); ip != nil {
		if ip.IsUnspecified() {
			if ip.To4() == nil {
				return "::1"
			}
			return "127.0.0.1"
		}
		return b
	}
	return b
}

// readEnvFile parses a systemd EnvironmentFile (KEY=VALUE lines; "export " is
// tolerated, quotes around a value are stripped). A missing or unreadable file
// yields an empty map: the env file is optional for the unit
// (EnvironmentFile=-<path>).
func readEnvFile(path string) map[string]string {
	vals := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return vals
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if k != "" {
			vals[k] = v
		}
	}
	return vals
}
