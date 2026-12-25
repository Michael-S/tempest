package servermain

import (
	"os"
	"path/filepath"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/util"
)

// Initializes directories needed at runtime
func initStorage() {
	// MkdirAll applies the same mode to every directory it creates. Create
	// the shared parents separately with 0755 so the unprivileged server
	// user can traverse them; otherwise creating <tempdir> with 0700 (as
	// part of TempDir) can lock the service out of its data directory if
	// the server was ever run as root before make install created them.
	util.Chkfatal(os.MkdirAll(filepath.Dir(config.TempDir), 0755))
	util.Chkfatal(os.MkdirAll(filepath.Dir(config.PackagesDir), 0755))
	util.Chkfatal(os.MkdirAll(config.TempDir, 0700))
	configureTempDir()
	util.Chkfatal(os.MkdirAll(config.PackagesDir, 0700))
	util.Chkfatal(os.MkdirAll(config.GrainsDir, 0700))
	util.Chkfatal(os.MkdirAll(config.BackupsDir, 0700))
	util.Chkfatal(os.MkdirAll(config.AvatarsDir, 0700))
	util.Chkfatal(os.MkdirAll(config.OrgsDir, 0700))
	util.Chkfatal(os.MkdirAll(config.MailDir, 0700))
}

// configureTempDir points the process's temporary directory, and SQLite's
// spill directory, at config.TempDir.
//
// The installed service runs with ProtectSystem=strict, so the root filesystem
// — including /tmp and /var/tmp — is read-only, and ReadWritePaths makes only
// <localstatedir>/sandstorm and <tempdir> writable. SQLite's default
// temp-directory search therefore finds no writable location, and any query
// large enough to spill (e.g. sorting package rows that include their
// manifests) fails with "disk I/O error: permission denied". SQLite checks
// SQLITE_TMPDIR and then TMPDIR before its built-in defaults, so setting both
// here keeps spill files inside the writable temp directory.
func configureTempDir() {
	util.Chkfatal(os.Setenv("TMPDIR", config.TempDir))
	util.Chkfatal(os.Setenv("SQLITE_TMPDIR", config.TempDir))
}
