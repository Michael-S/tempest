package servermain

import (
	"context"
	"errors"
	"sync"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// openedViews remembers the non-root keyring entries this session created with
// openView, so close() removes exactly those and nothing else. It is per
// session context (one shell session), so two tabs opening views never remove
// each other's entries, and it is in memory: an entry that outlives its
// session is the point of openView ("open this document in a new tab" puts it
// in the grain list), not a leak to be swept up.
type openedViews struct {
	mu  sync.Mutex
	ids []types.ViewID
	// ever is set as soon as one view was opened, and never cleared. It lets
	// close tell "this session only ever showed the root view" (refuse, R2)
	// from "this session already closed its views" (idempotent no-op).
	ever bool
}

func (o *openedViews) add(id types.ViewID) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ids = append(o.ids, id)
	o.ever = true
}

// take returns the ids recorded so far and forgets them, so a repeated close()
// has nothing left to remove. The boolean reports whether this session ever
// opened a view at all.
func (o *openedViews) take() ([]types.ViewID, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ids := o.ids
	o.ids = nil
	return ids, o.ever
}

// OpenView implements SessionContext.openView (M4-02b). The app hands over a
// UiView it takes to be one of the grain's saved objects; the platform adds it
// to the user's keyring so the shell can list it as its own entry, which is
// what "open this document in a new tab" means once the shell can render
// per-view rows.
//
// The object id is not carried by the capability, so it is recovered by asking
// the app for it: AppPersistent.save is the same call SandstormApi.save makes,
// and the app must already have saved the view (R1). An unsaved view is
// refused by name, because silently saving it here would mint a token the app
// never sees.
func (c sessionCtxImpl) OpenView(ctx context.Context, p grain.SessionContext_openView) error {
	if err := c.ensureLive("SessionContext.openView"); err != nil {
		return err
	}
	args := p.Args()
	if !args.HasView() {
		// "If view is null, navigates back to the current view, in a new
		// session." The current view is the grain's root view, which is
		// already in the keyring and is the shell's own entry; there is
		// nothing to add.
		c.debugLog("openView: null view, nothing to add", "")
		return nil
	}
	if c.server == nil {
		return exc.New(exc.Failed, "SessionContext.openView",
			"session context has no server to open a view on")
	}

	// Hold the save() results message until the database work below is done:
	// objectID points into it.
	persist := grain.AppPersistent(args.View().AddRef())
	defer persist.Release()
	fut, rel := persist.Save(ctx, nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return exc.WrapError("SessionContext.openView: asking the app for the view's object id", err)
	}

	// "Permissions: the caller's current set", resolved live rather than from
	// the session snapshot, so a grant widened since login is reflected.
	id, err := attachView(ctx, c.server, c.accountID, c.grainID, res, len(c.perms), "SessionContext.openView")
	if err != nil {
		return err
	}
	if c.opened != nil {
		c.opened.add(id)
	}
	c.debugLog("openView: added view to keyring", string(id))
	return nil
}

// attachView is the one implementation behind SessionContext.openView and
// ExternalApi.acceptOffer: it asks the app for the view's object id, requires
// the grain to have saved that object, resolves the caller's live permissions
// and adds a keyring entry. It is idempotent per (account, grain, object id),
// so a repeated call returns the same keyring id rather than minting a second
// entry.
//
// permissionCount is the length of the permission set to store: the app's
// current permission list. The caller knows it from its session (openView) or
// from the offer's requiredPermissions (acceptOffer).
func attachView(
	ctx context.Context,
	srv *server,
	accountID types.AccountID,
	grainID types.GrainID,
	res grain.AppPersistent_save_Results,
	permissionCount int,
	op string,
) (types.ViewID, error) {
	oidPtr, err := res.ObjectId()
	if err != nil {
		return "", exc.WrapError(op, err)
	}
	objectID := oidPtr.Struct()
	if !objectID.IsValid() {
		return "", exc.New(exc.Failed, op,
			"the app returned an object id that is not a struct; Tempest can only open saved struct views")
	}

	tx, err := srv.db.BeginWriteTx(ctx)
	if err != nil {
		return "", exc.WrapError(op, err)
	}
	defer tx.Rollback()

	if _, found, err := tx.FindGrainObjectRef(grainID, grainID, objectID); err != nil {
		return "", exc.WrapError(op, err)
	} else if !found {
		return "", exc.New(exc.Failed, op,
			"this view has not been saved by the grain; call SandstormApi.save on it (AppPersistent.save) before offering or opening it")
	}

	permissions, err := resolvePermissions(tx, accountID, grainID, permissionCount)
	if errors.Is(err, ErrNoAccess) {
		return "", exc.New(exc.Failed, op, "you no longer have access to this grain")
	}
	if err != nil {
		return "", exc.WrapError(op, err)
	}

	id, err := tx.AccountKeyring(accountID).AddView(grainID, objectID, permissions)
	if err != nil {
		return "", exc.WrapError(op, err)
	}
	if err := tx.Commit(); err != nil {
		return "", exc.WrapError(op, err)
	}
	return id, nil
}

// Close implements SessionContext.close (M4-02b). It removes the keyring
// entries this session opened and the sturdyRefs that existed only for them,
// and is idempotent (a second call has nothing left to do).
//
// A session showing the grain's own root view has nothing to close: removing
// that entry would detach the grain from the list without deleting it, which
// is what the trash is for (M1-02a), so it is refused with a message that says
// so (R2). No grain is ever deleted here.
func (c sessionCtxImpl) Close(ctx context.Context, p grain.SessionContext_close) error {
	if err := c.ensureLive("SessionContext.close"); err != nil {
		return err
	}
	if c.server == nil {
		return exc.New(exc.Failed, "SessionContext.close",
			"session context has no server to close a view on")
	}
	var (
		ids      []types.ViewID
		everOpen bool
	)
	if c.opened != nil {
		ids, everOpen = c.opened.take()
	}
	if len(ids) == 0 && !everOpen {
		return exc.New(exc.Failed, "SessionContext.close",
			"this session shows the grain's root view; move the grain to the trash (or delete it) to remove it from the list")
	}
	if len(ids) == 0 {
		// Already closed: close is idempotent (R2).
		return nil
	}

	tx, err := c.server.db.BeginWriteTx(ctx)
	if err != nil {
		return exc.WrapError("SessionContext.close", err)
	}
	defer tx.Rollback()
	keyring := tx.AccountKeyring(c.accountID)
	for _, id := range ids {
		if err := keyring.RemoveView(id); err != nil {
			if errors.Is(err, database.ErrCannotRemoveRootView) {
				return exc.New(exc.Failed, "SessionContext.close",
					"refusing to remove the grain's root view; use the trash")
			}
			return exc.WrapError("SessionContext.close", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return exc.WrapError("SessionContext.close", err)
	}
	if c.caps != nil {
		c.caps.revokeAll("close")
	}
	c.debugLog("close: removed opened views from keyring", "")
	return nil
}

// debugLog records an openView/close event. Ids and the entry id only: never
// the capability, which is opaque and may carry the app's own secrets (R5).
func (c sessionCtxImpl) debugLog(msg, entry string) {
	if c.server == nil || c.server.log == nil {
		return
	}
	attrs := []any{"grainId", string(c.grainID), "accountId", string(c.accountID)}
	if entry != "" {
		attrs = append(attrs, "entryId", entry)
	}
	c.server.log.Debug(msg, attrs...)
}
