package servermain

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// stayAwakeSafetyExpiry bounds how long a grain can be kept awake without the
// app ever dropping the handle or the owner cancelling. A dropped handle is
// normally observed through the Util.Handle capability being released, but that
// depends on the app behaving; this is the backstop the step's Pitfalls ask
// for. Expiry is logged at warning level because it means the app leaked a
// handle.
const stayAwakeSafetyExpiry = 24 * time.Hour

// keepaliveRegistry counts, per grain, how many stayAwake handles are live.
//
// There is no idle shutdown yet (M6-05 adds one), so today the count is
// bookkeeping plus the visibility it gives the ongoing-notification surface.
// It lives with its own mutex because both the grain's RPC goroutine and the
// expiry sweep touch it.
type keepaliveRegistry struct {
	mu       sync.Mutex
	byGrain  map[types.GrainID]int
	byHandle map[string]types.GrainID
	seq      uint64
}

func newKeepaliveRegistry() *keepaliveRegistry {
	return &keepaliveRegistry{
		byGrain:  make(map[types.GrainID]int),
		byHandle: make(map[string]types.GrainID),
	}
}

// acquire records one live stay-awake request for grainID and returns a handle
// id for release.
func (k *keepaliveRegistry) acquire(grainID types.GrainID) (string, error) {
	if grainID == "" {
		return "", fmt.Errorf("stayAwake: no grain id")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.seq++
	id := fmt.Sprintf("stayawake-%d", k.seq)
	k.byGrain[grainID]++
	k.byHandle[id] = grainID
	return id, nil
}

// release drops the handle. It is idempotent: releasing an unknown handle (the
// notification was cancelled, or the safety expiry already ran) is a no-op.
func (k *keepaliveRegistry) release(handleID string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	grainID, ok := k.byHandle[handleID]
	if !ok {
		return
	}
	delete(k.byHandle, handleID)
	if n := k.byGrain[grainID]; n > 1 {
		k.byGrain[grainID] = n - 1
	} else {
		delete(k.byGrain, grainID)
	}
}

// count reports how many live stay-awake handles grainID has.
func (k *keepaliveRegistry) count(grainID types.GrainID) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.byGrain[grainID]
}

// stayAwakeEntry is one registered ongoing notification: the keepalive it
// holds, plus the app-provided capability the platform must call when the owner
// cancels it.
type stayAwakeEntry struct {
	id           string
	keepaliveID  string
	grainID      types.GrainID
	caption      string
	notification activity.OngoingNotification
	createdAt    time.Time
}

// stayAwakeRegistry holds the live stayAwake notifications in memory and
// mirrors them into the ongoingNotifications table (M4-06b).
//
// The memory copy is what makes dismissal possible: the app-provided
// notification capability cannot live in a database, so the row stores only
// the id and caption, and the live capability is looked up here (R6). The row
// is what the shell lists and dismisses; it is cleared at startup, because
// the capability behind it died with the previous process.
type stayAwakeRegistry struct {
	mu   sync.Mutex
	log  *slog.Logger
	ka   *keepaliveRegistry
	db   database.DB
	byID map[string]*stayAwakeEntry
	now  func() time.Time
	seq  uint64
}

func newStayAwakeRegistry(lg *slog.Logger, ka *keepaliveRegistry, db database.DB) *stayAwakeRegistry {
	return &stayAwakeRegistry{
		log:  lg,
		ka:   ka,
		db:   db,
		byID: make(map[string]*stayAwakeEntry),
		now:  time.Now,
	}
}

// register acquires a keepalive for grainID, records the app's notification
// callback and inserts the ongoingNotifications row. It takes ownership of
// notification (the caller must have AddRef'd it); the reference is released
// when the entry is removed.
//
// accountID is who may dismiss the notification later. SandstormApi.stayAwake
// passes the grain owner: the call carries no user session, so the owner is
// the only account the platform can attribute it to (M4-06b's Implementation
// notes, decision 2).
func (r *stayAwakeRegistry) register(grainID types.GrainID, accountID types.AccountID, caption string, notification activity.OngoingNotification) (string, error) {
	keepaliveID, err := r.ka.acquire(grainID)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.seq++
	id := fmt.Sprintf("notification-%d", r.seq)
	entry := &stayAwakeEntry{
		id:           id,
		keepaliveID:  keepaliveID,
		grainID:      grainID,
		caption:      caption,
		notification: notification,
		createdAt:    r.now(),
	}
	r.mu.Unlock()

	if err := r.insertRow(database.OngoingNotification{
		ID:        id,
		AccountID: accountID,
		GrainID:   grainID,
		Caption:   caption,
		CreatedAt: entry.createdAt,
	}); err != nil {
		r.ka.release(keepaliveID)
		return "", err
	}

	r.mu.Lock()
	r.byID[id] = entry
	r.mu.Unlock()
	return id, nil
}

// insertRow writes the notification's database row. A failure to record it
// fails the registration: a notification the shell cannot list is one the
// owner can never dismiss, and the keepalive would leak.
func (r *stayAwakeRegistry) insertRow(n database.OngoingNotification) error {
	tx, err := r.db.BeginWrite()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.InsertOngoingNotification(n); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteRow removes the notification's database row. Removal paths are
// idempotent, so a missing row or a database error is logged, not returned:
// the in-memory entry is already gone and the shell's next poll stops listing
// the notification either way.
func (r *stayAwakeRegistry) deleteRow(id string) {
	tx, err := r.db.BeginWrite()
	if err == nil {
		err = tx.DeleteOngoingNotificationByID(id)
		if err == nil {
			err = tx.Commit()
			if err != nil {
				r.log.Error("stayAwake: committing notification deletion", "error", err, "notificationId", id)
			}
			return
		}
		tx.Rollback()
	}
	r.log.Error("stayAwake: deleting notification row", "error", err, "notificationId", id)
}

// release ends a stay-awake entry because the app dropped its handle. The
// app's notification is not told to cancel: it asked to stop being kept awake.
func (r *stayAwakeRegistry) release(id string) {
	if e := r.remove(id); e != nil {
		e.notification.Release()
	}
}

// cancel ends a stay-awake entry because the owner dismissed the notification:
// the app is told first (grain.capnp: after cancel, the app should prepare for
// shutdown), then the keepalive is dropped.
func (r *stayAwakeRegistry) cancel(id string) {
	e := r.remove(id)
	if e == nil {
		return
	}
	defer e.notification.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fut, rel := e.notification.Cancel(ctx, nil)
	defer rel()
	if _, err := fut.Struct(); err != nil && r.log != nil {
		r.log.Warn("stayAwake: notification cancel failed",
			"grainId", e.grainID, "notificationId", e.id, "err", err)
	}
}

// remove takes the entry out of the registry, releases its keepalive and
// reports the entry (nil when the id is unknown, which makes every removal
// path idempotent).
func (r *stayAwakeRegistry) remove(id string) *stayAwakeEntry {
	r.mu.Lock()
	e := r.byID[id]
	delete(r.byID, id)
	r.mu.Unlock()
	if e == nil {
		return nil
	}
	r.ka.release(e.keepaliveID)
	// Every removal path ends the row: the app cancelled, dropped its handle,
	// the safety expiry fired, or the owner dismissed it. The shell stops
	// listing the notification in all four cases (M4-06b R4/R5).
	r.deleteRow(id)
	return e
}

// expireStale releases entries older than stayAwakeSafetyExpiry with a warning:
// the app leaked its handle, and keeping the grain awake forever is not what
// anyone asked for. The last subscriber is not called with cancel.
func (r *stayAwakeRegistry) expireStale(now time.Time) {
	r.mu.Lock()
	var stale []string
	for id, e := range r.byID {
		if now.Sub(e.createdAt) >= stayAwakeSafetyExpiry {
			stale = append(stale, id)
		}
	}
	r.mu.Unlock()
	for _, id := range stale {
		e := r.remove(id)
		if e == nil {
			continue
		}
		e.notification.Release()
		if r.log != nil {
			r.log.Warn("stayAwake: handle held past the safety expiry; releasing it",
				"grainId", e.grainID, "notificationId", e.id,
				"heldSince", e.createdAt)
		}
	}
}

// count reports the live notifications for grainID (the keepalive count is the
// same number).
func (r *stayAwakeRegistry) count(grainID types.GrainID) int {
	return r.ka.count(grainID)
}

// close releases every live entry. The server calls it on shutdown so the
// app-provided notification capabilities are not leaked; nothing is cancelled,
// because the app is going away with the server.
func (r *stayAwakeRegistry) close() {
	r.mu.Lock()
	ids := make([]string, 0, len(r.byID))
	for id := range r.byID {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	for _, id := range ids {
		if e := r.remove(id); e != nil {
			e.notification.Release()
		}
	}
}

// notifications returns a plain-Go description of the live notifications for
// the owner UI. M4-06b's shell strip consumes this shape.
func (r *stayAwakeRegistry) notifications() []StayAwakeInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	ret := make([]StayAwakeInfo, 0, len(r.byID))
	for _, e := range r.byID {
		ret = append(ret, StayAwakeInfo{
			ID:        e.id,
			GrainID:   e.grainID,
			Caption:   e.caption,
			CreatedAt: e.createdAt,
		})
	}
	return ret
}

// StayAwakeInfo describes one live ongoing notification. It is plain Go (no
// capabilities) so an HTTP or capnp surface can carry it later.
type StayAwakeInfo struct {
	ID        string
	GrainID   types.GrainID
	Caption   string
	CreatedAt time.Time
}
