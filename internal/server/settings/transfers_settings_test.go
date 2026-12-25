package settings

import "testing"

// TestTransferSettings covers M17-08's transfer policy settings: defaults,
// validation of the numeric limits, and live-editability.
func TestTransferSettings(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(nil))
	for name, want := range map[string]string{
		"TRANSFERS_MAX_BYTES":     "2147483648",
		"TRANSFERS_MAX_ACTIVE":    "1",
		"TRANSFERS_ALLOWED_HOSTS": "",
	} {
		if got := src.GetString(name); got != want {
			t.Errorf("GetString(%q) = %q, want %q", name, got, want)
		}
	}
	if !src.GetBool("TRANSFERS_ENABLED") {
		t.Error("TRANSFERS_ENABLED default = false, want true")
	}
	if src.GetBool("TRANSFERS_ALLOW_PRIVATE") {
		t.Error("TRANSFERS_ALLOW_PRIVATE default = true, want false")
	}

	for _, ok := range []struct{ name, value string }{
		{"TRANSFERS_MAX_BYTES", ""},
		{"TRANSFERS_MAX_BYTES", "1048576"},
		{"TRANSFERS_MAX_ACTIVE", ""},
		{"TRANSFERS_MAX_ACTIVE", "3"},
		{"TRANSFERS_ALLOWED_HOSTS", "peer.example,other.example:8443"},
	} {
		if err := Validate(ok.name, ok.value); err != nil {
			t.Errorf("Validate(%q, %q) = %v, want nil", ok.name, ok.value, err)
		}
	}
	for _, bad := range []struct{ name, value string }{
		{"TRANSFERS_MAX_BYTES", "lots"},
		{"TRANSFERS_MAX_BYTES", "0"},
		{"TRANSFERS_MAX_ACTIVE", "many"},
		{"TRANSFERS_MAX_ACTIVE", "0"},
		{"TRANSFERS_MAX_ACTIVE", "-1"},
	} {
		if err := Validate(bad.name, bad.value); err == nil {
			t.Errorf("Validate(%q, %q) = nil, want error", bad.name, bad.value)
		}
	}
	for _, name := range []string{
		"TRANSFERS_ENABLED", "TRANSFERS_ALLOW_PRIVATE", "TRANSFERS_MAX_BYTES",
		"TRANSFERS_MAX_ACTIVE", "TRANSFERS_ALLOWED_HOSTS",
	} {
		if RestartRequired(name) {
			t.Errorf("RestartRequired(%q) = true, want live-editable", name)
		}
	}
}
