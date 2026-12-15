package settings

import "testing"

// TestCgroupLimitSettings covers M6-05a R1: the three cgroup settings have
// the documented defaults and reject malformed values.
func TestCgroupLimitSettings(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(nil))
	for name, want := range map[string]string{
		"MEMORY_MAX": "2147483648",
		"CPU_MAX":    "50000 100000",
		"PIDS_MAX":   "512",
	} {
		if got := src.GetString(name); got != want {
			t.Errorf("GetString(%q) = %q, want %q", name, got, want)
		}
	}
	for _, ok := range []struct{ name, value string }{
		{"MEMORY_MAX", "1073741824"},
		{"MEMORY_MAX", "max"},
		{"CPU_MAX", "50000 100000"},
		{"CPU_MAX", "max"},
		{"PIDS_MAX", "256"},
		{"PIDS_MAX", "max"},
	} {
		if err := Validate(ok.name, ok.value); err != nil {
			t.Errorf("Validate(%q, %q) = %v, want nil", ok.name, ok.value, err)
		}
	}
	for _, bad := range []struct{ name, value string }{
		{"MEMORY_MAX", "lots"},
		{"MEMORY_MAX", "0"},
		{"CPU_MAX", "50000"},
		{"PIDS_MAX", "-1"},
	} {
		if err := Validate(bad.name, bad.value); err == nil {
			t.Errorf("Validate(%q, %q) = nil, want error", bad.name, bad.value)
		}
	}
	for _, name := range []string{"MEMORY_MAX", "CPU_MAX", "PIDS_MAX"} {
		if RestartRequired(name) {
			t.Errorf("RestartRequired(%q) = true, want live-editable", name)
		}
	}
}
