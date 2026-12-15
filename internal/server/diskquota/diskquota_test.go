package diskquota

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestValidateAndParseQuota covers R3's DISK_QUOTA_BYTES format: a positive
// byte count or "max", with zero and junk rejected.
func TestValidateAndParseQuota(t *testing.T) {
	for _, ok := range []string{"1", "1073741824", "max", " 2048 "} {
		assert.NoError(t, ValidateQuota(ok), "quota %q", ok)
	}
	for _, bad := range []string{"", "0", "-1", "lots", "1.5", "1 GiB", "MAX"} {
		assert.Error(t, ValidateQuota(bad), "quota %q should be rejected", bad)
	}

	limit, limited, err := ParseQuota("1073741824")
	require.NoError(t, err)
	assert.Equal(t, uint64(1073741824), limit)
	assert.True(t, limited)

	_, limited, err = ParseQuota("max")
	require.NoError(t, err)
	assert.False(t, limited, "\"max\" means no limit")
}

// TestOverQuota covers the over-quota predicate: usage at or above a finite
// limit is over; "max" is never over; zero usage under a limit is fine.
func TestOverQuota(t *testing.T) {
	assert.False(t, OverQuota(0, "1073741824"))
	assert.False(t, OverQuota(1073741823, "1073741824"))
	assert.True(t, OverQuota(1073741824, "1073741824"),
		"usage at the limit means the quota is exhausted")
	assert.True(t, OverQuota(1073741825, "1073741824"))
	assert.False(t, OverQuota(1<<60, "max"))
}

// TestMeasureDir covers the size walk: regular file sizes are summed, nested
// directories included, symlink targets not followed, and a missing root is
// os.ErrNotExist.
func TestMeasureDir(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a"), make([]byte, 100), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "sub", "deeper"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "sub", "b"), make([]byte, 250), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "sub", "deeper", "c"), make([]byte, 7), 0o600))
	// A symlink to a much larger file outside the tree must not be counted.
	outside := filepath.Join(t.TempDir(), "big")
	require.NoError(t, os.WriteFile(outside, make([]byte, 5000), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))

	used, err := MeasureDir(root)
	require.NoError(t, err)
	assert.Equal(t, uint64(357), used)

	_, err = MeasureDir(filepath.Join(root, "missing"))
	assert.True(t, errors.Is(err, os.ErrNotExist), "missing root should report ErrNotExist, got %v", err)
}

// TestDiskQuotaCheckInterval pins R2's five-minute tick.
func TestDiskQuotaCheckInterval(t *testing.T) {
	assert.Equal(t, 5*time.Minute, CheckInterval)
	assert.Equal(t, "1073741824", DefaultQuotaBytes)
}

// TestProjectQuotaEnabled covers the mountinfo parser: the mount containing
// the grain directory must carry prjquota (ext4) or pquota (XFS); a nested
// mount without it wins for paths under it; escaped spaces are decoded.
func TestProjectQuotaEnabled(t *testing.T) {
	mountinfo := `21 1 0:20 / / rw,relatime shared:1 - ext4 /dev/sda1 rw,seclabel,prjquota
22 21 0:21 / /var/lib/sandstorm/grains rw,relatime shared:2 - ext4 /dev/sdb1 rw,seclabel,prjquota
23 22 0:22 / /var/lib/sandstorm/grains/scratch rw,relatime shared:3 - tmpfs tmpfs rw
24 1 0:23 / /mnt/my\040data rw,relatime shared:4 - xfs /dev/sdc1 rw,pquota
25 1 0:24 / /mnt/plain rw,relatime shared:5 - ext4 /dev/sdd1 rw
`
	assert.True(t, projectQuotaEnabled(mountinfo, "/var/lib/sandstorm/grains/g1/sandbox"))
	assert.True(t, projectQuotaEnabled(mountinfo, "/var/lib/sandstorm/grains"))
	assert.False(t, projectQuotaEnabled(mountinfo, "/var/lib/sandstorm/grains/scratch/x"),
		"the nested mount without project quotas wins")
	assert.True(t, projectQuotaEnabled(mountinfo, "/mnt/my data/g1"),
		"escaped space in the mount point must be decoded")
	assert.False(t, projectQuotaEnabled(mountinfo, "/mnt/plain/x"))
	assert.True(t, projectQuotaEnabled(mountinfo, "/etc"), "the root mount has prjquota")
}
