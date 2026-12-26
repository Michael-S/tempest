package servermain

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// tiedPermissionTTL bounds how long a tied capability trusts a permission
// check. The hook is on the hot path for every RPC the app makes on the tied
// capability, so the check must not query the database per call; the price is
// that revoking a grant, or restoring one, takes effect on that capability
// within this window.
const tiedPermissionTTL = 5 * time.Second

// tieToUserRevoked is the exception every refused call on a tied capability
// returns. It is created per call so the answer owns its own exception value.
func tieToUserRevoked() error {
	return exc.New(exc.Failed, "tieToUser", "permission revoked")
}

// tiedHook is the capability wrapper returned by SessionContext.tieToUser. It
// forwards every call to the inner capability while the session's account
// still holds the required permissions on the grain, and refuses the call
// with a clear exception once they are gone. Refusing, not closing, means the
// capability works again if the grant returns.
type tiedHook struct {
	inner capnp.ClientHook
	check *tiedPermissions
	log   *slog.Logger

	// lifecycle is the server-wide revocation state (M17-16). A revoked
	// lifecycle refuses the next call immediately, without consulting the
	// cached permission check, so grant removal/session revocation does not
	// wait out the TTL.
	lifecycle *capLifecycle

	mu       sync.RWMutex
	shutDown bool
}

// Send implements capnp.ClientHook. Send is the path for calls made on this
// capability by local code.
func (h *tiedHook) Send(ctx context.Context, s capnp.Send) (*capnp.Answer, capnp.ReleaseFunc) {
	if h.lifecycle.isRevoked() || !h.check.Allow() {
		h.logRevoked(s.Method.MethodName)
		return capnp.ErrorAnswer(s.Method, tieToUserRevoked()), func() {}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.shutDown {
		return capnp.ErrorAnswer(s.Method, tieToUserRevoked()), func() {}
	}
	return h.inner.Send(ctx, s)
}

// Recv implements capnp.ClientHook. Recv is the path the RPC system uses for
// calls an app (a remote peer) makes on this capability, which is the common
// case: the tied capability is handed to the grain's app. Enforcing only Send
// would leave app calls unchecked.
func (h *tiedHook) Recv(ctx context.Context, r capnp.Recv) capnp.PipelineCaller {
	if h.lifecycle.isRevoked() || !h.check.Allow() {
		h.logRevoked(r.Method.MethodName)
		r.Reject(tieToUserRevoked())
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.shutDown {
		r.Reject(tieToUserRevoked())
		return nil
	}
	return h.inner.Recv(ctx, r)
}

// Brand identifies the wrapper as itself rather than the inner capability, so
// the tie cannot be introspected away.
func (h *tiedHook) Brand() capnp.Brand { return capnp.Brand{Value: h} }

// teardown releases the inner capability once. It is the lifecycle release
// handle and the body behind Shutdown, so a revocation and a later capnp
// Shutdown cannot release the inner reference twice (Pitfall).
func (h *tiedHook) teardown() {
	h.mu.Lock()
	if h.shutDown {
		h.mu.Unlock()
		return
	}
	h.shutDown = true
	h.mu.Unlock()
	h.inner.Shutdown()
}

// revoke marks the capability revoked through the server registry (M17-16),
// or tears it down directly when no registry was wired (unit tests).
func (h *tiedHook) revoke() {
	if h.lifecycle != nil {
		h.lifecycle.revoke()
		return
	}
	h.teardown()
}

// Shutdown releases the inner capability. Nothing else is held here.
func (h *tiedHook) Shutdown() { h.revoke() }

// String deliberately says nothing about the inner capability. Capability
// contents are never logged or rendered into error messages (R4).
func (h *tiedHook) String() string { return "tiedCapability" }

func (h *tiedHook) logRevoked(method string) {
	if h.log == nil {
		return
	}
	// Ids and the method name only: never the capability itself.
	h.log.Debug(
		"tieToUser: permission revoked",
		"grain", string(h.check.grainID),
		"account", string(h.check.accountID),
		"method", method,
	)
}

// tiedPermissions caches the answer to "does this account still hold these
// permissions on this grain?" for tiedPermissionTTL. Only the boolean and its
// timestamp are cached; the underlying grant is re-read once the cache
// expires, so a long-lived hooked capability cannot pin a revoked grant
// forever.
type tiedPermissions struct {
	db        database.DB
	accountID types.AccountID
	grainID   types.GrainID
	required  []bool
	// cap, when non-nil, is the permission set the session was created with
	// (an API token's restricted set, M6-03b). A tied capability may never
	// require a bit outside it, even when the account's live grant is wider.
	cap []bool
	log *slog.Logger

	// now is the injected clock; nil means time.Now. Tests drive it instead
	// of sleeping through the TTL.
	now func() time.Time
	ttl time.Duration

	mu        sync.Mutex
	hasResult bool
	checkedAt time.Time
	allowed   bool
}

// Allow reports whether the account currently holds every permission in
// required, using a cached answer when it is younger than the TTL. A database
// error is treated as "not allowed": failing closed is the only safe answer
// for an authorization check. The error is cached like any other answer so a
// broken database cannot make every RPC hammer it.
func (c *tiedPermissions) Allow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.clock()
	if c.hasResult && now.Sub(c.checkedAt) < c.ttl {
		return c.allowed
	}

	allowed, err := c.resolve()
	if err != nil && c.log != nil {
		c.log.Warn(
			"tieToUser: permission check failed",
			"grain", string(c.grainID),
			"account", string(c.accountID),
			"err", err,
		)
	}
	c.hasResult, c.checkedAt, c.allowed = true, now, allowed
	return allowed
}

// resolve reads the account's live permissions from the database and compares
// them with required. The account must still hold at least a grant on the
// grain: a session that lost its grant entirely is revoked even if required is
// empty, matching getWebSession, which refuses to open a session without one.
func (c *tiedPermissions) resolve() (bool, error) {
	tx, err := c.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	perms, err := resolvePermissions(tx, c.accountID, c.grainID, len(c.required))
	if errors.Is(err, ErrNoAccess) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for i, want := range c.required {
		if !want {
			continue
		}
		if i >= len(perms) || !perms[i] {
			return false, nil
		}
		if c.cap != nil && (i >= len(c.cap) || !c.cap[i]) {
			return false, nil
		}
	}
	return true, nil
}

func (c *tiedPermissions) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
