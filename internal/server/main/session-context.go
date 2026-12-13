package servermain

import (
	"context"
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

	// accountID and grainID identify whose session this is. tieToUser
	// re-checks the live grant for this account on this grain on every
	// call on the tied capability; perms above is only a snapshot taken
	// when the session was created.
	accountID types.AccountID
	grainID   types.GrainID

	// server is the database owner used by the permission re-check. It is
	// nil in unit tests that only exercise getSharedPermissions.
	server *server

	// now is the injected clock for the tied-permission cache (see
	// tied.go). nil means time.Now.
	now func() time.Time
}

func (c sessionCtxImpl) GetSharedPermissions(ctx context.Context, p grain.SessionContext_getSharedPermissions) error {
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	perms := append([]bool(nil), c.perms...)
	return res.SetVar(utilcp.Getter_ServerToClient(permsGetter{perms: perms}))
}

func (c sessionCtxImpl) TieToUser(ctx context.Context, p grain.SessionContext_tieToUser) error {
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
			log:       c.server.log,
			now:       c.now,
			ttl:       tiedPermissionTTL,
		},
		log: c.server.log,
	}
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

func (sessionCtxImpl) Offer(context.Context, grain.SessionContext_offer) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}

func (sessionCtxImpl) Request(context.Context, grain.SessionContext_request) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}

func (sessionCtxImpl) ClaimRequest(context.Context, grain.SessionContext_claimRequest) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}

func (sessionCtxImpl) FulfillRequest(context.Context, grain.SessionContext_fulfillRequest) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}

func (sessionCtxImpl) Close(context.Context, grain.SessionContext_close) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}

func (sessionCtxImpl) OpenView(context.Context, grain.SessionContext_openView) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}

func (sessionCtxImpl) Activity(context.Context, grain.SessionContext_activity) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}

// permsGetter is the read-only Util.Getter(Identity.PermissionSet) handed to
// the app by SessionContext.getSharedPermissions. The value is fixed for the
// session's lifetime, so subscribe() reports Unimplemented rather than
// installing a subscriber that would never fire.
type permsGetter struct {
	perms []bool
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

func (permsGetter) Subscribe(context.Context, utilcp.Getter_subscribe) error {
	return exc.New(
		exc.Unimplemented,
		"SessionContext.getSharedPermissions.subscribe",
		"live permission updates are not implemented yet; poll get() instead",
	)
}

func (permsGetter) Shutdown() {}
