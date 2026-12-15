package servermain

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/diskquota"
)

// ErrGrainOverQuota is returned when a new grain session is refused because
// the grain's measured disk usage is at or above its effective quota (M6-05b
// R2/R5). Existing sessions keep working; writes through them are refused by
// the request gate in the ui-host handler and serveAPIToken.
var ErrGrainOverQuota = errors.New("grain is over its disk quota")

// overQuotaMessage is the user-facing error for an over-quota refusal.
const overQuotaMessage = "This grain is over its disk quota. Free some space or have an admin raise its quota, then try again."

// isReadOnlyMethod reports whether method is a read that the over-quota gate
// lets through: GET, HEAD and OPTIONS. Every other method is treated as a
// write through the app and refused while the grain is over quota (R5), so
// the user can still open the app and inspect it.
func isReadOnlyMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "OPTIONS":
		return true
	default:
		return false
	}
}

// grainSandboxDir returns the grain's persistent data directory.
func grainSandboxDir(grainID types.GrainID) string {
	return filepath.Join(grainsDir, string(grainID), "sandbox")
}

// Seams so tests can exercise the project-quota path without a quota-capable
// filesystem or the installed launcher. Production never reassigns these.
var (
	projectQuotaAvailable = diskquota.ProjectQuotaAvailable
	applyProjectQuota     = container.ApplyProjectQuota
)

// diskQuotaSetting returns the server-wide DISK_QUOTA_BYTES value, validated.
// A missing or malformed value falls back to the schema default (1 GiB) with
// a warning rather than blocking measurement or grain starts (R2).
func diskQuotaSetting(src limitSettingsSource, lg *slog.Logger) string {
	def := diskquota.DefaultQuotaBytes
	if src == nil {
		return def
	}
	if lg == nil {
		lg = slog.Default()
	}
	v := strings.TrimSpace(src.GetString("DISK_QUOTA_BYTES"))
	if v == "" {
		return def
	}
	if err := diskquota.ValidateQuota(v); err != nil {
		lg.Warn("invalid disk quota setting; using default",
			"setting", "DISK_QUOTA_BYTES", "value", v, "default", def, "error", err)
		return def
	}
	return v
}

// effectiveDiskQuota picks a grain's per-grain override when valid, otherwise
// the server-wide default. An invalid override is logged and ignored (R3).
func effectiveDiskQuota(override, defaultQuota string, grainID types.GrainID, lg *slog.Logger) string {
	v := strings.TrimSpace(override)
	if v == "" {
		return defaultQuota
	}
	if err := diskquota.ValidateQuota(v); err != nil {
		if lg == nil {
			lg = slog.Default()
		}
		lg.Warn("ignoring invalid per-grain diskQuota override",
			"grainID", grainID, "value", v, "error", err)
		return defaultQuota
	}
	return v
}

// resolveGrainDiskQuota returns the effective disk quota for grainID: the
// grains.diskQuota override when set, otherwise DISK_QUOTA_BYTES, otherwise
// the schema default.
func resolveGrainDiskQuota(
	db database.DB,
	src limitSettingsSource,
	grainID types.GrainID,
	lg *slog.Logger,
) string {
	def := diskQuotaSetting(src, lg)
	tx, err := db.Begin()
	if err != nil {
		if lg != nil {
			lg.Warn("reading grain disk quota override", "grainID", grainID, "error", err)
		}
		return def
	}
	rec, err := tx.GrainDisk(grainID)
	tx.Rollback()
	if err != nil || rec.DiskQuota == "" {
		return def
	}
	return effectiveDiskQuota(rec.DiskQuota, def, grainID, lg)
}

// grainDiskUpdate is one measurement to store after a pass.
type grainDiskUpdate struct {
	id   types.GrainID
	used uint64
	over bool
}

// measureGrainDisks measures every grain under the current grains directory.
// The ticker uses measureGrainDisksAt with a root captured when the loop
// starts so a test that reassigns grainsDir cannot race it.
func (s *server) measureGrainDisks() {
	s.measureGrainDisksAt(grainsDir)
}

// measureGrainDisksAt is the periodic size check (R2). It walks every grain's
// sandbox off the request path, stores the measured bytes and whether the
// grain is over its effective quota, and — when the filesystem supports
// project quotas — assigns a project id to grains that lack one and keeps
// each grain's hard project quota limit current. Errors on one grain are
// logged and do not stop the pass.
func (s *server) measureGrainDisksAt(root string) {
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("disk quota pass: beginning transaction", "error", err)
		return
	}
	records, err := tx.ListGrainDisks()
	tx.Rollback()
	if err != nil {
		s.log.Error("disk quota pass: listing grains", "error", err)
		return
	}
	defaultQuota := diskQuotaSetting(s.settings, s.log)
	quotaEnabled := projectQuotaAvailable(root)
	var updates []grainDiskUpdate
	for _, rec := range records {
		limit := effectiveDiskQuota(rec.DiskQuota, defaultQuota, rec.ID, s.log)
		dir := filepath.Join(root, string(rec.ID), "sandbox")
		used, err := diskquota.MeasureDir(dir)
		dirExists := true
		switch {
		case errors.Is(err, os.ErrNotExist):
			used = 0
			dirExists = false
		case err != nil:
			s.log.Warn("measuring grain disk usage", "grainID", rec.ID, "error", err)
			continue
		}
		over := diskquota.OverQuota(used, limit)
		updates = append(updates, grainDiskUpdate{id: rec.ID, used: used, over: over})

		if !quotaEnabled || !dirExists {
			continue
		}
		projid := rec.ProjectID
		if projid == 0 {
			id, err := s.allocateGrainProjectID(rec.ID)
			if err != nil {
				s.log.Warn("allocating grain project id", "grainID", rec.ID, "error", err)
				continue
			}
			projid = id
			// First assignment: tag existing files and directories too.
			if err := applyProjectQuota(dir, uint32(projid), limit, true); err != nil {
				s.log.Warn("assigning grain project quota",
					"grainID", rec.ID, "projectId", projid, "error", err)
			}
			continue
		}
		if err := applyProjectQuota(dir, uint32(projid), limit, false); err != nil {
			s.log.Warn("updating grain project quota",
				"grainID", rec.ID, "projectId", projid, "error", err)
		}
	}

	if len(updates) == 0 {
		return
	}
	tx, err = s.db.Begin()
	if err != nil {
		s.log.Error("disk quota pass: beginning update transaction", "error", err)
		return
	}
	defer tx.Rollback()
	for _, u := range updates {
		if err := tx.SetGrainDiskUsage(u.id, u.used, u.over); err != nil {
			s.log.Error("storing grain disk measurement", "grainID", u.id, "error", err)
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("disk quota pass: commit", "error", err)
	}
}

// allocateGrainProjectID assigns and persists the next free filesystem
// project quota id for a grain.
func (s *server) allocateGrainProjectID(grainID types.GrainID) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := tx.AllocateGrainProjectID(grainID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// diskQuotaLoop runs the periodic size check until ctx is canceled (R2). The
// ticker only supplies the clock; the body is measureGrainDisksAt, which
// tests call directly. The loop's first measurement happens one interval
// after start.
func (s *server) diskQuotaLoop(ctx context.Context, root string) {
	defer close(s.diskQuotaDone)
	t := time.NewTicker(s.diskQuotaInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.measureGrainDisksAt(root)
		}
	}
}

// grainOverQuota reports whether the grain's stored measurement marks it over
// quota. A missing grain is reported as ErrNoAccess, like grainTrashed.
func (s *server) grainOverQuota(grainID types.GrainID) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	rec, err := tx.GrainDisk(grainID)
	if errors.Is(err, database.ErrNoSuchGrain) {
		return false, ErrNoAccess
	}
	if err != nil {
		return false, err
	}
	return rec.DiskOverQuota, nil
}

// grainDiskStatus is the disk half of UiView.Controller.getUsage (M6-05b R4).
type grainDiskStatus struct {
	UsedBytes  uint64
	QuotaBytes uint64 // 0 means unlimited ("max")
	OverQuota  bool
	Enforced   bool // filesystem project quota in force for this grain
}

// grainDiskStatusFor reports a grain's measured disk usage and effective
// limit for the shell's usage panel. Enforced is true only when the
// filesystem has project quotas enabled and the grain has a project id.
func (s *server) grainDiskStatusFor(grainID types.GrainID) (grainDiskStatus, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return grainDiskStatus{}, err
	}
	rec, err := tx.GrainDisk(grainID)
	tx.Rollback()
	if err != nil {
		return grainDiskStatus{}, err
	}
	defaultQuota := diskQuotaSetting(s.settings, s.log)
	limit := effectiveDiskQuota(rec.DiskQuota, defaultQuota, grainID, s.log)
	quotaBytes, limited, err := diskquota.ParseQuota(limit)
	if err != nil || !limited {
		quotaBytes = 0
	}
	return grainDiskStatus{
		UsedBytes:  rec.DiskUsed,
		QuotaBytes: quotaBytes,
		OverQuota:  rec.DiskOverQuota,
		Enforced:   rec.ProjectID != 0 && projectQuotaAvailable(grainsDir),
	}, nil
}

// applyGrainDiskQuotaLimit re-applies a grain's effective hard project quota
// after an admin changes its limit (R1). It is non-recursive because the
// directory already carries the project id, and best-effort: a failure is
// logged and the size-check fallback still covers the grain.
func (s *server) applyGrainDiskQuotaLimit(grainID types.GrainID) {
	if !projectQuotaAvailable(grainsDir) {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Warn("applying grain disk quota limit: beginning transaction", "error", err)
		return
	}
	rec, err := tx.GrainDisk(grainID)
	tx.Rollback()
	if err != nil || rec.ProjectID == 0 {
		return
	}
	limit := resolveGrainDiskQuota(s.db, s.settings, grainID, s.log)
	if err := applyProjectQuota(grainSandboxDir(grainID), uint32(rec.ProjectID), limit, false); err != nil {
		s.log.Warn("updating grain project quota", "grainID", grainID, "error", err)
	}
}
