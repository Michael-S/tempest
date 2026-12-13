package servermain

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// permWatchInterval is how often a watcher re-reads the account's permissions
// on the grain. M4-02b's R3 allows a poller instead of plumbing every grant
// mutation into the watcher; one second keeps an app's reaction time well
// under the 5 s cache tieToUser uses, at the cost of two small reads per
// watched (account, grain) per second.
const permWatchInterval = time.Second

// permPublishTimeout bounds one setter call, so a wedged app cannot stall the
// poller that serves the other subscribers of the same grain.
const permPublishTimeout = 10 * time.Second

// accountGrain identifies one watcher: the permission set an app observes is
// always "this account on this grain".
type accountGrain struct {
	accountID types.AccountID
	grainID   types.GrainID
}

// permWatchRegistry holds one watcher per (account, grain) for the whole
// server, so several tabs of the same grain share a single poller instead of
// each running one (R3: batch by the pair rather than by subscriber).
type permWatchRegistry struct {
	mu sync.Mutex
	m  map[accountGrain]*permWatch
}

func newPermWatchRegistry() *permWatchRegistry {
	return &permWatchRegistry{m: make(map[accountGrain]*permWatch)}
}

// permWatches returns the server's watcher registry, creating it on first use.
func (s *server) permWatches() *permWatchRegistry {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	if s.watches == nil {
		s.watches = newPermWatchRegistry()
	}
	return s.watches
}

// subscribe attaches setter to the watcher for key, starting the watcher if
// this is the first subscriber. It takes ownership of setter: releasing it is
// the subscription's job (see permWatchRegistry.unsubscribe).
func (r *permWatchRegistry) subscribe(
	db database.DB,
	log *slog.Logger,
	key accountGrain,
	permsLen int,
	setter utilcp.Setter,
) *permSub {
	sub := &permSub{setter: setter}
	// Lock order is registry then watch, everywhere; see unsubscribe.
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.m[key]
	if w == nil {
		w = &permWatch{
			reg:      r,
			db:       db,
			log:      log,
			key:      key,
			permsLen: permsLen,
			interval: permWatchInterval,
			subs:     make(map[*permSub]struct{}),
			stop:     make(chan struct{}),
		}
		r.m[key] = w
		go w.run()
	}
	sub.watch = w
	w.mu.Lock()
	w.subs[sub] = struct{}{}
	w.mu.Unlock()
	return sub
}

// unsubscribe drops sub and releases its setter. The last subscriber stops the
// watcher's goroutine and forgets it, so no goroutine outlives its usefulness.
func (r *permWatchRegistry) unsubscribe(sub *permSub) {
	if sub == nil || sub.watch == nil {
		return
	}
	w := sub.watch
	r.mu.Lock()
	defer r.mu.Unlock()
	w.mu.Lock()
	delete(w.subs, sub)
	empty := len(w.subs) == 0
	w.mu.Unlock()
	sub.setter.Release()
	if empty && r.m[w.key] == w {
		delete(r.m, w.key)
		close(w.stop)
	}
}

// permWatch is one poller. It owns the goroutine, the subscriber list and the
// last value it published.
type permWatch struct {
	reg      *permWatchRegistry
	db       database.DB
	log      *slog.Logger
	key      accountGrain
	permsLen int
	interval time.Duration

	mu   sync.Mutex
	subs map[*permSub]struct{}
	// last is the most recent value published. published says whether anything
	// has been published at all, so the first poll delivers the current value
	// even when it is the empty set (an app that defines no permissions).
	last      []bool
	published bool

	stop chan struct{}
}

func (w *permWatch) run() {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	w.poll() // deliver the current value straight away
	for {
		select {
		case <-w.stop:
			return
		case <-ticker.C:
			w.poll()
		}
	}
}

// poll resolves the account's permissions and, if they changed, pushes the new
// value to every subscriber.
func (w *permWatch) poll() {
	perms, err := w.current()
	if err != nil {
		// A database error must not look like "the user lost access": keep
		// the last value and try again on the next tick.
		w.logDebug("permWatch: could not resolve permissions", err)
		return
	}

	w.mu.Lock()
	changed := !w.published || !equalPermissions(w.last, perms)
	if changed {
		w.last = perms
		w.published = true
	}
	subs := make([]*permSub, 0, len(w.subs))
	for sub := range w.subs {
		subs = append(subs, sub)
	}
	w.mu.Unlock()

	if !changed {
		return
	}
	for _, sub := range subs {
		w.publish(sub, perms)
	}
}

// current reads the permissions the account holds on the grain, sized to the
// app's permission list. Losing the last grant is a normal outcome here, not
// an error: the observer's job is to report the empty set so the app can
// auto-revoke (see tieToUser for the enforcement side).
func (w *permWatch) current() ([]bool, error) {
	tx, err := w.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	perms, err := resolvePermissions(tx, w.key.accountID, w.key.grainID, w.permsLen)
	if errors.Is(err, ErrNoAccess) {
		return make([]bool, w.permsLen), nil
	}
	if err != nil {
		return nil, err
	}
	return perms, nil
}

// logDebug records a poller problem with ids only, never capability contents
// (R5). A watcher can be created without a logger in unit tests.
func (w *permWatch) logDebug(msg string, err error) {
	if w.log == nil {
		return
	}
	w.log.Debug(
		msg,
		"grainId", w.key.grainID,
		"accountId", w.key.accountID,
		"err", err,
	)
}

// publish calls setter.set with a BitList built in the call's params segment,
// the same shape permsGetter.Get returns.
func (w *permWatch) publish(sub *permSub, perms []bool) {
	ctx, cancel := context.WithTimeout(context.Background(), permPublishTimeout)
	defer cancel()
	fut, rel := sub.setter.Set(ctx, func(p utilcp.Setter_set_Params) error {
		lst, err := capnp.NewBitList(p.Segment(), int32(len(perms)))
		if err != nil {
			return err
		}
		for i, b := range perms {
			lst.Set(i, b)
		}
		return p.SetValue(lst.ToPtr())
	})
	defer rel()
	if _, err := fut.Struct(); err != nil {
		// The app's setter is gone (its session ended, or the grain
		// restarted). Dropping it here is what keeps a dead subscriber from
		// pinning the poller forever.
		w.logDebug("permWatch: dropping unreachable subscriber", err)
		sub.remove()
	}
}

// permSub is one subscription: the app's setter plus the watcher it belongs to.
type permSub struct {
	watch  *permWatch
	setter utilcp.Setter
	once   sync.Once
}

func (s *permSub) remove() {
	s.once.Do(func() {
		s.watch.reg.unsubscribe(s)
	})
}

func equalPermissions(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sessionWatch groups the subscriptions that belong to one session context, so
// that the end of the session (SessionContext.Shutdown) drops them even if the
// app never released its handles.
type sessionWatch struct {
	instance *server
	db       database.DB
	log      *slog.Logger
	key      accountGrain
	permsLen int

	mu     sync.Mutex
	subs   []*permSub
	closed bool
}

func newSessionWatch(s *server, accountID types.AccountID, grainID types.GrainID, permsLen int) *sessionWatch {
	if s == nil {
		return nil
	}
	return &sessionWatch{
		instance: s,
		db:       s.db,
		log:      s.log,
		key:      accountGrain{accountID: accountID, grainID: grainID},
		permsLen: permsLen,
	}
}

// subscribe registers setter with the session's watcher, which now owns it.
func (s *sessionWatch) subscribe(setter utilcp.Setter) (*permSub, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, exc.New(exc.Failed, "getSharedPermissions.subscribe",
			"the session has ended")
	}
	reg := s.instance.permWatches()
	s.mu.Unlock()

	sub := reg.subscribe(s.db, s.log, s.key, s.permsLen, setter)

	s.mu.Lock()
	if s.closed {
		// Shutdown raced us; drop the subscription it did not see.
		s.mu.Unlock()
		sub.remove()
		return nil, exc.New(exc.Failed, "getSharedPermissions.subscribe",
			"the session has ended")
	}
	s.subs = append(s.subs, sub)
	s.mu.Unlock()
	return sub, nil
}

// close drops every subscription this session created. It is called from
// SessionContext.Shutdown and is idempotent.
func (s *sessionWatch) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	subs := s.subs
	s.subs = nil
	s.closed = true
	s.mu.Unlock()
	for _, sub := range subs {
		sub.remove()
	}
}

// permWatchHandle is the Util.Handle returned by
// getSharedPermissions().subscribe: dropping every reference to it stops the
// notifications, per util.capnp's Handle contract. ping is a liveness probe and
// needs no state.
type permWatchHandle struct {
	sub *permSub
}

func (permWatchHandle) Ping(context.Context, utilcp.Handle_ping) error {
	return nil
}

func (h permWatchHandle) Shutdown() {
	h.sub.remove()
}
