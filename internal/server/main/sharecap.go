package servermain

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// ShareCap implements SandstormApi.shareCap (M17-14).
//
// The schema describes an app handing a capability over a communications link
// of its own: shareCap wraps the capability in a revocable membrane and
// returns a SharingLink whose petname carries the display title. Dropping the
// link's last reference revokes the membrane. This is deliberately the whole
// contract: the method has no target account or permission mask, mints no
// grant or sharing token, and writes no sturdy reference. An in-memory
// membrane cannot be restored after a restart, so the schema's "if cap is
// persistable, sharedCap and link also are" is not met (see doc/powerbox.md).
//
// Authorization is grain-scoped because SandstormApi is per-grain and has no
// caller session: the actor is the grain owner, the grain must be live, and
// the outside-collaboration policy that governs link sharing applies because
// the recipient is whatever channel the app uses. The membrane re-checks the
// grain on every call; the share is revoked if the grain is trashed or its
// owner changes. Session-level permission caps (API tokens) stay on the outer
// session capabilities; shareCap neither mints nor widens any capability.
func (api sandstormApiImpl) ShareCap(ctx context.Context, p grain.SandstormApi_shareCap) error {
	if api.db == (database.DB{}) {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "the grain API has no database")
	}
	if !p.Args().HasCap() {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "no capability to share")
	}
	inner := p.Args().Cap().Snapshot()
	if !inner.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "no capability to share")
	}
	hookCreated := false
	defer func() {
		if !hookCreated {
			inner.Release()
		}
	}()

	displayTitle, err := shareCapDisplayTitle(p.Args())
	if err != nil {
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	displayTitle = foldCapabilityLabel(displayTitle)

	tx, err := api.db.BeginWriteTx(ctx)
	if err != nil {
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	defer tx.Rollback()

	info, err := tx.GrainInfo(api.grainID)
	if err != nil {
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	trashed, err := tx.GrainTrashed(api.grainID)
	if err != nil {
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	if trashed {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "this grain is in the trash")
	}
	owner := types.AccountID(info.Owner)
	if err := canCreateSharingLink(tx, owner); err != nil {
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	title := displayTitle
	if title == "" {
		title = foldCapabilityLabel(info.Title)
	}
	if err := tx.WriteAudit(database.AuditEntry{
		At:     time.Now(),
		Actor:  owner,
		Action: auditActionCapabilityShare,
		Target: string(api.grainID),
		Detail: title,
	}); err != nil {
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	if err := tx.Commit(); err != nil {
		return exc.WrapError("SandstormApi.shareCap", err)
	}

	hook := &shareCapHook{
		inner:   &inner,
		db:      api.db,
		grainID: api.grainID,
		owner:   owner,
		log:     api.log,
	}
	hookCreated = true
	// M17-16: track the membrane so grain trash/purge or server shutdown
	// revokes an already-open shared capability.
	hook.lifecycle = api.server.trackCapability(capKeys{
		grainID:   api.grainID,
		accountID: owner,
	}, "share-cap", hook.teardown)
	shared := capnp.NewClient(hook)
	link := grain.SharingLink_ServerToClient(&shareCapLinkImpl{
		title:  title,
		revoke: hook.revoke,
	})

	results, err := p.AllocResults()
	if err != nil {
		shared.Release()
		link.Release()
		return err
	}
	if err := results.SetSharedCap(shared); err != nil {
		shared.Release()
		link.Release()
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	// SetSharedCap hands the reference to the results message's cap table,
	// which releases it (and so shuts the membrane down) when the message is
	// released. Do not release it here as well.
	if err := results.SetLink(link); err != nil {
		link.Release()
		return exc.WrapError("SandstormApi.shareCap", err)
	}
	return nil
}

// shareCapDisplayTitle reads PowerboxDisplayInfo.title, returning "" when the
// app did not set one.
func shareCapDisplayTitle(params grain.SandstormApi_shareCap_Params) (string, error) {
	if !params.HasDisplayInfo() {
		return "", nil
	}
	info, err := params.DisplayInfo()
	if err != nil {
		return "", err
	}
	if !info.HasTitle() {
		return "", nil
	}
	title, err := info.Title()
	if err != nil {
		return "", err
	}
	return title.DefaultText()
}

// shareCapRevokedError is the refusal every call on a revoked membrane gets.
func shareCapRevokedError() error {
	return exc.New(exc.Failed, "SandstormApi.shareCap", "this shared capability has been revoked")
}

// shareCapHook is the generic membrane returned as sharedCap. It forwards
// every call to the wrapped capability while the share is live and the grain
// is still live and owned by the same account. It holds one reference to the
// inner capability (a snapshot pointer, so concurrent sends and Shutdown
// follow the same contract as tiedHook) and releases it on Shutdown.
type shareCapHook struct {
	inner capnp.ClientHook

	db      database.DB
	grainID types.GrainID
	owner   types.AccountID
	log     *slog.Logger

	// lifecycle is the server-wide revocation state (M17-16): trashing or
	// purging the grain, changing owner or ending the server drops the share
	// on an already-open app connection. nil in bare unit tests.
	lifecycle *capLifecycle

	mu       sync.RWMutex
	revoked  bool
	shutDown bool
}

// setRevoked marks the membrane unusable without releasing the inner
// reference (the caller is operating inside checkAlive or a unit test).
func (h *shareCapHook) setRevoked() {
	h.mu.Lock()
	h.revoked = true
	h.mu.Unlock()
}

// revoke marks the share revoked; with a lifecycle it goes through the server
// registry, which tears the membrane down once and drops the entry.
func (h *shareCapHook) revoke() {
	if h.lifecycle != nil {
		h.lifecycle.revoke()
		return
	}
	h.setRevoked()
}

// teardown releases the inner capability reference once and revokes the
// membrane. It is the lifecycle release handle and the body behind Shutdown.
func (h *shareCapHook) teardown() {
	h.mu.Lock()
	if h.shutDown {
		h.mu.Unlock()
		return
	}
	h.shutDown = true
	h.revoked = true
	inner := h.inner
	h.inner = nil
	h.mu.Unlock()
	if inner != nil {
		inner.Shutdown()
	}
}

// checkAlive refuses a revoked membrane and re-checks that the grain still
// exists, is not trashed and has the same owner. A missing/trashed grain or
// changed owner revokes the share; a transient database error fails the call
// closed without permanently revoking it.
func (h *shareCapHook) checkAlive(ctx context.Context) error {
	if h.lifecycle.isRevoked() {
		return shareCapRevokedError()
	}
	h.mu.Lock()
	revoked := h.revoked || h.shutDown
	h.mu.Unlock()
	if revoked {
		return shareCapRevokedError()
	}
	if h.db == (database.DB{}) {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "could not verify the grain")
	}
	tx, err := h.db.BeginTx(ctx)
	if err != nil {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "could not verify the grain")
	}
	defer tx.Rollback()
	info, err := tx.GrainInfo(h.grainID)
	if errors.Is(err, database.ErrNoSuchGrain) {
		h.revoke()
		return shareCapRevokedError()
	}
	if err != nil {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "could not verify the grain")
	}
	if types.AccountID(info.Owner) != h.owner {
		h.revoke()
		return shareCapRevokedError()
	}
	trashed, err := tx.GrainTrashed(h.grainID)
	if errors.Is(err, database.ErrNoSuchGrain) {
		h.revoke()
		return shareCapRevokedError()
	}
	if err != nil {
		return exc.New(exc.Failed, "SandstormApi.shareCap", "could not verify the grain")
	}
	if trashed {
		h.revoke()
		return shareCapRevokedError()
	}
	return nil
}

// Send implements capnp.ClientHook.Send for local calls on the membrane.
func (h *shareCapHook) Send(ctx context.Context, s capnp.Send) (*capnp.Answer, capnp.ReleaseFunc) {
	if err := h.checkAlive(ctx); err != nil {
		return capnp.ErrorAnswer(s.Method, err), func() {}
	}
	// Hold the read lock across the forward so Shutdown/teardown cannot
	// release the inner snapshot underneath an in-flight call.
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.revoked || h.shutDown || h.lifecycle.isRevoked() || h.inner == nil {
		return capnp.ErrorAnswer(s.Method, shareCapRevokedError()), func() {}
	}
	return h.inner.Send(ctx, s)
}

// Recv implements capnp.ClientHook.Recv for calls arriving from the app.
func (h *shareCapHook) Recv(ctx context.Context, r capnp.Recv) capnp.PipelineCaller {
	if err := h.checkAlive(ctx); err != nil {
		r.Reject(err)
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.revoked || h.shutDown || h.lifecycle.isRevoked() || h.inner == nil {
		r.Reject(shareCapRevokedError())
		return nil
	}
	return h.inner.Recv(ctx, r)
}

// Brand identifies the wrapper as itself, so the membrane cannot be
// introspected away.
func (h *shareCapHook) Brand() capnp.Brand { return capnp.Brand{Value: h} }

// Shutdown releases the inner capability reference once and revokes the
// membrane. It runs when the last reference to sharedCap is dropped (or the
// connection ends).
func (h *shareCapHook) Shutdown() {
	h.revoke()
}

// String deliberately says nothing about the wrapped capability.
func (h *shareCapHook) String() string { return "sharedCapability" }

// shareCapLinkImpl is the SharingLink returned by shareCap. It answers the
// petname question and revokes the membrane when its last reference is
// dropped, matching the schema's "the share is automatically revoked if link
// is discarded".
type shareCapLinkImpl struct {
	title  string
	revoke func()
}

var _ grain.SharingLink_Server = (*shareCapLinkImpl)(nil)

func (l *shareCapLinkImpl) GetPetname(ctx context.Context, p grain.SharingLink_getPetname) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetName(util.Assignable_ServerToClient(&textAssignable{text: l.title}))
}

// Shutdown revokes the membrane. It is idempotent on the hook side.
func (l *shareCapLinkImpl) Shutdown() {
	if l.revoke != nil {
		l.revoke()
	}
}
