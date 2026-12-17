//go:build linux

package servermain

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/diskquota"
)

// testFsxattr mirrors linux/fs.h's struct fsxattr (5 u32 fields + 8 pad).
type testFsxattr struct {
	XFlags     uint32
	Extsize    uint32
	Nextents   uint32
	Projid     uint32
	Cowextsize uint32
	Pad        [8]byte
}

// fsIOCFSGetXattr is FS_IOC_FSGETXATTR (\_IOR('X', 31, struct fsxattr)).
const fsIOCFSGetXattr = 0x80000000 | (uint32(unsafe.Sizeof(testFsxattr{})) << 16) | (uint32('X') << 8) | 31

func projectIDOf(t *testing.T, path string) (projid, xflags uint32) {
	t.Helper()
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	require.NoError(t, err)
	defer func() { _ = unix.Close(fd) }()
	var attr testFsxattr
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd),
		uintptr(fsIOCFSGetXattr), uintptr(unsafe.Pointer(&attr))) //nolint:gosec // ioctl argument for the project-quota test
	require.Zero(t, int(errno), "FS_IOC_FSGETXATTR on %s: %v", path, errno)
	return attr.Projid, attr.XFlags
}

// TestProjectQuotaAssigned covers R1/R7's privileged part (skipped without the
// env gate and a quota-capable filesystem): the launcher's assign-project
// helper tags the directory with the project id and PROJINHERIT, files
// created inside inherit the id, and the kernel accepts the hard quota limit.
func TestProjectQuotaAssigned(t *testing.T) {
	requireSandboxEnvironment(t)
	if !diskquota.ProjectQuotaAvailable(config.GrainsDir) {
		t.Skipf("%s is not on a filesystem mounted with project quotas "+
			"(prjquota on ext4 / pquota on XFS); see doc/configure.md", config.GrainsDir)
	}
	dir, err := os.MkdirTemp(config.GrainsDir, "quota-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	require.NoError(t, container.ApplyProjectQuota(dir, 4242, "1048576", true))
	projid, xflags := projectIDOf(t, dir)
	assert.Equal(t, uint32(4242), projid, "the directory must carry the project id")
	assert.NotZero(t, xflags&0x200, "FS_XFLAG_PROJINHERIT must be set on the directory")

	// A file created inside inherits the project id.
	inherited := filepath.Join(dir, "inherited")
	require.NoError(t, os.WriteFile(inherited, []byte("x"), 0o600))
	projid, _ = projectIDOf(t, inherited)
	assert.Equal(t, uint32(4242), projid,
		"new files must inherit the directory's project id")

	// Updating the limit (non-recursive) and "max" (unlimited) also succeed.
	require.NoError(t, container.ApplyProjectQuota(dir, 4242, "max", false))
	projid, _ = projectIDOf(t, dir)
	assert.Equal(t, uint32(4242), projid, "a limit update must not disturb the project id")
}
