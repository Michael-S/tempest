package servermain

import (
	"context"
	"crypto/sha256"
	"sync"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// identityIDForAccount derives the identity id an app sees for an account.
// Two properties are load-bearing:
//
//   - It must be exactly 32 bytes. The schema says the id is a SHA-256 digest,
//     and sandstorm-http-bridge asserts that length (textIdentityId() in
//     sandstorm-http-bridge.c++, which hex-encodes the first 16 bytes into
//     X-Sandstorm-User-Id). The bridge aborts on any other length, so the raw
//     account id - a 22-character base64url string - can never be sent as-is.
//   - It is a one-way digest of the account id, so app code that only needs a
//     stable identifier is not handed the account id that appears in URLs and
//     session cookies.
//
// UserInfo.identityId and SandstormApi.getIdentityId must both use this
// helper: apps compare the two values, and sandstorm-http-bridge maps one
// back to the other.
func identityIDForAccount(accountID types.AccountID) []byte {
	sum := sha256.Sum256([]byte(accountID))
	return sum[:]
}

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

	// session, when non-nil, is the app session this capability was handed
	// to in UserInfo.identity (M17-15). SessionContext.Shutdown revokes it,
	// so a capability the app kept after the session ended refuses calls.
	session *identitySession
}

// identitySession is the revocation state of one session-scoped Identity
// capability. It is shared by the capability and the session context so
// ending the session drops the capability (M17-15 R4). M17-16 also attaches a
// server registry lifecycle so session revocation and account disable/delete
// revoke the capability on an already-open app connection.
type identitySession struct {
	mu        sync.Mutex
	revoked   bool
	lifecycle *capLifecycle
}

// setRevoked marks the session ended. It is idempotent and nil-safe. It is
// the release handle of the lifecycle attached by attachLifecycle.
func (s *identitySession) setRevoked() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.revoked = true
	s.mu.Unlock()
}

// revoke marks the session ended through the lifecycle when one is attached
// (M17-16), so the registry entry is dropped too; otherwise it sets the flag
// directly.
func (s *identitySession) revoke() {
	if s == nil {
		return
	}
	s.mu.Lock()
	l := s.lifecycle
	s.mu.Unlock()
	if l != nil {
		l.revoke()
		return
	}
	s.setRevoked()
}

// attachLifecycle records the server registry lifecycle for this capability.
// It is idempotent and nil-safe; the caller creates it only when the identity
// capability is actually handed to a session.
func (s *identitySession) attachLifecycle(l *capLifecycle) {
	if s == nil || l == nil {
		return
	}
	s.mu.Lock()
	if s.lifecycle == nil {
		s.lifecycle = l
	}
	s.mu.Unlock()
}

// isRevoked reports whether the session that owns the capability has ended.
// A nil session means the capability is not session-scoped (identityForAccount
// callers such as powerbox contacts and tests).
func (s *identitySession) isRevoked() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	revoked := s.revoked
	l := s.lifecycle
	s.mu.Unlock()
	return revoked || l.isRevoked()
}

func identitySessionRevokedError() error {
	return exc.New(exc.Failed, "Identity", "this identity capability is no longer valid")
}

func (id identityImpl) GetProfile(ctx context.Context, p identity.Identity_getProfile) error {
	if id.session.isRevoked() {
		return identitySessionRevokedError()
	}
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
	return s.identityForProfile(accountID, profile, nil), nil
}

// identityForProfile builds an Identity capability from an already-read
// profile. session, when non-nil, is the app session the capability is handed
// to in UserInfo.identity; the session's Shutdown revokes it (M17-15 R4).
func (s *server) identityForProfile(
	accountID types.AccountID,
	profile identity.Profile,
	session *identitySession,
) identity.Identity {
	return identity.Identity_ServerToClient(identityImpl{
		profile:   profile,
		accountID: accountID,
		server:    s,
		session:   session,
	})
}
