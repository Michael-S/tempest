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

// ValidateStandbyTimeoutSeconds checks a per-grain override in seconds.
func ValidateStandbyTimeoutSeconds(seconds int64) error {
	d := time.Duration(seconds) * time.Second
	if d < MinStandbyTimeout || d > MaxStandbyTimeout {
		return fmt.Errorf("standby timeout %ds must be between %s and %s",
			seconds, MinStandbyTimeout, MaxStandbyTimeout)
	}
	return nil
}
