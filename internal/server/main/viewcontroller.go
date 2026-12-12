package servermain

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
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
	// Server is the running server, so lifecycle actions can touch runtime
	// state (containers, cached sessions). It is nil for a controller that
	// was built in isolation, e.g. in a unit test; those callers must be
	// able to use the database-only paths.
	Server *server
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

// ErrInvalidTitle is returned when a grain title is empty after trimming
// whitespace, or longer than maxGrainTitleLen bytes. It is a user error:
// the shell displays it like any other failed action.
var ErrInvalidTitle = errors.New(
	"invalid grain title: it must be non-empty and at most 255 bytes",
)

// maxGrainTitleLen bounds a grain title. Titles are rendered in the shell and
// in sharing UI, so they are kept to a length that fits those surfaces.
const maxGrainTitleLen = 255

// authorizeGrainWrite verifies that the credential's account may modify the
// grain: it must own the grain or hold the admin role. Otherwise ErrNoAccess
// is returned; a grain id with no row is ErrNoSuchGrain.
func authorizeGrainWrite(tx database.Tx, cred types.Credential, grainID types.GrainID) error {
	accountID, err := tx.CredentialAccount(cred)
	if err != nil {
		return exc.WrapError("no account for credential", err)
	}
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return database.ErrNoSuchGrain
		}
		return exc.WrapError("fetching grain owner", err)
	}
	if owner == accountID {
		return nil
	}
	role, err := tx.CredentialRole(cred)
	if err != nil {
		return exc.WrapError("fetching caller role", err)
	}
	if role.Encompasses(types.RoleAdmin) {
		return nil
	}
	return ErrNoAccess
}

// renameGrain validates and stores a new title for the grain, after checking
// that the caller may modify it. It does not touch the grain's cached
// ViewInfo or its container: the title is not the app's business.
func renameGrain(
	tx database.Tx,
	cred types.Credential,
	grainID types.GrainID,
	title string,
) error {
	title = strings.TrimSpace(title)
	if title == "" || len(title) > maxGrainTitleLen {
		return ErrInvalidTitle
	}
	if err := authorizeGrainWrite(tx, cred, grainID); err != nil {
		return err
	}
	return tx.RenameGrain(grainID, title)
}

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

// GetDebugLog returns the tail of the grain's in-memory output log. It is
// authorised like every other controller action (owner or admin); the app's
// output is not filtered, so anything the app prints is visible to whoever may
// administer the grain.
//
// Reading is side-effect free: the ring is not consumed, and a caller that
// passes the returned nextSeq as the next sinceSeq sees only new lines.
func (c uiViewControllerImpl) GetDebugLog(ctx context.Context, p external.UiView_Controller_getDebugLog) error {
	return exn.Try0(func(throw exn.Thrower) {
		since := p.Args().SinceSeq()
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		if c.Server == nil {
			throw(errNoServer)
		}
		lines, next := c.Server.logRing(c.GrainID).Lines(since)

		results, err := p.AllocResults()
		throw(err)
		dst, err := results.NewLines(int32(len(lines)))
		throw(err)
		for i, line := range lines {
			item := dst.At(i)
			item.SetSeq(line.Seq)
			if err := item.SetStream(line.Stream); err != nil {
				throw(err)
			}
			if !line.Time.IsZero() {
				item.SetTime(uint64(line.Time.UnixMilli()))
			}
			if err := item.SetText(line.Text); err != nil {
				throw(err)
			}
		}
		results.SetNextSeq(next)
	})
}

func (c uiViewControllerImpl) Rename(ctx context.Context, p external.UiView_Controller_rename) error {
	return exn.Try0(func(throw exn.Thrower) {
		title, err := p.Args().Title()
		throw(err)
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		throw(renameGrain(tx, c.Session.Credential, c.GrainID, title))
		throw(tx.Commit())
	})
}

func (c uiViewControllerImpl) Trash(ctx context.Context, p external.UiView_Controller_trash) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		throw(tx.TrashGrain(c.GrainID, time.Now()))
		throw(tx.Commit())
		// Stop the container only after the row is committed, so a failed
		// transaction leaves a running grain intact. dropGrainData takes
		// the state lock itself and kills outside it; it also drops the
		// grain's debug log, which a trashed grain must not keep.
		if c.Server != nil {
			c.Server.dropGrainData(c.GrainID)
		}
	})
}

func (c uiViewControllerImpl) Restore(ctx context.Context, p external.UiView_Controller_restore) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		throw(tx.RestoreGrain(c.GrainID))
		throw(tx.Commit())
		// The next request starts the container; do not spawn it eagerly.
	})
}

// DeletePermanently deletes the grain and all of its data. Authorization is
// checked in a short read transaction that is rolled back before any data is
// touched; the deletion itself (container, directory, rows) is purgeGrain, the
// same path the 30-day purge uses.
func (c uiViewControllerImpl) DeletePermanently(ctx context.Context, p external.UiView_Controller_deletePermanently) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		// Nothing is written here; end the read transaction before the
		// deletion begins.
		throw(tx.Rollback())
		if c.Server == nil {
			// A controller built without the server cannot remove the
			// container or the directory. Only tests do this, and they
			// drive purgeGrain directly.
			throw(errNoServer)
		}
		throw(c.Server.purgeGrain(c.GrainID))
	})
}

// errNoServer is returned by lifecycle actions that need the running server
// but were built without one.
var errNoServer = errors.New("controller has no server")

// Restart stops the grain's container and drops its cached sessions. The next
// request starts a fresh container and session; the grain's data is untouched.
//
// The old process is waited for before returning, so a request that arrives
// right after a restart cannot race the old process for the sandbox directory.
// The wait happens outside the state lock (dropGrainRuntime kills outside it
// too).
func (c uiViewControllerImpl) Restart(ctx context.Context, p external.UiView_Controller_restart) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.Begin()
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		trashed, err := tx.GrainTrashed(c.GrainID)
		throw(err)
		// Nothing is written; release the read transaction before the
		// process is stopped.
		throw(tx.Rollback())
		if trashed {
			// A trashed grain has no business running: answer like any
			// other request for it (410) instead of spawning one.
			throw(ErrGrainTrashed)
		}
		if c.Server == nil {
			throw(errNoServer)
		}
		killed, had := c.Server.dropGrainRuntime(c.GrainID)
		c.Server.log.Info("restarting grain", "grain", c.GrainID, "wasRunning", had)
		if had {
			killed.Wait()
		}
	})
}
