package servermain

import (
	"log/slog"
	"strings"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/database"
)

// limitSettingsSource is the narrow settings surface the cgroup limit
// resolver needs. *settings.Layered satisfies it; a nil source means "use the
// schema defaults".
type limitSettingsSource interface {
	GetString(name string) string
}

// resolveGrainLimits returns the effective cgroup limits for grainID (M6-05a
// R1/R4): a per-grain override from grains.memoryMax/grains.cpuMax when set,
// otherwise the server-wide MEMORY_MAX/CPU_MAX/PIDS_MAX setting, otherwise
// the schema default. Malformed values are logged and fall back to the next
// source rather than preventing the grain from starting (R6).
func resolveGrainLimits(
	db database.DB,
	src limitSettingsSource,
	grainID types.GrainID,
	lg *slog.Logger,
) cgroup.Limits {
	def := cgroup.DefaultLimits()
	if lg == nil {
		lg = slog.Default()
	}
	lim := cgroup.Limits{
		MemoryMax: resolveLimitSetting(src, "MEMORY_MAX", def.MemoryMax,
			cgroup.ValidateMemoryMax, grainID, lg),
		CPUMax: resolveLimitSetting(src, "CPU_MAX", def.CPUMax,
			cgroup.ValidateCPUMax, grainID, lg),
		PidsMax: resolveLimitSetting(src, "PIDS_MAX", def.PidsMax,
			cgroup.ValidatePidsMax, grainID, lg),
	}

	// Read the per-grain overrides after the settings source, which opens
	// short transactions of its own; never hold a transaction across it.
	tx, err := db.Begin()
	if err != nil {
		lg.Warn("reading grain cgroup overrides", "grainID", grainID, "error", err)
		return lim
	}
	memOverride, cpuOverride, err := tx.GrainLimits(grainID)
	tx.Rollback()
	if err != nil {
		// A test double or a grain already deleted has no row; the server
		// defaults are the honest answer.
		return lim
	}
	if v := strings.TrimSpace(memOverride); v != "" {
		if err := cgroup.ValidateMemoryMax(v); err != nil {
			lg.Warn("ignoring invalid per-grain memoryMax override",
				"grainID", grainID, "value", v, "error", err)
		} else {
			lim.MemoryMax = v
		}
	}
	if v := strings.TrimSpace(cpuOverride); v != "" {
		if err := cgroup.ValidateCPUMax(v); err != nil {
			lg.Warn("ignoring invalid per-grain cpuMax override",
				"grainID", grainID, "value", v, "error", err)
		} else {
			lim.CPUMax = v
		}
	}
	return lim
}

func resolveLimitSetting(
	src limitSettingsSource,
	name, fallback string,
	validate func(string) error,
	grainID types.GrainID,
	lg *slog.Logger,
) string {
	if src == nil {
		return fallback
	}
	v := strings.TrimSpace(src.GetString(name))
	if v == "" {
		return fallback
	}
	if err := validate(v); err != nil {
		lg.Warn("invalid cgroup limit setting; using default",
			"setting", name, "value", v, "default", fallback,
			"grainID", grainID, "error", err)
		return fallback
	}
	return v
}
