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
	// user can traverse them; otherwise creating <localstatedir>/tmp with
	// 0700 (as part of TempDir) can lock the service out of its own temp
	// directory if the server was ever run as root.
	util.Chkfatal(os.MkdirAll(filepath.Dir(config.TempDir), 0755))
	util.Chkfatal(os.MkdirAll(filepath.Dir(config.PackagesDir), 0755))
	util.Chkfatal(os.MkdirAll(config.TempDir, 0700))
	util.Chkfatal(os.MkdirAll(config.PackagesDir, 0700))
	util.Chkfatal(os.MkdirAll(config.GrainsDir, 0700))
	util.Chkfatal(os.MkdirAll(config.BackupsDir, 0700))
	util.Chkfatal(os.MkdirAll(config.AvatarsDir, 0700))
	util.Chkfatal(os.MkdirAll(config.OrgsDir, 0700))
}
