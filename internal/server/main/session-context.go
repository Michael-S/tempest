package servermain

import (
	"context"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
)

type sessionCtxImpl struct {
	// perms is the permission set the session was created with: the exact
	// list passed to UserInfo.permissions in the session's newSession()
	// call. It is immutable for the lifetime of the session; a grant change
	// produces a new session (see the permissions part of the grain session
	// cache key).
	perms []bool
}

func (c sessionCtxImpl) GetSharedPermissions(ctx context.Context, p grain.SessionContext_getSharedPermissions) error {
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	perms := append([]bool(nil), c.perms...)
	return res.SetVar(utilcp.Getter_ServerToClient(permsGetter{perms: perms}))
}

func (sessionCtxImpl) TieToUser(context.Context, grain.SessionContext_tieToUser) error {
	return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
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
