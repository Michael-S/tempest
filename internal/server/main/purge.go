package servermain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

const (
	// grainPurgeRetention is how long a trashed grain is kept before the
	// purge deletes it for good.
	grainPurgeRetention = 30 * 24 * time.Hour

	// grainPurgeInterval is how often the purge looks for expired trash.
	grainPurgeInterval = time.Hour

	// purgeDeleteBatchSize bounds one retention-delete transaction (M18-02):
	// each loop iteration deletes at most this many matching rows in its own
	// short write transaction, so the single writer lock is released between
	// batches and partial progress survives a failure.
	purgeDeleteBatchSize = 1000

	// auditLogRetention is how long an auditLog row is kept before the purge
	// loop deletes it (M18-04). One year; not user-configurable.
	auditLogRetention = 365 * 24 * time.Hour
)

// onPurgeBatch runs after each committed retention-delete batch with the purge
// name and the number of rows deleted; test-only seam.
var onPurgeBatch = func(kind string, deleted int64) {}

// purgeInBatches runs del in bounded write transactions until it deletes
// fewer than purgeDeleteBatchSize rows (or zero), logging the total. A batch
// failure is logged and stops this pass; earlier committed batches stay
// committed and the next hourly pass resumes (M18-02).
func (s *server) purgeInBatches(name string, del func(tx database.Tx) (int64, error)) int64 {
	var total int64
	for batch := 0; ; batch++ {
		var n int64
		err := database.RetryWrite(context.Background(), s.db, func(tx database.Tx) error {
			var err error
			n, err = del(tx)
			return err
		})
		if err != nil {
			s.log.Error("purging "+name, "batch", batch, "deleted", total, "err", err)
			return total
		}
		total += n
		onPurgeBatch(name, n)
		if n < purgeDeleteBatchSize {
			return total
		}
	}
}

// purgeLoop runs the trash purge until ctx is canceled. The ticker only
// supplies the clock; the body is purgeTrashedBefore, which tests call
// directly with a cutoff.
func (s *server) purgeLoop(ctx context.Context) {
	defer close(s.purgeDone)
	t := time.NewTicker(grainPurgeInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.purgeOnce(now)
		}
	}
}

// purgeOnce runs every retention purge for one clock tick. Split out of
// purgeLoop so tests can exercise the cutoff wiring without waiting for the
// hourly ticker.
func (s *server) purgeOnce(now time.Time) {
	s.purgeTrashedBefore(now.Add(-grainPurgeRetention))
	s.purgeSessionsBefore(now.Add(-sessionPurgeRetention))
	s.purgeActivityBefore(now.Add(-activityRetention))
	s.purgeAuditLogBefore(now.Add(-auditLogRetention))
	s.purgePublishedSitesBefore(now.Add(-publishedSiteRetention))
	// M17-08: expire stale outgoing transfer tokens and delete old
	// finished transfer history.
	s.expireAndCleanupTransfers(now)
	// stayAwake handles the app never dropped (M4-05) are
	// released here; the registry logs each one at warning
	// level, since a held handle is an app bug.
	s.stayAwakes.expireStale(now)
}

// purgeTrashedBefore permanently deletes every grain trashed before cutoff.
// Errors are logged and the loop continues: one unremovable grain must not
// stop the rest from being purged.
func (s *server) purgeTrashedBefore(cutoff time.Time) {
	ids, err := s.grainsTrashedBefore(cutoff)
	if err != nil {
		s.log.Error("listing trashed grains", "err", err)
		return
	}
	for _, id := range ids {
		if err := s.purgeGrain(id); err != nil {
			s.log.Error("purging grain", "grain", id, "err", err)
			continue
		}
		s.log.Info("Purged trashed grain", "grain", id)
	}
}

// grainsTrashedBefore lists the ids of grains whose trash timestamp is older
// than cutoff.
func (s *server) grainsTrashedBefore(cutoff time.Time) ([]types.GrainID, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return tx.GrainsTrashedBefore(cutoff)
}

// purgeSessionsBefore deletes session rows revoked before cutoff. Live rows are
// never touched, however old. Deletes run in bounded batches (M18-02); errors
// are logged and the loop continues.
func (s *server) purgeSessionsBefore(cutoff time.Time) {
	n := s.purgeInBatches("sessions", func(tx database.Tx) (int64, error) {
		return tx.DeleteSessionsRevokedBeforeBatch(cutoff, purgeDeleteBatchSize)
	})
	if n > 0 {
		s.log.Info("Purged revoked sessions", "count", n)
	}
}

// purgeActivityBefore deletes feed rows older than cutoff. Read state lives in
// the row, so an old read or unread event is equally gone; the 90-day window is
// the product limit (M4-06a R6), not a per-user preference. Deletes run in
// bounded batches (M18-02); errors are logged and the loop continues.
func (s *server) purgeActivityBefore(cutoff time.Time) {
	n := s.purgeInBatches("activity", func(tx database.Tx) (int64, error) {
		deleted, err := tx.DeleteActivityBeforeBatch(cutoff, purgeDeleteBatchSize)
		return int64(deleted), err
	})
	if n > 0 {
		s.log.Info("Purged old activity", "count", n)
	}
}

// purgeAuditLogBefore deletes auditLog rows recorded strictly before cutoff.
// Deletes run in bounded batches (M18-04, reusing M18-02's purgeInBatches);
// errors are logged and the loop continues. The one-year window is a fixed
// product limit, not a per-install setting.
func (s *server) purgeAuditLogBefore(cutoff time.Time) {
	n := s.purgeInBatches("audit log", func(tx database.Tx) (int64, error) {
		deleted, err := tx.DeleteAuditLogBeforeBatch(cutoff, purgeDeleteBatchSize)
		return int64(deleted), err
	})
	if n > 0 {
		s.log.Info("Purged old audit log rows", "count", n)
	}
}

// purgeGrain permanently deletes a grain: it stops the container, waits for
// it to exit, removes the grain's directory, and then deletes the database
// rows. This is the single deletion path, shared by the shell's "delete
// forever" and the 30-day purge.
//
// The container is waited for before the directory is removed, because the
// launcher may still be unmounting; both steps happen without the state lock
// held. It is safe to call on a grain whose row is already gone: every step is
// a no-op then.
func (s *server) purgeGrain(grainID types.GrainID) error {
	// M17-16: a purged grain's capabilities must be dead even if the grain
	// never went through the trash path (for example an admin delete).
	s.revokeCapabilities(capFilter{grainID: grainID})
	if killed, found := s.dropGrainData(grainID); found {
		// Outside the state lock; see dropGrainRuntime.
		killed.Wait()
	}

	dir := filepath.Join(s.grainsDir(), string(grainID))
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("removing grain directory %s: %w", dir, err)
	}

	tx, err := s.db.BeginWrite()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.PermanentlyDeleteGrain(grainID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// M17-04: drop the grain's stored inbound messages after the transaction
	// committed, so a failed delete never removes files that rows still name.
	if err := s.mailStore().RemoveGrainFiles(grainID); err != nil {
		return fmt.Errorf("removing mail directory: %w", err)
	}
	return nil
}
