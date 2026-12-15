package settings

import "testing"

// TestDiskQuotaSetting covers M6-05b R3: DISK_QUOTA_BYTES defaults to 1 GiB,
// accepts a positive byte count or "max", rejects malformed values, and is
// live-editable (not restart-required).
func TestDiskQuotaSetting(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(nil))
	if got := src.GetString("DISK_QUOTA_BYTES"); got != "1073741824" {
		t.Errorf("GetString(DISK_QUOTA_BYTES) = %q, want 1073741824", got)
	}
	for _, ok := range []string{"1", "1048576", "max"} {
		if err := Validate("DISK_QUOTA_BYTES", ok); err != nil {
			t.Errorf("Validate(DISK_QUOTA_BYTES, %q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"0", "-1", "lots"} {
		if err := Validate("DISK_QUOTA_BYTES", bad); err == nil {
			t.Errorf("Validate(DISK_QUOTA_BYTES, %q) = nil, want error", bad)
		}
	}
	if RestartRequired("DISK_QUOTA_BYTES") {
		t.Error("RestartRequired(DISK_QUOTA_BYTES) = true, want live-editable")
	}
}
