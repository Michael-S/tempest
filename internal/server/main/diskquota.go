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

// diskQuotaWriteBatchSize is the most grains whose measurements one write
// transaction stores (M18-02). The pass measures every grain outside any
// transaction, then commits results in batches of at most this many rows so
// the single writer lock is released between batches.
const diskQuotaWriteBatchSize = 100

// Seams so tests can exercise the project-quota path without a quota-capable
// filesystem or the installed launcher, and can observe or inject batch
// writes without timing. Production never reassigns these.
var (
	projectQuotaAvailable = diskquota.ProjectQuotaAvailable
	applyProjectQuota     = container.ApplyProjectQuota

	// onDiskQuotaBatch runs after each committed write batch, with the number
	// of grain rows in it.
	onDiskQuotaBatch = func(batchSize int) {}

	// writeGrainDiskBatch stores one batch's rows inside the batch
	// transaction; tests may wrap it to fail one batch.
	writeGrainDiskBatch = func(tx database.Tx, batch []database.GrainDiskUpdate) (map[types.GrainID]int64, error) {
		return tx.WriteGrainDiskBatch(batch)
	}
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

// grainDiskUpdate is one measurement to store after a pass, plus the
// filesystem project-quota work to apply once its batch has committed.
type grainDiskUpdate struct {
	id   types.GrainID
	used uint64
	over bool

	// Filesystem project-quota work; always applied outside any transaction,
	// after the batch that stored the row committed.
	dir               string
	limit             string
	projectID         int64 // existing id when applyQuota is set
	allocateProjectID bool
	applyQuota        bool
}

// measureGrainDisks measures every grain under the current grains directory.
// The ticker uses measureGrainDisksAt with a root captured when the loop
// starts so a test that reassigns grainsDir cannot race it.
func (s *server) measureGrainDisks() {
	s.measureGrainDisksAt(s.grainsDir())
}

// measureGrainDisksAt is the periodic size check (R2, M18-02). It walks every
// grain's sandbox off the request path, stores the measured bytes and whether
// the grain is over its effective quota, and — when the filesystem supports
// project quotas — assigns a project id to grains that lack one and keeps
// each grain's hard project quota limit current. Errors on one grain are
// logged and do not stop the pass.
//
// Measurements are stored in batches of at most diskQuotaWriteBatchSize
// grains, each batch in its own write transaction (with its project-id
// allocations inside that same transaction), so the single writer lock is
// released between batches and a failed batch does not discard earlier
// committed ones.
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
		u := grainDiskUpdate{
			id:   rec.ID,
			used: used,
			over: diskquota.OverQuota(used, limit),
		}
		if quotaEnabled && dirExists {
			u.dir = dir
			u.limit = limit
			if rec.ProjectID == 0 {
				u.allocateProjectID = true
			} else {
				u.projectID = rec.ProjectID
				u.applyQuota = true
			}
		}
		updates = append(updates, u)
	}

	for start, batchIdx := 0, 0; start < len(updates); start, batchIdx = start+diskQuotaWriteBatchSize, batchIdx+1 {
		end := start + diskQuotaWriteBatchSize
		if end > len(updates) {
			end = len(updates)
		}
		batch := updates[start:end]
		dbBatch := make([]database.GrainDiskUpdate, len(batch))
		for i, u := range batch {
			dbBatch[i] = database.GrainDiskUpdate{
				GrainID:           u.id,
				Used:              u.used,
				OverQuota:         u.over,
				AllocateProjectID: u.allocateProjectID,
			}
		}
		var assigned map[types.GrainID]int64
		err := database.RetryWrite(context.Background(), s.db, func(tx database.Tx) error {
			ids, err := writeGrainDiskBatch(tx, dbBatch)
			assigned = ids
			return err
		})
		if err != nil {
			s.log.Error("disk quota pass: storing batch",
				"batch", batchIdx, "start", start, "size", len(batch), "error", err)
			continue
		}
		for _, u := range batch {
			switch {
			case u.allocateProjectID:
				projid, ok := assigned[u.id]
				if !ok {
					continue
				}
				// First assignment: tag existing files and directories too.
				if err := applyProjectQuota(u.dir, uint32(projid), u.limit, true); err != nil {
					s.log.Warn("assigning grain project quota",
						"grainID", u.id, "projectId", projid, "error", err)
				}
			case u.applyQuota:
				if err := applyProjectQuota(u.dir, uint32(u.projectID), u.limit, false); err != nil {
					s.log.Warn("updating grain project quota",
						"grainID", u.id, "projectId", u.projectID, "error", err)
				}
			}
		}
		onDiskQuotaBatch(len(batch))
	}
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
		Enforced:   rec.ProjectID != 0 && projectQuotaAvailable(s.grainsDir()),
	}, nil
}

// applyGrainDiskQuotaLimit re-applies a grain's effective hard project quota
// after an admin changes its limit (R1). It is non-recursive because the
// directory already carries the project id, and best-effort: a failure is
// logged and the size-check fallback still covers the grain.
func (s *server) applyGrainDiskQuotaLimit(grainID types.GrainID) {
	if !projectQuotaAvailable(s.grainsDir()) {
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
	if err := applyProjectQuota(s.grainSandboxDir(grainID), uint32(rec.ProjectID), limit, false); err != nil {
		s.log.Warn("updating grain project quota", "grainID", grainID, "error", err)
	}
}
