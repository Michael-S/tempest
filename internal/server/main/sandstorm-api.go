package servermain

import (
	"context"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	cpserver "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/capnp/grain"
)

type sandstormApiImpl struct{}

func (sandstormApiImpl) DeprecatedPublish(context.Context, grain.SandstormApi_deprecatedPublish) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "unimplemented")
}

func (sandstormApiImpl) DeprecatedRegisterAction(context.Context, grain.SandstormApi_deprecatedRegisterAction) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "unimplemented")
}

func (sandstormApiImpl) ShareCap(context.Context, grain.SandstormApi_shareCap) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}

func (sandstormApiImpl) ShareView(context.Context, grain.SandstormApi_shareView) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
func (sandstormApiImpl) Save(context.Context, grain.SandstormApi_save) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
func (sandstormApiImpl) Restore(context.Context, grain.SandstormApi_restore) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
func (sandstormApiImpl) Drop(context.Context, grain.SandstormApi_drop) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
func (sandstormApiImpl) Deleted(context.Context, grain.SandstormApi_deleted) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
func (sandstormApiImpl) StayAwake(context.Context, grain.SandstormApi_stayAwake) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
func (sandstormApiImpl) BackgroundActivity(context.Context, grain.SandstormApi_backgroundActivity) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
func (sandstormApiImpl) GetIdentityId(_ context.Context, p grain.SandstormApi_getIdentityId) error {
	// The argument is a capability, not data: snapshot it and look at the
	// brand to see whether it is one of ours. A capability from another
	// server (or a proxy) cannot be mapped to a local account id, and
	// guessing would be worse than saying so.
	snapshot := capnp.Client(p.Args().Identity()).Snapshot()
	defer snapshot.Release()
	srv, ok := cpserver.IsServer(snapshot.Brand())
	if !ok {
		return exc.New(exc.Unimplemented, "SandstormApi",
			"getIdentityId: identity is not a local identity")
	}
	id, ok := srv.(identityImpl)
	if !ok {
		return exc.New(exc.Unimplemented, "SandstormApi",
			"getIdentityId: identity is from another server")
	}
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	// The same 32-byte digest that UserInfo.identityId carries; see
	// identityIDForAccount for why it is a digest and not the account id.
	return res.SetId(identityIDForAccount(id.accountID))
}
func (sandstormApiImpl) Schedule(context.Context, grain.SandstormApi_schedule) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}
