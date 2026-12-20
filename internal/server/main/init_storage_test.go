package servermain

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"

	"zenhack.net/go/tempest/internal/config"
)

// TestConfigureTempDirOverridesUnwritableDefaults guards the service's
// ProtectSystem=strict layout: TMPDIR and SQLITE_TMPDIR from the inherited
// environment (or SQLite's built-in /tmp and /var/tmp defaults) are read-only,
// so configureTempDir must point both at config.TempDir.
func TestConfigureTempDirOverridesUnwritableDefaults(t *testing.T) {
	t.Setenv("TMPDIR", "/nonexistent")
	t.Setenv("SQLITE_TMPDIR", "/nonexistent")

	configureTempDir()

	assert.Equal(t, config.TempDir, os.Getenv("TMPDIR"))
	assert.Equal(t, config.TempDir, os.Getenv("SQLITE_TMPDIR"))
	assert.Equal(t, config.TempDir, os.TempDir())
}
