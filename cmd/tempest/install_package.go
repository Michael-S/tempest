package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	servermain "zenhack.net/go/tempest/internal/server/main"
)

// installPackageCommand implements `tempest install-package [flags] FILE.spk`
// (M5-07 R7): install an app package from a local file, for an air-gapped or
// offline server. With no owner flags it installs globally (visible to every
// account); --account installs privately for one account id.
func installPackageCommand(stdout, stderr io.Writer, args []string) int {
	sandstormDir := filepath.Join(config.Localstatedir, "sandstorm")
	var (
		global      bool
		account     string
		dbPath      string
		packagesDir string
		tempDir     = config.TempDir
	)
	fs := flag.NewFlagSet("install-package", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&global, "global", false, "install for every account (the default)")
	fs.StringVar(&account, "account", "", "install privately for this account id")
	fs.StringVar(&sandstormDir, "sandstorm-dir", sandstormDir, "the server's data directory")
	fs.StringVar(&dbPath, "db", "", "database path (default <sandstorm-dir>/sandstorm.sqlite3)")
	fs.StringVar(&packagesDir, "packages-dir", "", "apps directory (default <sandstorm-dir>/apps)")
	fs.StringVar(&tempDir, "temp-dir", tempDir, "unpack scratch directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		usageError(stderr, "usage: tempest install-package [--global | --account ID] [--sandstorm-dir DIR] FILE.spk")
		return 2
	}
	if global && account != "" {
		usageError(stderr, "install-package: --global and --account are mutually exclusive")
		return 2
	}
	if dbPath == "" {
		dbPath = filepath.Join(sandstormDir, "sandstorm.sqlite3")
	}
	if packagesDir == "" {
		packagesDir = filepath.Join(sandstormDir, "apps")
	}
	if _, err := os.Stat(fs.Arg(0)); err != nil {
		fmt.Fprintf(stderr, "tempest: install-package: %v\n", err)
		return 1
	}
	db, err := database.OpenPath(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: install-package: opening database: %v\n", err)
		return 1
	}
	defer func() { _ = db.Close() }()
	owner := types.AccountID(account)
	id, err := servermain.InstallPackageFile(db, fs.Arg(0), tempDir, packagesDir, owner)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: install-package: %v\n", err)
		return 1
	}
	scope := "globally"
	if owner != "" {
		scope = "for account " + string(owner)
	}
	fmt.Fprintf(stdout, "Installed package %s %s\n", id, scope)
	return 0
}
