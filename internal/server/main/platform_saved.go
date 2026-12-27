package servermain

import (
	"capnproto.org/go/capnp/v3"
	cpserver "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/types"
)

// Platform-owned saved capabilities (M17-19).
//
// An app can save a capability it was handed with SandstormApi.save and later
// restore it with SandstormApi.restore. App objects resolve through the app's
// MainView, but the claimed powerbox ApiSession is the platform's own
// capability: the sandbox's sandstorm-http-bridge proxy takes
// `Authorization: Bearer <token>` and calls SandstormApi.restore on the saved
// capability token. Saving such a capability therefore records a
// system.PlatformObjectId marker in sturdyRefs.objectId and keeps the live
// capability in a per-server registry keyed by the marker's nonce; restore
// resolves the marker from the registry instead of calling the app.
//
// The registry entry is registered with the capability revocation registry
// under the same (grain, objectId) key as any restored reference, so drop(),
// grain trash/purge and server shutdown release both the saved capability and
// every reference restored from it.

// platformObjectIDMagic tags a system.PlatformObjectId as Tempest's. The
// value is ASCII "platfrrm"-style filler chosen once; an app object id would
// have to match the constant and carry a live nonce to be resolved.
const platformObjectIDMagic uint64 = 0x706c6174666f726d // "platform"

// platformSavedCap is one live platform capability stored by
// SandstormApi.save.
type platformSavedCap struct {
	client    capnp.Client
	lifecycle *capLifecycle
}

// platformObjectID builds the canonical object id for a platform capability
// with the given nonce, in its own message so it outlives the call.
func platformObjectID(nonce string) (capnp.Struct, error) {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := system.NewRootPlatformObjectId(seg)
	if err != nil {
		return capnp.Struct{}, err
	}
	oid.SetMagic(platformObjectIDMagic)
	if err := oid.SetNonce([]byte(nonce)); err != nil {
		return capnp.Struct{}, err
	}
	return copyCapnpStruct(capnp.Struct(oid))
}

// platformObjectIDNonce returns the nonce when s is a Tempest platform object
// id. A non-platform struct (an app object id) reports false.
func platformObjectIDNonce(s capnp.Struct) (string, bool) {
	if !s.IsValid() {
		return "", false
	}
	oid := system.PlatformObjectId(s)
	if oid.Magic() != platformObjectIDMagic {
		return "", false
	}
	nonce, err := oid.Nonce()
	if err != nil || len(nonce) == 0 {
		return "", false
	}
	return string(nonce), true
}

// registerPlatformSaved stores client under nonce and registers its
// revocation lifecycle keyed by the saved object id. It takes ownership of
// client. A second save of the same capability (same nonce) releases the
// duplicate reference and leaves the existing entry alone.
func (s *server) registerPlatformSaved(
	grainID types.GrainID,
	nonce, objectKey string,
	client capnp.Client,
) {
	s.platformSavedMu.Lock()
	if s.platformSaved == nil {
		s.platformSaved = make(map[string]platformSavedCap)
	}
	if _, ok := s.platformSaved[nonce]; ok {
		s.platformSavedMu.Unlock()
		client.Release()
		return
	}
	s.platformSaved[nonce] = platformSavedCap{client: client}
	s.platformSavedMu.Unlock()

	l := s.trackCapability(capKeys{grainID: grainID, objectID: objectKey},
		"saved-api-session", func() {
			s.releasePlatformSaved(nonce)
		})

	s.platformSavedMu.Lock()
	if e, ok := s.platformSaved[nonce]; ok {
		e.lifecycle = l
		s.platformSaved[nonce] = e
		s.platformSavedMu.Unlock()
		return
	}
	s.platformSavedMu.Unlock()
	// The entry was revoked while the lifecycle was being attached; drop the
	// lifecycle registration (its release finds no entry and is a no-op).
	l.revoke()
}

// releasePlatformSaved removes and releases one saved platform capability.
// It is the revocation lifecycle's release hook and is idempotent.
func (s *server) releasePlatformSaved(nonce string) {
	s.platformSavedMu.Lock()
	entry, ok := s.platformSaved[nonce]
	if ok {
		delete(s.platformSaved, nonce)
	}
	s.platformSavedMu.Unlock()
	if ok && entry.client.IsValid() {
		entry.client.Release()
	}
}

// platformSavedClient returns a new reference to the saved platform
// capability for nonce, if it is still live.
func (s *server) platformSavedClient(nonce string) (capnp.Client, bool) {
	s.platformSavedMu.Lock()
	defer s.platformSavedMu.Unlock()
	entry, ok := s.platformSaved[nonce]
	if !ok || !entry.client.IsValid() {
		return capnp.Client{}, false
	}
	return entry.client.AddRef(), true
}

// platformApiSessionImpl reports the apiSessionImpl behind c when c is (or a
// tied hook wrapping) a live platform ApiSession capability. A revoked
// capability reports false so save() refuses it like any other dead
// capability instead of persisting a reference that can never work.
func platformApiSessionImpl(c capnp.Client) (*apiSessionImpl, bool) {
	if !c.IsValid() {
		return nil, false
	}
	snap := c.Snapshot()
	defer snap.Release()
	return platformApiSessionFromBrand(snap.Brand())
}

func platformApiSessionFromBrand(b capnp.Brand) (*apiSessionImpl, bool) {
	if srv, ok := cpserver.IsServer(b); ok {
		impl, ok := srv.(*apiSessionImpl)
		if !ok || impl == nil {
			return nil, false
		}
		// A revoked direct server is still recognised so savePlatformCap can
		// answer with a clear revoked error instead of a generic
		// AppPersistent failure.
		return impl, true
	}
	if hook, ok := b.Value.(*tiedHook); ok && hook != nil {
		if hook.lifecycle.isRevoked() {
			return nil, false
		}
		return platformApiSessionFromBrand(hook.inner.Brand())
	}
	return nil, false
}
