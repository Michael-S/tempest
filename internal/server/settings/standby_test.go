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

func TestParseStandbyOverride(t *testing.T) {
	for _, raw := range []string{"1m", "30m", "2h", "24h", " 90s "} {
		if _, err := ParseStandbyOverride(raw); err != nil {
			t.Errorf("ParseStandbyOverride(%q) = %v, want nil", raw, err)
		}
	}
	for _, raw := range []string{"", "5s", "25h", "not-a-duration"} {
		if _, err := ParseStandbyOverride(raw); err == nil {
			t.Errorf("ParseStandbyOverride(%q) = nil, want error", raw)
		}
	}
}

func TestFormatStandbyTimeout(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{time.Hour, "1h"},
		{2 * time.Hour, "2h"},
		{30 * time.Minute, "30m"},
		{90 * time.Second, "90s"},
		{90 * time.Minute, "90m"},
	}
	for _, tc := range cases {
		if got := FormatStandbyTimeout(tc.in); got != tc.want {
			t.Errorf("FormatStandbyTimeout(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
