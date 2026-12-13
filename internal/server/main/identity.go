package servermain

import (
	"context"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// Implementation of identity.Identity. getProfile() returns the stored
// profile, with the picture injected as a fresh StaticAsset pointing at the
// public avatar route.
//
// The stored profile deliberately carries no capability: accounts.profile is
// encoded with capnp.Canonicalize, which cannot represent one. The picture is
// therefore attached when the profile is handed out, not when it is written.
type identityImpl struct {
	profile   identity.Profile
	accountID types.AccountID
	server    *server
}

func (id identityImpl) GetProfile(ctx context.Context, p identity.Identity_getProfile) error {
	res, err := p.AllocResults()
	if err != nil {
		return err
	}

	// Build a fresh message so the picture capability is owned by this
	// result, not by the (capability-free) stored profile.
	msg, seg := capnp.NewSingleSegmentMessage(nil)
	defer msg.Release()
	profile, err := identity.NewRootProfile(seg)
	if err != nil {
		return err
	}
	displayName, err := id.profile.DisplayName()
	if err != nil {
		return err
	}
	if err := profile.SetDisplayName(displayName); err != nil {
		return err
	}
	handle, err := id.profile.PreferredHandle()
	if err != nil {
		return err
	}
	if err := profile.SetPreferredHandle(handle); err != nil {
		return err
	}
	profile.SetPronouns(id.profile.Pronouns())
	if id.server != nil && id.server.avatarExists(id.accountID) {
		if err := profile.SetPicture(id.server.avatarAsset(id.accountID)); err != nil {
			return err
		}
	}
	return res.SetProfile(profile)
}

// avatarAsset is the Util.StaticAsset behind Profile.picture. It names the
// 64px avatar; apps that want a larger one can derive the URL, but the
// schema promises a picture "appropriate for displaying in a 64x64 context".
type avatarAsset struct {
	protocol util.StaticAsset_Protocol
	hostPath string
}

func (a avatarAsset) GetUrl(ctx context.Context, p util.StaticAsset_getUrl) error {
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	res.SetProtocol(a.protocol)
	return res.SetHostPath(a.hostPath)
}

// avatarAsset returns a capability for accountID's 64px avatar. Callers must
// only attach it after avatarExists says there is a file; the route answers
// 404 otherwise.
func (s *server) avatarAsset(accountID types.AccountID) util.StaticAsset {
	protocol := util.StaticAsset_Protocol_http
	if s.cfg.HTTP.DefaultTLS {
		protocol = util.StaticAsset_Protocol_https
	}
	return util.StaticAsset_ServerToClient(avatarAsset{
		protocol: protocol,
		hostPath: s.cfg.HTTP.RootDomain + "/avatar/" + string(accountID) + "/64",
	})
}

// identityForAccount builds an Identity capability for an account. It is a
// method on server (rather than the free function suggested by M3-03 R5)
// because Profile.picture needs the server's scheme and root domain.
func (s *server) identityForAccount(tx database.Tx, accountID types.AccountID) (identity.Identity, error) {
	profile, err := tx.AccountProfile(accountID)
	if err != nil {
		return identity.Identity{}, err
	}
	return identity.Identity_ServerToClient(identityImpl{
		profile:   profile,
		accountID: accountID,
		server:    s,
	}), nil
}
