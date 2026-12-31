package servermain

import (
	"context"
	"errors"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
)

type sessionCtxImpl struct {
	// perms is the permission set the session was created with: the exact
	// list passed to UserInfo.permissions in the session's newSession()
	// call. It is immutable for the lifetime of the session; a grant change
	// produces a new session (see the permissions part of the grain session
	// cache key).
	perms []bool

	// permissionCap, when non-nil, bounds tieToUser: a tied capability may
	// not require a permission outside this set. API token sessions set it
	// to the token's fixed permissions so a restricted token cannot borrow
	// the account's wider live grant (M6-03b). Ordinary sessions leave it
	// nil and trust the account's live grant.
	permissionCap []bool

	// accountID and grainID identify whose session this is. tieToUser
	// re-checks the live grant for this account on this grain on every
	// call on the tied capability; perms above is only a snapshot taken
	// when the session was created.
	accountID types.AccountID
	grainID   types.GrainID

	// sessionID is session.IDKey of the user session behind this grain
	// session. Powerbox tokens are bound to it (M4-04a), and the grain's
	// connection carries the same value as the shell's, so a token minted
	// on one is claimable on the other.
	sessionID string

	// server is the database owner used by the permission re-check. It is
	// nil in unit tests that only exercise getSharedPermissions.
	server *server

	// now is the injected clock for the tied-permission cache (see
	// tied.go). nil means time.Now.
	now func() time.Time

	// opened remembers the non-root keyring entries this session created with
	// openView, so close can remove them (viewregistry.go). nil means the
	// session tracks nothing, which is only the case in unit tests.
	opened *openedViews

	// subs owns this session's getSharedPermissions subscriptions, so the end
	// of the session stops their pollers (permwatch.go). nil means the session
	// has no observer registry, again only in unit tests.
	subs *sessionWatch

	// caps tracks the attenuated capabilities this session handed to the app
	// (M17-13) so close and shutdown revoke them and release their inner
	// references. nil is valid in unit tests (no registration, checks still
	// enforced).
	caps *attenuatedCapRegistry

	// identity is the revocation state of the Identity capability handed to
	// this session in UserInfo.identity (M17-15). Shutdown revokes it so a
	// capability the app kept does not outlive the session. nil is valid in
	// unit tests and for sessions that were given no identity.
	identity *identitySession

	// lifecycle is the server-wide revocation state of this session context
	// (M17-16). Every RPC checks it, so a revoked session, disabled account,
	// removed grant or trashed grain makes the app's next call fail promptly
	// on an already-open connection. nil is valid in unit tests.
	lifecycle *capLifecycle
}

// ensureLive refuses a SessionContext call once its lifecycle was revoked.
// op names the method in the exception.
func (c sessionCtxImpl) ensureLive(op string) error {
	if c.lifecycle.isRevoked() {
		return exc.New(exc.Failed, op, "this session has ended or been revoked")
	}
	return nil
}

// trackCapability registers a capability this session hands to the app with
// the server registry (M17-16). A session context with no server (unit tests)
// still gets a locally revocable lifecycle.
func (c sessionCtxImpl) trackCapability(keys capKeys, kind string, release func()) *capLifecycle {
	if c.server == nil {
		return &capLifecycle{keys: keys, kind: kind, release: release}
	}
	return c.server.trackCapability(keys, kind, release)
}

// teardown ends the session's platform resources: the permission
// subscriptions, the attenuated capabilities it handed out, its identity
// capability and the other capabilities tracked for this grain session
// (M17-16). Scoping the registry sweep to the grain as well as the user
// session matters: one user session can have open grain sessions for several
// grains, and ending this one must not revoke the others.
func (c sessionCtxImpl) teardown() {
	c.subs.close()
	if c.caps != nil {
		c.caps.revokeAll("shutdown")
	}
	c.identity.revoke()
	if c.server != nil && c.sessionID != "" {
		c.server.revokeCapabilities(capFilter{
			grainID:   c.grainID,
			sessionID: c.sessionID,
		})
	}
}

func (c sessionCtxImpl) GetSharedPermissions(ctx context.Context, p grain.SessionContext_getSharedPermissions) error {
	if err := c.ensureLive("SessionContext.getSharedPermissions"); err != nil {
		return err
	}
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	perms := append([]bool(nil), c.perms...)
	return res.SetVar(utilcp.Getter_ServerToClient(permsGetter{perms: perms, subs: c.subs}))
}

// Shutdown releases the session's permission subscriptions and revokes any
// attenuated capabilities the session handed out (M17-13). The session
// context is dropped when the app's session ends, and a poller that outlived
// it would leak a goroutine and a setter capability (R4).
//
// M17-16: Shutdown goes through the lifecycle so it also unregisters the
// session from the server capability registry and revokes the rest of the
// session's tracked capabilities exactly once.
func (c sessionCtxImpl) Shutdown() {
	if c.lifecycle != nil {
		c.lifecycle.revoke()
		return
	}
	c.teardown()
}

func (c sessionCtxImpl) TieToUser(ctx context.Context, p grain.SessionContext_tieToUser) error {
	if err := c.ensureLive("SessionContext.tieToUser"); err != nil {
		return err
	}
	args := p.Args()
	if !args.HasCap() {
		return exc.New(exc.Failed, "tieToUser", "no capability to tie")
	}
	if c.server == nil {
		return exc.New(
			exc.Failed,
			"tieToUser",
			"session context has no server to re-check permissions against",
		)
	}

	requiredList, err := args.RequiredPermissions()
	if err != nil {
		return err
	}
	required := make([]bool, requiredList.Len())
	for i := range required {
		required[i] = requiredList.At(i)
	}

	// Take our own reference to the capability before the params message
	// (and its cap table) is released. Snapshot holds a reference of its
	// own, so the original client reference can be dropped immediately.
	inner := args.Cap().AddRef()
	snap := inner.Snapshot()
	inner.Release()
	if !snap.IsValid() {
		return exc.New(exc.Failed, "tieToUser", "capability resolved to null")
	}

	hook := &tiedHook{
		inner: &snap,
		check: &tiedPermissions{
			db:        c.server.db,
			accountID: c.accountID,
			grainID:   c.grainID,
			required:  required,
			cap:       c.permissionCap,
			log:       c.server.log,
			now:       c.now,
			ttl:       tiedPermissionTTL,
		},
		log: c.server.log,
	}
	// M17-16: track the tied capability so grant removal, session
	// revocation or grain trash revokes it on the next call without waiting
	// out the permission cache TTL.
	hook.lifecycle = c.trackCapability(capKeys{
		grainID:   c.grainID,
		accountID: c.accountID,
		sessionID: c.sessionID,
	}, "tied-capability", hook.teardown)
	tied := capnp.NewClient(hook)

	res, err := p.AllocResults()
	if err != nil {
		tied.Release()
		return err
	}
	if err := res.SetTiedCap(tied); err != nil {
		tied.Release()
		return err
	}
	// SetTiedCap hands the reference to the results message's cap table,
	// which releases it when the message is released. Do not release it
	// here as well.
	return nil
}

// Offer implements SessionContext.offer (M4-04b). It registers the capability
// as a powerbox offer bound to this session and pushes it to every shell
// connection the same user session has open. The app's call returns as soon as
// the registration exists: delivery runs in the background, and a shell that
// was not subscribed (a reload) catches up through ExternalApi.pendingOffers.
//
// The capability is implicitly tied to the user as far as the platform is
// concerned: the registration is bound to (account, grain, session) and the
// keyring attach on acceptance re-resolves the user's live permissions.
func (c sessionCtxImpl) Offer(ctx context.Context, p grain.SessionContext_offer) error {
	if err := c.ensureLive("SessionContext.offer"); err != nil {
		return err
	}
	args := p.Args()
	if c.server == nil {
		return exc.New(exc.Failed, "SessionContext.offer",
			"session context has no server to register an offer with")
	}
	if !args.HasCap() {
		return exc.New(exc.Failed, "SessionContext.offer", "no capability to offer")
	}

	// Copy everything out of the params message: p.Go() releases it and its
	// cap table, so nothing below may point into it. addOffer itself copies
	// the descriptor and display info into a message the registry owns.
	requiredList, err := args.RequiredPermissions()
	if err != nil {
		return exc.WrapError("SessionContext.offer", err)
	}
	required := make([]bool, requiredList.Len())
	for i := range required {
		required[i] = requiredList.At(i)
	}
	descriptor, err := args.Descriptor()
	if err != nil {
		return exc.WrapError("SessionContext.offer", err)
	}
	display, err := args.DisplayInfo()
	if err != nil {
		return exc.WrapError("SessionContext.offer", err)
	}

	bindings := powerboxBindings{
		accountID: c.accountID,
		grainID:   c.grainID,
		sessionID: c.sessionID,
	}
	client := args.Cap().AddRef()
	token, err := c.server.powerbox.addOffer(bindings, required, descriptor, display, client)
	if err != nil {
		client.Release()
		return exc.WrapError("SessionContext.offer: registering the offer", err)
	}

	p.Go()
	// The call's own context ends when it returns; delivery is bounded by
	// the shell capability's connection, not by this call. Never blocks the
	// app, and the token is never logged.
	go c.server.powerbox.deliverOffer(context.Background(), token, bindings, c.server.log) //nolint:gosec // detached on purpose so the app call never blocks
	return nil
}

// Request implements SessionContext.request. It stays unimplemented on
// purpose, as in Sandstorm: the postMessage request API plus claimRequest is
// the supported path, and a half-working direct call would let an app skip the
// user's choice entirely.
func (sessionCtxImpl) Request(context.Context, grain.SessionContext_request) error {
	return exc.New(exc.Unimplemented, "SessionContext.request",
		"SessionContext.request is unimplemented; use the postMessage powerbox request API and claim the token with SessionContext.claimRequest")
}

// ClaimRequest implements SessionContext.claimRequest: it exchanges the token
// the shell posted into the requesting app (M4-04c) for the capability the user
// picked.
//
// The token is single use and bound to this grain's session, and the claim is
// gated on the account's live permissions: the app names the permissions it
// requires, and the user must hold every one of them on *this* grain right
// now. The returned capability is wrapped in the same tie membrane as
// tieToUser, so losing the grant later revokes it on the next call.
func (c sessionCtxImpl) ClaimRequest(ctx context.Context, p grain.SessionContext_claimRequest) error {
	if err := c.ensureLive("SessionContext.claimRequest"); err != nil {
		return err
	}
	if c.server == nil {
		return exc.New(exc.Failed, "SessionContext.claimRequest",
			"session context has no server to claim a request from")
	}
	args := p.Args()
	token, err := args.RequestToken()
	if err != nil {
		return exc.WrapError("SessionContext.claimRequest", err)
	}
	requiredList, err := args.RequiredPermissions()
	if err != nil {
		return exc.WrapError("SessionContext.claimRequest", err)
	}
	required := make([]bool, requiredList.Len())
	for i := range required {
		required[i] = requiredList.At(i)
	}

	bindings := powerboxBindings{
		accountID: c.accountID,
		grainID:   c.grainID,
		sessionID: c.sessionID,
	}
	entry, err := c.server.powerbox.takeRequest(token, bindings)
	if err != nil {
		return exc.WrapError("SessionContext.claimRequest", err)
	}
	// The registry handed over its reference. Every path below either passes
	// it to the results message or releases it.
	client := entry.cap
	handed := false
	defer func() {
		if !handed && client.IsValid() {
			client.Release()
		}
	}()

	// Clamp with the *current* database resolution, not the permission set
	// cached in the session (Pitfall): a grant revoked since login must
	// refuse the claim.
	tx, err := c.server.db.BeginTx(ctx)
	if err != nil {
		return exc.WrapError("SessionContext.claimRequest", err)
	}
	perms, err := resolvePermissions(tx, c.accountID, c.grainID, len(required))
	var (
		viewPermCount int
		viewPermKnown bool
	)
	if err == nil {
		if viewInfo, ok, verr := tx.GrainViewInfo(c.grainID); verr == nil && ok {
			if permList, perr := viewInfo.Permissions(); perr == nil {
				viewPermCount = permList.Len()
				viewPermKnown = true
			}
		}
	}
	tx.Rollback()
	if errors.Is(err, ErrNoAccess) {
		return exc.New(exc.Failed, "SessionContext.claimRequest",
			"you no longer have access to this grain")
	}
	if err != nil {
		return exc.WrapError("SessionContext.claimRequest", err)
	}
	for i, needed := range required {
		if !needed {
			continue
		}
		if i >= len(perms) || !perms[i] {
			return exc.New(exc.Failed, "SessionContext.claimRequest",
				"you no longer hold a permission this request requires")
		}
		// A restricted API token session may not borrow permissions outside
		// its token's set (M6-03b).
		if c.permissionCap != nil && (i >= len(c.permissionCap) || !c.permissionCap[i]) {
			return exc.New(exc.Failed, "SessionContext.claimRequest",
				"the API token does not grant a permission this request requires")
		}
	}

	// A non-zero requiredPermissions mask attenuates the claimed capability
	// (M17-13): the returned capability caps every session's permissions to
	// live ∩ mask ∩ sessionCap and re-checks the live grant on each call. An
	// empty or all-false mask keeps the existing tieToUser-style gate.
	mask, active := permissionMask(required)
	if active && viewPermKnown && len(required) > viewPermCount {
		return exc.New(exc.Failed, "SessionContext.claimRequest",
			"the requested permission mask is broader than the app's permission list")
	}
	if active && entry.isUiView {
		att := &attenuatedUIView{
			inner:       client,
			db:          c.server.db,
			accountID:   c.accountID,
			sourceGrain: c.grainID,
			mask:        mask,
			sessionCap:  c.permissionCap,
			server:      c.server,
			log:         c.server.log,
			registry:    c.caps,
		}
		// M17-16: register the claimed membrane so grant removal, session
		// revocation or grain trash revokes it on an already-open connection.
		att.lifecycle = c.trackCapability(capKeys{
			grainID:   c.grainID,
			accountID: c.accountID,
			sessionID: c.sessionID,
		}, "claimed-view", att.teardown)
		res, err := p.AllocResults()
		if err != nil {
			return err
		}
		wrapped := grain.UiView_ServerToClient(att)
		if err := res.SetCap(capnp.Client(wrapped)); err != nil {
			wrapped.Release()
			// wrapped.Release revoked att and released the inner ref;
			// stop the deferred cleanup from releasing it a second time.
			client = capnp.Client{}
			return err
		}
		if c.caps != nil {
			c.caps.register(att)
		}
		// SetCap hands the reference to the results message's cap table.
		handed = true
		return nil
	}

	// Tie the capability to the user: every call re-checks the live grant on
	// this grain, and an empty required set still needs a grant to exist.
	snapshot := client.Snapshot()
	client.Release()
	tiedRequired := required
	tiedCap := c.permissionCap
	if active {
		// Non-UiView capabilities cannot be attenuated by rewriting a
		// session; the tie gate carries the mask instead: require the mask
		// bits and intersect the session cap with it.
		tiedRequired = mask
		if c.permissionCap != nil {
			tiedCap = intersectPermissions(c.permissionCap, mask)
		} else {
			tiedCap = mask
		}
	}
	hook := &tiedHook{
		inner: &snapshot,
		check: &tiedPermissions{
			db:        c.server.db,
			accountID: c.accountID,
			grainID:   c.grainID,
			required:  tiedRequired,
			cap:       tiedCap,
			log:       c.server.log,
			now:       c.now,
			ttl:       tiedPermissionTTL,
		},
		log: c.server.log,
	}
	hook.lifecycle = c.trackCapability(capKeys{
		grainID:   c.grainID,
		accountID: c.accountID,
		sessionID: c.sessionID,
	}, "claimed-capability", hook.teardown)
	tied := capnp.NewClient(hook)

	res, err := p.AllocResults()
	if err != nil {
		tied.Release()
		return err
	}
	if err := res.SetCap(tied); err != nil {
		tied.Release()
		return err
	}
	// SetCap hands the reference to the results message's cap table, which
	// releases it when the message is released. Do not release it here too.
	handed = true
	return nil
}

func (sessionCtxImpl) FulfillRequest(context.Context, grain.SessionContext_fulfillRequest) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "fulfillRequest is not implemented")
}

func (c sessionCtxImpl) Activity(ctx context.Context, p grain.SessionContext_activity) error {
	if err := c.ensureLive("SessionContext.activity"); err != nil {
		return err
	}
	if c.server == nil {
		return exc.New(exc.Failed, "activity",
			"session context has no server to record activity against")
	}
	ev, err := p.Args().Event()
	if err != nil {
		return err
	}
	tx, err := c.server.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	owner, err := tx.GrainOwner(c.grainID)
	if err != nil {
		return err
	}
	// The acting account comes from the session, not from the event: the
	// event lists users it concerns, not who triggered it.
	mentions, err := recordActivity(tx, c.server.log, c.grainID, owner, c.accountID, ev, false)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Queue the digest after the rows are committed: the notifier reads them
	// back, so it must not race this transaction (M4-06b R3).
	c.server.notifier.enqueueAll(mentions)
	return nil
}

// permsGetter is the Util.Getter(Identity.PermissionSet) handed to the app by
// SessionContext.getSharedPermissions. get() reports the session's permission
// snapshot; subscribe() (M4-02b) watches the live grant through a poller, so an
// app that lost its access learns about it without polling itself.
type permsGetter struct {
	perms []bool

	// subs is the session's subscription group. nil means this session has no
	// observer (a bare unit-test context), and subscribe says so instead of
	// installing a subscriber that could never fire.
	subs *sessionWatch
}

func (g permsGetter) Get(ctx context.Context, p utilcp.Getter_get) error {
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	// Identity.PermissionSet is List(Bool) -> capnp.BitList. The list must
	// live in the results message, or the returned pointer dangles once the
	// call returns.
	lst, err := capnp.NewBitList(res.Segment(), int32(len(g.perms)))
	if err != nil {
		return err
	}
	for i, b := range g.perms {
		lst.Set(i, b)
	}
	return res.SetValue(lst.ToPtr())
}

// Subscribe implements Util.Getter.subscribe: the app's setter is called with
// the current value (from the poller, so it never re-enters the app inside
// this call) and again whenever the account's permissions on the grain change.
// Dropping the returned handle stops it.
func (g permsGetter) Subscribe(ctx context.Context, p utilcp.Getter_subscribe) error {
	if g.subs == nil {
		return exc.New(
			exc.Failed,
			"SessionContext.getSharedPermissions.subscribe",
			"this session context cannot observe permissions; poll get() instead",
		)
	}
	if !p.Args().HasSetter() {
		return exc.New(
			exc.Failed,
			"SessionContext.getSharedPermissions.subscribe",
			"no setter capability to call",
		)
	}
	// AddRef: the params message owns its cap table entry only until the call
	// returns; the subscription needs a reference of its own.
	setter := p.Args().Setter().AddRef()

	sub, err := g.subs.subscribe(setter)
	if err != nil {
		setter.Release()
		return err
	}
	handle := utilcp.Handle_ServerToClient(permWatchHandle{sub: sub})
	res, err := p.AllocResults()
	if err != nil {
		handle.Release()
		sub.remove()
		return err
	}
	if err := res.SetHandle(handle); err != nil {
		handle.Release()
		sub.remove()
		return err
	}
	// SetHandle hands the reference to the results message's cap table, which
	// releases it when the message is released. Do not release it here too.
	return nil
}

func (permsGetter) Shutdown() {}
