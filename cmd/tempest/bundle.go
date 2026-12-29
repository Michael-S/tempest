package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/bundle"
	"zenhack.net/go/tempest/internal/server/update"
)

// bundleDeps holds the side-effecting collaborators of `tempest install` and
// `tempest uninstall` so they can be tested against a temp prefix without
// systemd, setcap, a real database or a live server.
type bundleDeps struct {
	service     update.ServiceManager
	setCap      func(path, caps string) error
	backup      func(dest string, opts backup.Options) error
	healthCheck func(sandstormDir, envFile string) (func(context.Context) error, error)
}

func defaultBundleDeps() bundleDeps {
	ud := defaultUpdateDeps()
	return bundleDeps{
		service:     ud.service,
		backup:      ud.backup,
		healthCheck: ud.healthCheck,
	}
}

// installCommand implements `tempest install --bundle PATH ...` (M17-26).
func installCommand(stdout, stderr io.Writer, args []string) int {
	return runInstall(stdout, stderr, args, defaultBundleDeps())
}

func runInstall(stdout, stderr io.Writer, args []string, deps bundleDeps) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bundlePath := fs.String("bundle", "", "path to the signed release bundle (.tar.zst)")
	manifestPath := fs.String("manifest", "", "path to the bundle manifest (default: sibling tempest-<version>-bundle.json)")
	prefix := fs.String("prefix", config.Prefix, "installation prefix")
	systemdDir := fs.String("systemd-dir", "/etc/systemd/system", "systemd unit directory")
	userName := fs.String("user", "sandstorm", "service user")
	groupName := fs.String("group", "sandstorm", "service group")
	force := fs.Bool("force", false, "overwrite an existing systemd unit")
	upgrade := fs.Bool("upgrade", false, "upgrade an existing installation in place")
	yes := fs.Bool("yes", false, "apply without prompting")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *bundlePath == "" {
		usageError(stderr, "usage: tempest install --bundle PATH [--manifest FILE] [--prefix DIR] [--systemd-dir DIR] [--user USER] [--group GROUP] [--force] [--upgrade] [--yes]")
		return 2
	}

	key, err := update.ReleaseKey()
	if err != nil {
		fmt.Fprintf(stderr, "tempest: install: %v\n", err)
		return 1
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	sandstormDir := filepath.Join(*prefix, "var", "sandstorm")
	envFile := filepath.Join(*prefix, "tempest.conf")

	var once sync.Once
	var hc func(context.Context) error
	var hcErr error
	healthCheck := func(ctx context.Context) error {
		once.Do(func() {
			if deps.healthCheck == nil {
				hc, hcErr = localHealthCheck(sandstormDir, envFile)
				return
			}
			hc, hcErr = deps.healthCheck(sandstormDir, envFile)
		})
		if hcErr != nil {
			return hcErr
		}
		return hc(ctx)
	}
	backupFn := deps.backup
	if backupFn == nil {
		backupFn = defaultUpdateDeps().backup
	}
	backupCb := func(dest string) error {
		bo := backup.DefaultOptions()
		bo.SandstormDir = sandstormDir
		bo.DBPath = ""
		bo.GrainsDir = ""
		bo.PackagesDir = ""
		bo.EnvFile = envFile
		bo.ExcludeGrains = true
		bo.StopGrains = false
		bo.Version = readVersionInfo().String()
		bo.Log = logger
		return backupFn(dest, bo)
	}
	setCap := deps.setCap
	if setCap == nil {
		if os.Geteuid() == 0 {
			setCap = defaultUpdateDeps().setCap
		} else {
			setCap = func(path, caps string) error {
				fmt.Fprintf(stderr, "tempest: install: warning: not root; skipping %s on %s\n", caps, path)
				return nil
			}
		}
	}

	res, err := bundle.Install(context.Background(), bundle.InstallOptions{
		BundlePath:    *bundlePath,
		ManifestPath:  *manifestPath,
		Key:           key,
		Prefix:        *prefix,
		Bindir:        filepath.Join(*prefix, "bin"),
		Localstatedir: filepath.Join(*prefix, "var"),
		TempDir:       filepath.Join(*prefix, "tmp"),
		EnvFile:       envFile,
		SystemdDir:    *systemdDir,
		User:          *userName,
		Group:         *groupName,
		Force:         *force,
		Upgrade:       *upgrade,
		Yes:           *yes,
		Service:       deps.service,
		HealthCheck:   healthCheck,
		Backup:        backupCb,
		BackupDir:     filepath.Join(sandstormDir, "backups"),
		SetCap:        setCap,
		Log:           logger,
		Stdout:        stdout,
	})
	if err != nil {
		if errors.Is(err, bundle.ErrNeedsUpgrade) {
			fmt.Fprintf(stderr, "tempest: install: %v\n", err)
			return 2
		}
		fmt.Fprintf(stderr, "tempest: install: %v\n", err)
		return 1
	}
	if res.Upgraded {
		fmt.Fprintf(stdout, "Updated to %s; the previous version is kept as %s.old\n", res.Version, res.OldVersion)
		if res.BackupPath != "" {
			fmt.Fprintf(stdout, "Pre-update database backup: %s\n", res.BackupPath)
		}
		fmt.Fprintln(stdout, "The tempest service was restarted and passed its health check.")
		return 0
	}
	fmt.Fprintf(stdout, "Installed Tempest %s under %s\n", res.Version, res.Prefix)
	if res.WroteUnit {
		fmt.Fprintf(stdout, "Installed systemd unit %s\n", res.UnitPath)
	} else if res.UnitPath != "" {
		fmt.Fprintf(stdout, "Preserved existing systemd unit %s (use --force to overwrite)\n", res.UnitPath)
	}
	fmt.Fprintln(stdout, "run 'systemctl daemon-reload && systemctl enable --now tempest' to start the service")
	return 0
}

// uninstallCommand implements `tempest uninstall [--purge] [--yes] [--prefix DIR]`.
func uninstallCommand(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	purge := fs.Bool("purge", false, "also delete <prefix>/var/sandstorm and <prefix>/tmp")
	yes := fs.Bool("yes", false, "uninstall without confirming, keeping user data")
	prefix := fs.String("prefix", config.Prefix, "installation prefix")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest uninstall [--purge] [--yes] [--prefix DIR]")
		return 2
	}
	res, err := bundle.Uninstall(bundle.UninstallOptions{
		Prefix: *prefix,
		Purge:  *purge,
		Yes:    *yes,
		Stdout: stdout,
	})
	if err != nil {
		fmt.Fprintf(stderr, "tempest: uninstall: %v\n", err)
		return 1
	}
	if len(res.Removed) > 0 {
		fmt.Fprintf(stdout, "removed Tempest from %s\n", *prefix)
	}
	return 0
}
