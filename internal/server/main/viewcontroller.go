package servermain

import (
	"context"
	"errors"
	"math"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/util/exn"
)

type uiViewControllerImpl struct {
	GrainID types.GrainID
	Session session.UserSession
	DB      database.DB
}

// ErrEmptySharingTokenPermissions is returned when a caller asks for a
// sharing token with an empty permission set while holding at least one
// permission on the grain. An empty request is almost always a UI bug, and
// silently minting a link that grants nothing is what made sharing broken.
var ErrEmptySharingTokenPermissions = errors.New(
	"sharing token request has no permissions, but the caller holds some",
)

// ErrNotGrainOwner is returned when a caller who does not own the grain tries
// to list or revoke its sharing tokens.
var ErrNotGrainOwner = errors.New("only the grain owner can manage sharing links")

// requireGrainOwner verifies that accountID owns grainID.
func requireGrainOwner(tx database.Tx, accountID types.AccountID, grainID types.GrainID) error {
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		return exc.WrapError("fetching grain owner", err)
	}
	if owner != accountID {
		return ErrNotGrainOwner
	}
	return nil
}

// makeSharingToken mints a sharing token for grainID granting want,
// intersected with the permissions the caller actually holds.
//
// The caller's permission set is sized to the longer of want and the app's
// cached ViewInfo, so that the owner (who always holds every permission) is
// not truncated by the width of the request, and so that an empty request can
// be recognised as the UI bug it is.
func makeSharingToken(
	tx database.Tx,
	accountID types.AccountID,
	grainID types.GrainID,
	want []bool,
	note string,
	expiresInSeconds uint32,
) (string, error) {
	return exn.Try(func(throw exn.Thrower) string {
		isOwner, held, err := lookupPermissions(tx, accountID, grainID)
		throw(err)

		n := len(want)
		if len(held) > n {
			n = len(held)
		}
		viewInfo, haveViewInfo, err := tx.GrainViewInfo(grainID)
		throw(err)
		if haveViewInfo {
			defs, err := viewInfo.Permissions()
			throw(err)
			if l := int(defs.Len()); l > n {
				n = l
			}
		}
		callerPerms := make([]bool, n)
		if isOwner {
			for i := range callerPerms {
				callerPerms[i] = true
			}
		} else {
			copy(callerPerms, held)
		}

		if len(want) == 0 {
			holdsAny := false
			for _, p := range callerPerms {
				if p {
					holdsAny = true
					break
				}
			}
			if holdsAny {
				throw(ErrEmptySharingTokenPermissions)
			}
			// The caller genuinely holds nothing: an empty-permission token
			// is the only thing we could mint, so allow it.
		}

		granted := make([]bool, len(want))
		for i := range granted {
			granted[i] = want[i] && callerPerms[i]
		}

		var expires time.Time
		if expiresInSeconds == 0 {
			// "Never" is represented as math.MaxInt64 Unix seconds, as
			// elsewhere in the codebase. Note that this Time value must not
			// be compared with After/Before in Go: it overflows the
			// seconds-since-year-1 representation and compares as the past.
			// Compare Unix() values instead.
			expires = time.Unix(math.MaxInt64, 0)
		} else {
			expires = time.Now().Add(time.Duration(expiresInSeconds) * time.Second)
		}

		token, err := tx.NewSharingToken(grainID, granted, note, expires)
		throw(err)
		return token
	})
}

func (c uiViewControllerImpl) MakeSharingToken(ctx context.Context, p external.UiView_Controller_makeSharingToken) error {
	return exn.Try0(func(throw exn.Thrower) {
		args := p.Args()
		wantList, err := args.Permissions()
		throw(err)
		want := make([]bool, wantList.Len())
		for i := range want {
			want[i] = wantList.At(i)
		}
		note, err := args.Note()
		throw(err)
		expiresInSeconds := args.ExpiresInSeconds()

		results, err := p.AllocResults()
		throw(err)
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(c.Session.Credential)
		throw(exc.WrapError("no account for credential", err))
		token, err := makeSharingToken(
			tx, accountID, c.GrainID, want, note, expiresInSeconds,
		)
		throw(err)
		throw(tx.Commit())
		throw(results.SetToken(token))
	})
}

func (c uiViewControllerImpl) ListSharingTokens(ctx context.Context, p external.UiView_Controller_listSharingTokens) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(c.Session.Credential)
		throw(exc.WrapError("no account for credential", err))
		throw(requireGrainOwner(tx, accountID, c.GrainID))
		tokens, err := tx.SharingTokensForGrain(c.GrainID)
		throw(err)
		dst, err := results.NewTokens(int32(len(tokens)))
		throw(err)
		for i, token := range tokens {
			item := dst.At(i)
			if err := item.SetId(token.ID); err != nil {
				throw(err)
			}
			if err := item.SetNote(token.Note); err != nil {
				throw(err)
			}
			perms, err := item.NewPermissions(int32(len(token.Permissions)))
			throw(err)
			for j, granted := range token.Permissions {
				perms.Set(j, granted)
			}
			if !token.CreatedAt.IsZero() {
				item.SetCreated(uint64(token.CreatedAt.Unix()))
			}
		}
		throw(tx.Commit())
	})
}

func (c uiViewControllerImpl) RevokeSharingToken(ctx context.Context, p external.UiView_Controller_revokeSharingToken) error {
	return exn.Try0(func(throw exn.Thrower) {
		id, err := p.Args().Id()
		throw(err)
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(c.Session.Credential)
		throw(exc.WrapError("no account for credential", err))
		throw(requireGrainOwner(tx, accountID, c.GrainID))
		throw(tx.RevokeSharingToken(id))
		throw(tx.Commit())
	})
}
