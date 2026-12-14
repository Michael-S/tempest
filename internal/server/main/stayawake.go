package servermain

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/internal/common/types"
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

// stayAwakeRegistry holds the live stayAwake notifications in memory.
//
// It is deliberately not a database table: M4-06b owns the persistent
// ongoingNotifications table, the dismiss route and the shell strip, and
// grain.capnp says the stayAwake notification and handle need not be
// persistent. M4-06b's "register an ongoing notification" method is
// stayAwakeRegistry.register, and its dismiss path calls cancel.
type stayAwakeRegistry struct {
	mu   sync.Mutex
	log  *slog.Logger
	ka   *keepaliveRegistry
	byID map[string]*stayAwakeEntry
	now  func() time.Time
	seq  uint64
}

func newStayAwakeRegistry(lg *slog.Logger, ka *keepaliveRegistry) *stayAwakeRegistry {
	return &stayAwakeRegistry{
		log:  lg,
		ka:   ka,
		byID: make(map[string]*stayAwakeEntry),
		now:  time.Now,
	}
}

// register acquires a keepalive for grainID and records the app's notification
// callback. It takes ownership of notification (the caller must have AddRef'd
// it); the reference is released when the entry is removed.
func (r *stayAwakeRegistry) register(grainID types.GrainID, caption string, notification activity.OngoingNotification) (string, error) {
	keepaliveID, err := r.ka.acquire(grainID)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	id := fmt.Sprintf("notification-%d", r.seq)
	r.byID[id] = &stayAwakeEntry{
		id:           id,
		keepaliveID:  keepaliveID,
		grainID:      grainID,
		caption:      caption,
		notification: notification,
		createdAt:    r.now(),
	}
	return id, nil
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
