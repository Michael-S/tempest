package servermain

import (
	"context"
	"time"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/external"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/util/exn"
)

// adminSessionImpl is the capability ExternalApi.getSessions hands to an
// admin (M3-09). It is per-connection and deliberately not savable into
// SandstormApi.save: the role is re-checked from the database on every call,
// so a demoted admin loses the ability on their next request even though this
// capability object is still alive.
type adminSessionImpl struct {
	api externalApiImpl
}

// actor resolves the caller's account and verifies its current role. Every
// method starts here, so a forged client that holds an AdminSession it was
// never given still cannot act (M3-09's defence in depth).
func (a adminSessionImpl) actor(tx database.Tx) (types.AccountID, error) {
	accountID, err := tx.CredentialAccount(a.api.userSession.Credential)
	if err != nil {
		return "", err
	}
	if err := authorizeAdmin(tx, accountID); err != nil {
		return "", err
	}
	return accountID, nil
}

// Users pushes every account, keyed by account id. Unlike UserSession.findAccounts
// this is the full listing, and it fills AccountInfo.role and .disabled so the
// caller can drive setRole/disable.
func (a adminSessionImpl) Users(ctx context.Context, p external.AdminSession_users) error {
	p.Go()
	into := p.Args().Into()
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := a.api.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		if _, err := a.actor(tx); err != nil {
			throw(err)
		}
		accounts, _, err := tx.ListAccounts("", 0, 0)
		throw(err)
		throw(tx.Commit())

		throw(into.Clear(ctx, nil))
		for _, account := range accounts {
			throw(into.Upsert(ctx, func(kv utilcp.KeyValue) error {
				key, err := capnp.NewText(kv.Segment(), string(account.ID))
				if err != nil {
					return err
				}
				_ = kv.SetKey(key.ToPtr())
				info, err := external.NewAccountInfo(kv.Segment())
				if err != nil {
					return err
				}
				if err := info.SetId(string(account.ID)); err != nil {
					return err
				}
				if err := info.SetDisplayName(account.DisplayName); err != nil {
					return err
				}
				if err := info.SetHandle(account.Handle); err != nil {
					return err
				}
				if err := info.SetEmail(account.Email); err != nil {
					return err
				}
				if err := info.SetRole(string(account.Role)); err != nil {
					return err
				}
				info.SetDisabled(account.Disabled)
				_ = kv.SetValue(info.ToPtr())
				return nil
			}))
		}
		fut, rel := into.Ready(ctx, nil)
		defer rel()
		throw(into.WaitStreaming())
		_, err = fut.Struct()
		throw(err)
	})
}

// SetRole changes an account's role. The same guards as the HTML panel apply:
// the role must be valid, the target must exist, and an admin may not change
// their own role.
func (a adminSessionImpl) SetRole(ctx context.Context, p external.AdminSession_setRole) error {
	return exn.Try0(func(throw exn.Thrower) {
		accountID, err := p.Args().AccountId()
		throw(err)
		role, err := p.Args().Role()
		throw(err)
		tx, err := a.api.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		actor, err := a.actor(tx)
		throw(err)
		err = adminChangeRole(a.api.server, tx, actor, types.AccountID(accountID), types.Role(role))
		if err != nil {
			// The shared sentinel is a plain error (ErrAdminSelfAction,
			// ErrInvalidRole, database.ErrNoSuchAccount); hand its text to
			// the client rather than wrapping it in a capnp type name.
			throw(err)
		}
		throw(tx.Commit())
	})
}

// Disable disables or re-enables an account and revokes its live sessions
// when disabling, exactly as POST /admin/users/{id}/disable does.
func (a adminSessionImpl) Disable(ctx context.Context, p external.AdminSession_disable) error {
	return exn.Try0(func(throw exn.Thrower) {
		accountID, err := p.Args().AccountId()
		throw(err)
		disabled := p.Args().Disabled()
		tx, err := a.api.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		actor, err := a.actor(tx)
		throw(err)
		sessionIDs, err := adminChangeDisabled(
			a.api.server, tx, actor, types.AccountID(accountID), disabled, time.Now(),
		)
		throw(err)
		throw(tx.Commit())
		if disabled {
			for _, id := range sessionIDs {
				a.api.server.sessionValidator.MarkRevoked(id)
			}
			a.api.server.revokeCapabilities(capFilter{accountID: types.AccountID(accountID)})
		}
	})
}

// DeleteUser deletes an account, purging its grains or transferring them to
// the calling admin first (see the schema comment).
func (a adminSessionImpl) DeleteUser(ctx context.Context, p external.AdminSession_deleteUser) error {
	return exn.Try0(func(throw exn.Thrower) {
		accountID, err := p.Args().AccountId()
		throw(err)
		deleteGrains := p.Args().DeleteGrains()

		// Resolve and authorize the actor in a short transaction, then
		// release it before any purge runs (purgeGrain writes in its own
		// transactions).
		tx, err := a.api.server.db.BeginWriteTx(ctx)
		throw(err)
		actor, actorErr := a.actor(tx)
		tx.Rollback()
		throw(actorErr)

		sessionIDs, _, err := a.api.server.adminDeleteUser(
			actor, types.AccountID(accountID), deleteGrains)
		throw(err)
		for _, id := range sessionIDs {
			a.api.server.sessionValidator.MarkRevoked(id)
		}
	})
}

// Stats reports the server-wide counters. diskBytes is a best-effort walk of
// the grain and package data directories, done after the read transaction is
// closed.
func (a adminSessionImpl) Stats(ctx context.Context, p external.AdminSession_stats) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		tx, err := a.api.server.db.BeginWriteTx(ctx)
		throw(err)
		if _, err := a.actor(tx); err != nil {
			tx.Rollback()
			throw(err)
		}
		stats, err := tx.ServerStats()
		tx.Rollback()
		throw(err)
		results.SetUsers(uint32(stats.Users))
		results.SetGrains(uint32(stats.Grains))
		results.SetPackages(uint32(stats.Packages))
		results.SetDiskBytes(a.api.server.dataDiskBytes())
	})
}
