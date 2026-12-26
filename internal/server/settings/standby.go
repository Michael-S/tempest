package settings

import (
	"fmt"
	"strings"
	"time"
)

// Standby timeout bounds (M17-10): GRAIN_STANDBY_TIMEOUT and the per-grain
// standbyTimeout override share them.
const (
	DefaultStandbyTimeout = 30 * time.Minute
	MinStandbyTimeout     = time.Minute
	MaxStandbyTimeout     = 24 * time.Hour
)

// ParseStandbyTimeout parses GRAIN_STANDBY_TIMEOUT. An empty value uses the
// default; anything else must be a Go duration within the bounds.
func ParseStandbyTimeout(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultStandbyTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("GRAIN_STANDBY_TIMEOUT %q: %w", raw, err)
	}
	if d < MinStandbyTimeout || d > MaxStandbyTimeout {
		return 0, fmt.Errorf("GRAIN_STANDBY_TIMEOUT %q must be between %s and %s",
			raw, MinStandbyTimeout, MaxStandbyTimeout)
	}
	return d, nil
}

// ParseStandbyOverride parses a per-grain timeout override (M17-11). An empty
// value is rejected: callers interpret empty as "clear the override".
func ParseStandbyOverride(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("standby timeout is required")
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("standby timeout %q: %w", raw, err)
	}
	if err := ValidateStandbyTimeoutSeconds(int64(d.Seconds())); err != nil {
		return 0, err
	}
	return d, nil
}

// FormatStandbyTimeout renders a duration in the compact form the settings UI
// shows (30m, 2h, 90s): whole hours or minutes drop the zero remainder.
func FormatStandbyTimeout(d time.Duration) string {
	switch {
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", int64(d/time.Hour))
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", int64(d/time.Minute))
	default:
		return fmt.Sprintf("%ds", int64(d/time.Second))
	}
}

// ValidateStandbyTimeoutSeconds checks a per-grain override in seconds.
func ValidateStandbyTimeoutSeconds(seconds int64) error {
	d := time.Duration(seconds) * time.Second
	if d < MinStandbyTimeout || d > MaxStandbyTimeout {
		return fmt.Errorf("standby timeout %ds must be between %s and %s",
			seconds, MinStandbyTimeout, MaxStandbyTimeout)
	}
	return nil
}
