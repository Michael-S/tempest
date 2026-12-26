package settings

import (
	"testing"
	"time"
)

func TestValidateGrainStandbyTimeout(t *testing.T) {
	ok := []string{"", "30m", "1m", "24h", "90s", " 2h "}
	for _, v := range ok {
		if err := Validate("GRAIN_STANDBY_TIMEOUT", v); err != nil {
			t.Errorf("Validate(GRAIN_STANDBY_TIMEOUT, %q) = %v, want nil", v, err)
		}
	}
	bad := []string{"0s", "-5m", "30s", "25h", "not-a-duration"}
	for _, v := range bad {
		if err := Validate("GRAIN_STANDBY_TIMEOUT", v); err == nil {
			t.Errorf("Validate(GRAIN_STANDBY_TIMEOUT, %q) = nil, want error", v)
		}
	}
}

func TestParseStandbyTimeoutDefault(t *testing.T) {
	d, err := ParseStandbyTimeout("")
	if err != nil {
		t.Fatalf("ParseStandbyTimeout(\"\") error: %v", err)
	}
	if d != DefaultStandbyTimeout {
		t.Fatalf("default = %v, want %v", d, DefaultStandbyTimeout)
	}
	d, err = ParseStandbyTimeout("2h")
	if err != nil || d != 2*time.Hour {
		t.Fatalf("ParseStandbyTimeout(2h) = %v, %v", d, err)
	}
}
