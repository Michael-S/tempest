package container

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestApplyProjectQuotaRejectsInvalidArgs covers M6-05b's argument checks:
// a zero project id and a malformed quota are refused before the launcher is
// invoked, so no privileged exec happens for bad input.
func TestApplyProjectQuotaRejectsInvalidArgs(t *testing.T) {
	dir := t.TempDir()
	assert.Error(t, ApplyProjectQuota(dir, 0, "1048576", false),
		"project id 0 is the filesystem default and must be refused")
	assert.Error(t, ApplyProjectQuota(dir, 1, "lots", false),
		"a malformed quota must be refused")
	assert.Error(t, ApplyProjectQuota(dir, 1, "0", false),
		"a zero quota must be refused")
}
