package servermain

import (
	"log/slog"
	"path/filepath"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// ContainerFactory and ContainerStarter are the exported names of the server's
// container seams, so the e2e harness can supply in-process test doubles.
type (
	ContainerFactory = containerFactory
	ContainerStarter = containerStarter
)

// Server is the exported name of the running server type (M7-01a). It is an
// alias so every existing internal reference keeps working, while external
// test packages can name *servermain.Server.
type Server = server

// dirs.go resolves the server's data directories: a per-server override from
// Config.Dirs wins, otherwise the package-level variable (which existing tests
// rewrite), otherwise the configured install path. Reading the globals at call
// time keeps the older unit tests that redirect them after newServer working,
// while the e2e harness sets Config.Dirs and never touches a global.

func firstDir(override, fallback string) string {
	if override != "" {
		return override
	}
	return fallback
}

func (s *server) tempDir() string {
	return firstDir(s.dirs.TempDir, tempDir)
}

func (s *server) packagesDir() string {
	return firstDir(s.dirs.PackagesDir, packagesDir)
}

func (s *server) grainsDir() string {
	return firstDir(s.dirs.GrainsDir, grainsDir)
}

func (s *server) backupsDir() string {
	return firstDir(s.dirs.BackupsDir, backupsDir)
}

func (s *server) avatarsDir() string {
	return firstDir(s.dirs.AvatarsDir, avatarsDir)
}

func (s *server) orgsDir() string {
	return firstDir(s.dirs.OrgsDir, orgsDir)
}

func (s *server) indexDir() string {
	return firstDir(s.dirs.IndexDir, indexDir)
}

func (s *server) demoSandstormDir() string {
	return firstDir(s.dirs.DemoSandstormDir, demoSandstormDir)
}

func (s *server) mailDir() string {
	return firstDir(s.dirs.MailDir, mailDir)
}

// grainSandboxDir returns the grain's writable /var directory on the host.
func (s *server) grainSandboxDir(grainID types.GrainID) string {
	return filepath.Join(s.grainsDir(), string(grainID), "sandbox")
}

// NewForTest constructs a server with the given configuration, database and
// session store, without reading the process environment (M7-01a). It is the
// constructor the e2e harness uses; production calls newServer the same way
// but builds its Config from settings. Config.Dirs makes the data directories
// per-server and therefore parallel-safe.
func NewForTest(cfg Config, lg *slog.Logger, db database.DB, store session.Store) *Server {
	return newServer(cfg, lg, db, store)
}

// SetContainerFactories replaces the container seams for this server
// (M7-01a). nil leaves the real sandbox in place. The e2e harness injects
// in-process test doubles, the same way the unit tests use the fields
// directly.
func (s *Server) SetContainerFactories(newContainer ContainerFactory, startContainer ContainerStarter) {
	s.state.With(func(st *serverState) {
		st.newContainer = newContainer
		st.startContainer = startContainer
	})
}
