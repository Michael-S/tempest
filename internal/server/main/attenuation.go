package servermain

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// Claim and cross-grain attachment attenuation (M17-13).
//
// A capability can be capped to a permission mask in two places: a powerbox
// claim whose requiredPermissions mask is non-zero, and a cross-grain
// attachment accepted into a target grain. The cap is the stored mask, but
// every session-creating call also re-resolves the account's live grant on the
// source grain, so narrowing, revocation and widening all take effect on the
// next call rather than after a cache TTL.

// permissionMask copies the requested mask and reports whether it is active.
// An empty or all-false mask means "no attenuation" (current behavior).
func permissionMask(required []bool) ([]bool, bool) {
	mask := append([]bool(nil), required...)
	active := false
	for _, bit := range mask {
		if bit {
			active = true
			break
		}
	}
	return mask, active
}

// intersectPermissions returns the element-wise AND of a and b, sized to the
// longer input (missing bits are false).
func intersectPermissions(a, b []bool) []bool {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	out := make([]bool, n)
	for i := range out {
		out[i] = (i < len(a) && a[i]) && (i < len(b) && b[i])
	}
	return out
}

// effectiveAttenuation computes live ∩ mask ∩ sessionCap, sized to the longest
// of the three. An empty mask means no stored cap (so live wins); a non-empty
// all-false mask denies every bit. A nil sessionCap does not bound anything.
func effectiveAttenuation(live, mask, sessionCap []bool) []bool {
	n := len(live)
	if len(mask) > n {
		n = len(mask)
	}
	if len(sessionCap) > n {
		n = len(sessionCap)
	}
	out := make([]bool, n)
	for i := range out {
		if i >= len(live) || !live[i] {
			continue
		}
		if len(mask) > 0 && (i >= len(mask) || !mask[i]) {
			continue
		}
		if sessionCap != nil && (i >= len(sessionCap) || !sessionCap[i]) {
			continue
		}
		out[i] = true
	}
	return out
}

// parsePermissionsString decodes the t/f permission string stored in
// sturdyRefs.attenuatedPermissions. Unknown characters make the whole value
// invalid so a corrupt cap never widens access.
func parsePermissionsString(s string) []bool {
	if s == "" {
		return nil
	}
	out := make([]bool, len(s))
	for i := range s {
		switch s[i] {
		case 't':
			out[i] = true
		case 'f':
			out[i] = false
		default:
			return nil
		}
	}
	return out
}

// attenuatedCapRegistry tracks the attenuated capabilities handed out by one
// grain session context so SessionContext.close and Shutdown can revoke them
// and release the inner capability references. A nil registry is a valid
// no-op (unit tests construct bare session contexts).
type attenuatedCapRegistry struct {
	mu      sync.Mutex
	entries map[*attenuatedUIView]struct{}
}

func newAttenuatedCapRegistry() *attenuatedCapRegistry {
	return &attenuatedCapRegistry{entries: make(map[*attenuatedUIView]struct{})}
}

func (r *attenuatedCapRegistry) register(w *attenuatedUIView) {
	if r == nil || w == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[*attenuatedUIView]struct{})
	}
	r.entries[w] = struct{}{}
}

func (r *attenuatedCapRegistry) unregister(w *attenuatedUIView) {
	if r == nil || w == nil {
		return
	}
	r.mu.Lock()
	delete(r.entries, w)
	r.mu.Unlock()
}

// revokeAll marks every tracked capability revoked, releases its inner
// reference and clears the registry. It is idempotent and nil-safe.
func (r *attenuatedCapRegistry) revokeAll(_ string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	entries := make([]*attenuatedUIView, 0, len(r.entries))
	for w := range r.entries {
		entries = append(entries, w)
	}
	r.entries = make(map[*attenuatedUIView]struct{})
	r.mu.Unlock()
	for _, w := range entries {
		w.revoke()
	}
}

func attenuatedRevokedError() error {
	return exc.New(exc.Failed, "UiView", "this capability's access has been revoked")
}

func attenuatedNoAccessError() error {
	return exc.New(exc.Failed, "UiView", "you no longer have access to this grain")
}

// attenuatedUIView implements grain.UiView over an inner capability and rewrites
// every session-creating call's UserInfo.permissions to live ∩ mask ∩
// sessionCap. The live grant is resolved on every call (no TTL cache): a
// revoked or narrowed grant refuses or narrows immediately.
type attenuatedUIView struct {
	inner capnp.Client

	db          database.DB
	accountID   types.AccountID
	sourceGrain types.GrainID

	mask       []bool
	sessionCap []bool

	// attachmentOwner and attachmentHash are set only for a cross-grain
	// attachment membrane; every call re-checks the row exists and has not
	// been revoked/expired. Nil/empty for a claim membrane.
	attachmentOwner types.GrainID
	attachmentHash  []byte

	server   *server
	log      *slog.Logger
	registry *attenuatedCapRegistry

	// lifecycle is the server-wide revocation state for this membrane
	// (M17-16). When set, revoke delegates to it so grant/session/grain
	// revocation drops the entry from the registry as well. nil in bare unit
	// tests, where revoke still tears the membrane down locally.
	lifecycle *capLifecycle

	mu         sync.Mutex
	revoked    bool
	revokeOnce sync.Once
}

var _ grain.UiView_Server = (*attenuatedUIView)(nil)

func (a *attenuatedUIView) isRevoked() bool {
	if a.lifecycle.isRevoked() {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.revoked || !a.inner.IsValid()
}

// acquireInner returns a reference to the inner client, or refuses once the
// membrane was revoked or shut down.
func (a *attenuatedUIView) acquireInner() (capnp.Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revoked || a.lifecycle.isRevoked() || !a.inner.IsValid() {
		return capnp.Client{}, attenuatedRevokedError()
	}
	return a.inner.AddRef(), nil
}

// teardown marks the membrane revoked, releases the inner capability once and
// removes itself from the session registry. It is idempotent.
func (a *attenuatedUIView) teardown() {
	a.revokeOnce.Do(func() {
		a.mu.Lock()
		a.revoked = true
		inner := a.inner
		a.inner = capnp.Client{}
		a.mu.Unlock()
		if inner.IsValid() {
			inner.Release()
		}
		if a.registry != nil {
			a.registry.unregister(a)
		}
	})
}

// revoke marks the membrane revoked through the server lifecycle when one is
// attached (M17-16), dropping its registry entry, or tears it down directly
// (unit tests and the per-session registry's revokeAll).
func (a *attenuatedUIView) revoke() {
	if a.lifecycle != nil {
		a.lifecycle.revoke()
		return
	}
	a.teardown()
}

// Shutdown implements capnp's server shutdown hook: releasing the client (or
// ending the connection) revokes the membrane and releases the inner ref.
func (a *attenuatedUIView) Shutdown() {
	a.revoke()
}

func (a *attenuatedUIView) sourcePermissionCount(ctx context.Context) (int, bool) {
	tx, err := a.db.BeginTx(ctx)
	if err != nil {
		return 0, false
	}
	defer tx.Rollback()
	viewInfo, ok, err := tx.GrainViewInfo(a.sourceGrain)
	if err != nil || !ok {
		return 0, false
	}
	perms, err := viewInfo.Permissions()
	if err != nil {
		return 0, false
	}
	return perms.Len(), true
}

func (a *attenuatedUIView) deleteAttachmentRow(ctx context.Context) {
	if len(a.attachmentHash) == 0 {
		return
	}
	tx, err := a.db.BeginWriteTx(ctx)
	if err != nil {
		return
	}
	_, _ = tx.DeleteGrainAttachmentByHash(a.attachmentOwner, a.attachmentHash)
	_ = tx.Commit()
}

// checkAlive verifies the membrane is not revoked, its attachment row still
// exists (when it has one) and the account still holds a grant on the source
// grain. It is what getViewInfo needs: no effective permission slice.
func (a *attenuatedUIView) checkAlive(ctx context.Context) error {
	if a.isRevoked() {
		return attenuatedRevokedError()
	}
	if a.db == (database.DB{}) {
		return exc.New(exc.Failed, "UiView", "the attenuated capability has no database")
	}
	if len(a.attachmentHash) > 0 {
		tx, err := a.db.BeginTx(ctx)
		if err != nil {
			return exc.New(exc.Failed, "UiView", "could not verify the attachment")
		}
		_, found, err := tx.GrainAttachmentByHash(a.attachmentOwner, a.attachmentHash)
		tx.Rollback()
		if err != nil {
			return exc.New(exc.Failed, "UiView", "could not verify the attachment")
		}
		if !found {
			a.deleteAttachmentRow(ctx)
			return attenuatedRevokedError()
		}
	}
	n := len(a.mask)
	if len(a.sessionCap) > n {
		n = len(a.sessionCap)
	}
	tx, err := a.db.BeginTx(ctx)
	if err != nil {
		return exc.New(exc.Failed, "UiView", "could not verify access")
	}
	_, err = resolvePermissions(tx, a.accountID, a.sourceGrain, n)
	tx.Rollback()
	if errors.Is(err, ErrNoAccess) {
		if len(a.attachmentHash) > 0 {
			a.deleteAttachmentRow(ctx)
		}
		return attenuatedNoAccessError()
	}
	if err != nil {
		return exc.New(exc.Failed, "UiView", "could not verify access")
	}
	return nil
}

// checkAndEffective re-reads the live grant (and the attachment row, when
// present) and returns live ∩ mask ∩ sessionCap. No caching: revocation and
// narrowing are immediate.
func (a *attenuatedUIView) checkAndEffective(ctx context.Context, incomingPermLen int) ([]bool, error) {
	if a.isRevoked() {
		return nil, attenuatedRevokedError()
	}
	if a.db == (database.DB{}) {
		return nil, exc.New(exc.Failed, "UiView", "the attenuated capability has no database")
	}
	if len(a.attachmentHash) > 0 {
		tx, err := a.db.BeginTx(ctx)
		if err != nil {
			return nil, exc.New(exc.Failed, "UiView", "could not verify the attachment")
		}
		_, found, err := tx.GrainAttachmentByHash(a.attachmentOwner, a.attachmentHash)
		tx.Rollback()
		if err != nil {
			return nil, exc.New(exc.Failed, "UiView", "could not verify the attachment")
		}
		if !found {
			a.deleteAttachmentRow(ctx)
			return nil, attenuatedRevokedError()
		}
	}
	n := len(a.mask)
	if len(a.sessionCap) > n {
		n = len(a.sessionCap)
	}
	if incomingPermLen > n {
		n = incomingPermLen
	}
	if cached, ok := a.sourcePermissionCount(ctx); ok && cached > n {
		n = cached
	}
	tx, err := a.db.BeginTx(ctx)
	if err != nil {
		return nil, exc.New(exc.Failed, "UiView", "could not verify access")
	}
	live, err := resolvePermissions(tx, a.accountID, a.sourceGrain, n)
	tx.Rollback()
	if errors.Is(err, ErrNoAccess) {
		if len(a.attachmentHash) > 0 {
			a.deleteAttachmentRow(ctx)
		}
		return nil, attenuatedNoAccessError()
	}
	if err != nil {
		return nil, exc.New(exc.Failed, "UiView", "could not verify access")
	}
	return effectiveAttenuation(live, a.mask, a.sessionCap), nil
}

func userInfoPermissionLen(ui identity.UserInfo) int {
	if !ui.IsValid() {
		return 0
	}
	perms, err := ui.Permissions()
	if err != nil {
		return 0
	}
	return perms.Len()
}

// copyUserInfoWithPermissions copies the profile fields of src into a fresh
// UserInfo built by newUserInfo and replaces permissions with eff. Cross-
// message pointer fields are copied by the generated setters.
func copyUserInfoWithPermissions(
	newUserInfo func() (identity.UserInfo, error),
	src identity.UserInfo,
	eff []bool,
) error {
	dst, err := newUserInfo()
	if err != nil {
		return err
	}
	if src.IsValid() {
		if src.HasDisplayName() {
			if v, err := src.DisplayName(); err == nil {
				if err := dst.SetDisplayName(v); err != nil {
					return err
				}
			}
		}
		if src.HasPreferredHandle() {
			if v, err := src.PreferredHandle(); err == nil {
				if err := dst.SetPreferredHandle(v); err != nil {
					return err
				}
			}
		}
		if src.HasPictureUrl() {
			if v, err := src.PictureUrl(); err == nil {
				if err := dst.SetPictureUrl(v); err != nil {
					return err
				}
			}
		}
		dst.SetPronouns(src.Pronouns())
		if src.HasIdentityId() {
			if v, err := src.IdentityId(); err == nil {
				if err := dst.SetIdentityId(v); err != nil {
					return err
				}
			}
		}
		// M17-15: keep the acting user's Identity capability on attenuated
		// sessions too. AddRef because SetIdentity steals the reference and
		// src's message still owns its own.
		if src.HasIdentity() {
			if id := src.Identity(); id.IsValid() {
				if err := dst.SetIdentity(id.AddRef()); err != nil {
					return err
				}
			}
		}
	}
	perms, err := dst.NewPermissions(int32(len(eff)))
	if err != nil {
		return err
	}
	for i, bit := range eff {
		perms.Set(i, bit)
	}
	return nil
}

func (a *attenuatedUIView) GetViewInfo(ctx context.Context, p grain.UiView_getViewInfo) error {
	if err := a.checkAlive(ctx); err != nil {
		return err
	}
	inner, err := a.acquireInner()
	if err != nil {
		return err
	}
	defer inner.Release()
	fut, rel := grain.UiView(inner).GetViewInfo(ctx, nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return capnp.Struct(out).CopyFrom(capnp.Struct(res))
}

func (a *attenuatedUIView) NewSession(ctx context.Context, p grain.UiView_newSession) error {
	args := p.Args()
	srcUI, err := args.UserInfo()
	if err != nil {
		return exc.WrapError("UiView.newSession", err)
	}
	eff, err := a.checkAndEffective(ctx, userInfoPermissionLen(srcUI))
	if err != nil {
		return err
	}
	inner, err := a.acquireInner()
	if err != nil {
		return err
	}
	defer inner.Release()

	ctxCap := args.Context().AddRef()
	sessionType := args.SessionType()
	sessionParams, err := args.SessionParams()
	if err != nil {
		ctxCap.Release()
		return exc.WrapError("UiView.newSession", err)
	}
	tabID, err := args.TabId()
	if err != nil {
		ctxCap.Release()
		return exc.WrapError("UiView.newSession", err)
	}
	fut, rel := grain.UiView(inner).NewSession(ctx, func(params grain.UiView_newSession_Params) error {
		if err := copyUserInfoWithPermissions(params.NewUserInfo, srcUI, eff); err != nil {
			return err
		}
		if err := params.SetContext(ctxCap); err != nil {
			return err
		}
		params.SetSessionType(sessionType)
		if err := params.SetSessionParams(sessionParams); err != nil {
			return err
		}
		return params.SetTabId(tabID)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return out.SetSession(res.Session().AddRef())
}

func (a *attenuatedUIView) NewRequestSession(ctx context.Context, p grain.UiView_newRequestSession) error {
	args := p.Args()
	srcUI, err := args.UserInfo()
	if err != nil {
		return exc.WrapError("UiView.newRequestSession", err)
	}
	eff, err := a.checkAndEffective(ctx, userInfoPermissionLen(srcUI))
	if err != nil {
		return err
	}
	inner, err := a.acquireInner()
	if err != nil {
		return err
	}
	defer inner.Release()

	ctxCap := args.Context().AddRef()
	sessionType := args.SessionType()
	sessionParams, err := args.SessionParams()
	if err != nil {
		ctxCap.Release()
		return exc.WrapError("UiView.newRequestSession", err)
	}
	tabID, err := args.TabId()
	if err != nil {
		ctxCap.Release()
		return exc.WrapError("UiView.newRequestSession", err)
	}
	requestInfo, err := args.RequestInfo()
	if err != nil {
		ctxCap.Release()
		return exc.WrapError("UiView.newRequestSession", err)
	}
	fut, rel := grain.UiView(inner).NewRequestSession(ctx, func(params grain.UiView_newRequestSession_Params) error {
		if err := copyUserInfoWithPermissions(params.NewUserInfo, srcUI, eff); err != nil {
			return err
		}
		if err := params.SetContext(ctxCap); err != nil {
			return err
		}
		params.SetSessionType(sessionType)
		if err := params.SetSessionParams(sessionParams); err != nil {
			return err
		}
		if err := params.SetRequestInfo(requestInfo); err != nil {
			return err
		}
		return params.SetTabId(tabID)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return out.SetSession(res.Session().AddRef())
}

func (a *attenuatedUIView) NewOfferSession(ctx context.Context, p grain.UiView_newOfferSession) error {
	args := p.Args()
	srcUI, err := args.UserInfo()
	if err != nil {
		return exc.WrapError("UiView.newOfferSession", err)
	}
	eff, err := a.checkAndEffective(ctx, userInfoPermissionLen(srcUI))
	if err != nil {
		return err
	}
	inner, err := a.acquireInner()
	if err != nil {
		return err
	}
	defer inner.Release()

	ctxCap := args.Context().AddRef()
	sessionType := args.SessionType()
	sessionParams, err := args.SessionParams()
	if err != nil {
		ctxCap.Release()
		return exc.WrapError("UiView.newOfferSession", err)
	}
	tabID, err := args.TabId()
	if err != nil {
		ctxCap.Release()
		return exc.WrapError("UiView.newOfferSession", err)
	}
	offer := args.Offer().AddRef()
	descriptor, err := args.Descriptor()
	if err != nil {
		ctxCap.Release()
		offer.Release()
		return exc.WrapError("UiView.newOfferSession", err)
	}
	fut, rel := grain.UiView(inner).NewOfferSession(ctx, func(params grain.UiView_newOfferSession_Params) error {
		if err := copyUserInfoWithPermissions(params.NewUserInfo, srcUI, eff); err != nil {
			return err
		}
		if err := params.SetContext(ctxCap); err != nil {
			return err
		}
		params.SetSessionType(sessionType)
		if err := params.SetSessionParams(sessionParams); err != nil {
			return err
		}
		if err := params.SetOffer(offer); err != nil {
			return err
		}
		if err := params.SetDescriptor(descriptor); err != nil {
			return err
		}
		return params.SetTabId(tabID)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return err
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return out.SetSession(res.Session().AddRef())
}
