package servermain

import (
	"context"
	"sync"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// Capability revocation on already-open connections (M17-16).
//
// A capability a platform server has handed to an app over an open Cap'n Proto
// connection cannot be un-exported: capnp keeps serving that capability until
// the connection closes. This registry makes the platform's own capabilities
// refuse calls promptly instead. Every capability the platform hands to an app
// registers a capLifecycle keyed by the resources it is bound to, and every
// mutation path that removes a grant, ends a session or account, drops a saved
// view or trashes/purges a grain calls server.revokeCapabilities with the
// affected keys. Each hook or server implementation checks its lifecycle on
// every call, so the next RPC fails with a clear permission/revoked error.
//
// The registry deliberately holds no strong reference to the handed-out
// capability: pinning it would keep the server implementation alive after the
// app released its reference (or its connection closed), leaking both the
// capability and its registry entry. The lifecycle's release handle instead
// releases the inner references the membrane owns and closes its hooks. Calls
// that already passed the check when revocation lands may still complete; that
// in-flight boundary is documented in doc/develop/api-compat.md.

// capKeys identifies the resources a capability handed to an app is bound to.
// Any field may be empty when the capability is not scoped to that dimension.
type capKeys struct {
	// grainID is the grain whose session/container the capability belongs to.
	grainID types.GrainID
	// sourceGrain is the source grain of a cross-grain attachment membrane
	// (M17-13); empty for ordinary same-grain capabilities.
	sourceGrain types.GrainID
	accountID   types.AccountID
	sessionID   string
	// objectID is the canonical bytes of a saved capnp object id, for a
	// capability restored for a saved view (SandstormApi.restore).
	objectID string
}

// capFilter selects capabilities to revoke. Empty fields are wildcards; every
// non-empty field must match the entry's key. A grain filter matches either
// grainID or sourceGrain so trashing a grain also drops attachments that
// consume it as a source.
type capFilter struct {
	grainID   types.GrainID
	accountID types.AccountID
	sessionID string
	objectID  string
}

func (f capFilter) matches(k capKeys) bool {
	if f.grainID != "" && k.grainID != f.grainID && k.sourceGrain != f.grainID {
		return false
	}
	if f.accountID != "" && k.accountID != f.accountID {
		return false
	}
	if f.sessionID != "" && k.sessionID != f.sessionID {
		return false
	}
	if f.objectID != "" && k.objectID != f.objectID {
		return false
	}
	return true
}

// capLifecycle is the revocation state of one capability handed to an app.
// revoked is checked by the capability's hook/implementation on every call;
// release is its idempotent teardown handle (release owned inner capability
// references and close membrane hooks). revoke marks the capability unusable,
// drops it from the registry and runs release exactly once.
type capLifecycle struct {
	keys    capKeys
	kind    string
	reg     *capRegistry
	release func()

	mu       sync.Mutex
	revoked  bool
	released bool
}

// isRevoked is nil-safe: capabilities built without a server or registry
// (unit tests, bare server literals) carry a nil lifecycle and are never
// revoked from outside.
func (l *capLifecycle) isRevoked() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.revoked
}

func (l *capLifecycle) revoke() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return
	}
	l.released = true
	l.revoked = true
	l.mu.Unlock()
	// release can re-enter the registry (a session teardown revokes the
	// capabilities of its session), so it runs outside the lifecycle lock
	// and after the registry entry is gone.
	if l.reg != nil {
		l.reg.remove(l)
	}
	if l.release != nil {
		l.release()
	}
}

// capRegistry is the per-server set of live capabilities handed to apps.
type capRegistry struct {
	mu      sync.Mutex
	entries map[*capLifecycle]struct{}
}

func newCapRegistry() *capRegistry {
	return &capRegistry{entries: make(map[*capLifecycle]struct{})}
}

func (r *capRegistry) add(l *capLifecycle) {
	if r == nil || l == nil {
		return
	}
	r.mu.Lock()
	r.entries[l] = struct{}{}
	r.mu.Unlock()
}

func (r *capRegistry) remove(l *capLifecycle) {
	if r == nil || l == nil {
		return
	}
	r.mu.Lock()
	delete(r.entries, l)
	r.mu.Unlock()
}

func (r *capRegistry) len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

// revokeMatching removes and revokes every entry the filter matches. Matches
// are snapshotted and removed under the lock; revoke runs after the lock is
// released because it can re-enter the registry (Pitfall).
func (r *capRegistry) revokeMatching(f capFilter) int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	matched := make([]*capLifecycle, 0)
	for l := range r.entries {
		if f.matches(l.keys) {
			matched = append(matched, l)
			delete(r.entries, l)
		}
	}
	r.mu.Unlock()
	for _, l := range matched {
		l.revoke()
	}
	return len(matched)
}

func (r *capRegistry) revokeAll() int {
	return r.revokeMatching(capFilter{})
}

// capabilityRegistry returns the server's capability registry, creating it on
// first use so a server value built in a unit test needs no wiring.
func (s *server) capabilityRegistry() *capRegistry {
	if s == nil {
		return nil
	}
	s.capMu.Lock()
	defer s.capMu.Unlock()
	if s.revocableCaps == nil {
		s.revocableCaps = newCapRegistry()
	}
	return s.revocableCaps
}

// trackCapability registers a capability handed to an app and returns its
// revocation state. release must tear the capability down idempotently
// (release owned inner references and close membrane hooks). A nil server
// still returns a usable lifecycle (revocable locally, just not registered),
// which keeps bare unit-test servers working.
func (s *server) trackCapability(keys capKeys, kind string, release func()) *capLifecycle {
	l := &capLifecycle{keys: keys, kind: kind, release: release}
	if reg := s.capabilityRegistry(); reg != nil {
		l.reg = reg
		reg.add(l)
	}
	return l
}

// revokeCapabilities invalidates every tracked capability matching filter and
// releases its references. It returns how many capabilities were revoked.
func (s *server) revokeCapabilities(f capFilter) int {
	if s == nil {
		return 0
	}
	s.capMu.Lock()
	reg := s.revocableCaps
	s.capMu.Unlock()
	if reg == nil {
		return 0
	}
	return reg.revokeMatching(f)
}

// capabilityRevokedError is the refusal every call on a revoked capability
// gets once its lifecycle is revoked.
func capabilityRevokedError(interfaceName string) error {
	return exc.New(exc.Failed, interfaceName, "this capability has been revoked")
}

// objectIDKey returns a stable string key for a saved capnp object id, using
// the same canonical encoding the database uses for sturdyRefs.objectId. It
// returns "" for an invalid struct or an encoding error.
func objectIDKey(s capnp.Struct) string {
	if !s.IsValid() {
		return ""
	}
	buf, err := capnp.Canonicalize(s)
	if err != nil {
		return ""
	}
	return string(buf)
}

// revocableHook is a generic forwarding membrane around a capability the
// platform hands to an app for a saved object (SandstormApi.restore, M17-16).
// It checks its lifecycle on every call and releases its inner snapshot once
// on teardown, so dropping or deleting the saved object invalidates an
// already-open reference.
type revocableHook struct {
	inner     capnp.ClientHook
	lifecycle *capLifecycle

	mu       sync.RWMutex
	shutdown bool
}

// teardown releases the inner reference once. It is the lifecycle release
// handle and the body behind Shutdown.
func (h *revocableHook) teardown() {
	h.mu.Lock()
	if h.shutdown {
		h.mu.Unlock()
		return
	}
	h.shutdown = true
	inner := h.inner
	h.inner = nil
	h.mu.Unlock()
	if inner != nil {
		inner.Shutdown()
	}
}

func (h *revocableHook) revoke() {
	if h.lifecycle != nil {
		h.lifecycle.revoke()
		return
	}
	h.teardown()
}

func (h *revocableHook) Send(ctx context.Context, s capnp.Send) (*capnp.Answer, capnp.ReleaseFunc) {
	if h.lifecycle.isRevoked() {
		return capnp.ErrorAnswer(s.Method, capabilityRevokedError("saved view")), func() {}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.shutdown || h.inner == nil {
		return capnp.ErrorAnswer(s.Method, capabilityRevokedError("saved view")), func() {}
	}
	return h.inner.Send(ctx, s)
}

func (h *revocableHook) Recv(ctx context.Context, r capnp.Recv) capnp.PipelineCaller {
	if h.lifecycle.isRevoked() {
		r.Reject(capabilityRevokedError("saved view"))
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.shutdown || h.inner == nil {
		r.Reject(capabilityRevokedError("saved view"))
		return nil
	}
	return h.inner.Recv(ctx, r)
}

func (h *revocableHook) Brand() capnp.Brand { return capnp.Brand{Value: h} }

// Shutdown runs when the app's last reference is dropped or its connection
// closes: it revokes the lifecycle (idempotently, so an earlier revocation is
// not repeated) and releases the inner snapshot.
func (h *revocableHook) Shutdown() { h.revoke() }

func (h *revocableHook) String() string { return "revocableCapability" }
