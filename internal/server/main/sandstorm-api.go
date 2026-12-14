package servermain

import (
	"context"
	"log/slog"
	"math"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	cpserver "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// sandstormApiImpl is the per-grain SandstormApi. One instance exists per
// running container, never per user session: the RPC connection that carries
// it is the grain's, and save()/restore() state belongs to the grain.
type sandstormApiImpl struct {
	db       database.DB
	sessions session.Store
	grainID  types.GrainID

	// view is the current container's MainView. It is set when the
	// container's bootstrap is established and cleared when the container
	// is killed, because a MainView client from a dead connection cannot
	// restore anything.
	view *grainMainView

	log *slog.Logger
}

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

// Save persists a capability the app holds. The token is a bearer secret: the
// database keeps only its sha256 plus a sealed copy, because re-saving the same
// object must hand back the identical token.
func (api sandstormApiImpl) Save(ctx context.Context, p grain.SandstormApi_save) error {
	capArg := p.Args().Cap()
	if !capArg.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.save", "no capability to save")
	}
	persist := grain.AppPersistent(capArg.AddRef())
	defer persist.Release()

	fut, rel := persist.Save(ctx, nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return exc.WrapError("SandstormApi.save", err)
	}
	oidPtr, err := res.ObjectId()
	if err != nil {
		return exc.WrapError("SandstormApi.save", err)
	}
	// AppObjectId is an AnyPointer. The sturdyRefs table stores a capnp
	// struct, and canonicalisation is defined for structs; an app that
	// returns some other pointer type gets a clear refusal rather than a
	// silently colliding id.
	objectID := oidPtr.Struct()
	if !objectID.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.save",
			"the app returned an object id that is not a struct; Tempest can only persist struct object ids")
	}
	labelText, err := res.Label()
	if err != nil {
		return exc.WrapError("SandstormApi.save", err)
	}
	label, _ := labelText.DefaultText()

	key := database.SturdyRefKey{
		OwnerType: "grain",
		Owner:     types.AccountID(api.grainID),
	}

	tx, err := api.db.Begin()
	if err != nil {
		return exc.WrapError("SandstormApi.save", err)
	}
	defer tx.Rollback()
	existing, found, err := tx.FindGrainObjectRef(api.grainID, objectID)
	if err != nil {
		return exc.WrapError("SandstormApi.save", err)
	}
	if found {
		token, err := api.sessions.UnsealToken(existing.SealedToken)
		if err != nil {
			return exc.New(exc.Failed, "SandstormApi.save",
				"a previously saved capability's token could not be decrypted")
		}
		return setSaveToken(p, token)
	}

	token := tokenutil.Gen128Base64()
	sealed, err := api.sessions.SealToken([]byte(token))
	if err != nil {
		return exc.WrapError("SandstormApi.save", err)
	}
	key.Token = []byte(token)
	_, err = tx.SaveSturdyRef(key, database.SturdyRefValue{
		// Grain-held capabilities never expire; drop() removes them.
		Expires:     time.Unix(math.MaxInt64, 0),
		GrainID:     api.grainID,
		ObjectID:    objectID,
		Label:       label,
		SealedToken: sealed,
	})
	if err != nil {
		// A concurrent save of the same object won the unique index. Hand
		// back its token instead; our row was never committed.
		tx.Rollback()
		if winner, ok := api.findExistingGrainObject(objectID); ok {
			return setSaveToken(p, winner)
		}
		return exc.New(exc.Failed, "SandstormApi.save", "storing the capability: "+err.Error())
	}
	if err := tx.Commit(); err != nil {
		return exc.WrapError("SandstormApi.save", err)
	}
	return setSaveToken(p, []byte(token))
}

// findExistingGrainObject re-reads a saved object after a concurrent insert
// lost the race, returning the winner's unsealed token.
func (api sandstormApiImpl) findExistingGrainObject(objectID capnp.Struct) ([]byte, bool) {
	tx, err := api.db.Begin()
	if err != nil {
		return nil, false
	}
	defer tx.Rollback()
	ref, found, err := tx.FindGrainObjectRef(api.grainID, objectID)
	if err != nil || !found {
		return nil, false
	}
	token, err := api.sessions.UnsealToken(ref.SealedToken)
	if err != nil {
		return nil, false
	}
	return token, true
}

func setSaveToken(p grain.SandstormApi_save, token []byte) error {
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return out.SetToken(token)
}

// Restore hands back the capability a token points at. The ownerType/owner
// check in RestoreSturdyRef is the authorization: a token saved by another
// grain does not resolve here.
func (api sandstormApiImpl) Restore(ctx context.Context, p grain.SandstormApi_restore) error {
	token, err := p.Args().Token()
	if err != nil {
		return exc.WrapError("SandstormApi.restore", err)
	}
	tx, err := api.db.Begin()
	if err != nil {
		return exc.WrapError("SandstormApi.restore", err)
	}
	ref, err := tx.RestoreSturdyRef(database.SturdyRefKey{
		Token:     token,
		OwnerType: "grain",
		Owner:     types.AccountID(api.grainID),
	})
	tx.Rollback()
	if err != nil {
		return exc.New(exc.Failed, "SandstormApi.restore",
			"this capability was not saved by this grain, or it has been dropped")
	}
	if api.view == nil {
		return exc.New(exc.Failed, "SandstormApi.restore", "the grain is not running")
	}
	mainView := api.view.get()
	if !mainView.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.restore", "the grain is not running")
	}
	defer mainView.Release()

	fut, rel := mainView.Restore(ctx, func(params grain.MainView_restore_Params) error {
		return params.SetObjectId(ref.ObjectID.ToPtr())
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return exc.WrapError("SandstormApi.restore", err)
	}
	restored := res.Cap()
	if !restored.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.restore",
			"the app no longer has the saved object")
	}
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	return out.SetCap(restored.AddRef())
}

// Drop forgets a capability the app saved. It is idempotent: dropping a token
// that is already gone (or that was never this grain's) is not an error.
//
// The app's MainView.drop is only called when the removed row was the object's
// last persistent reference. An object can also be referenced by a user's
// keyring entry (an "open view", M4-02b), and telling the app to free the object
// while such a reference exists would delete data under a live view.
func (api sandstormApiImpl) Drop(ctx context.Context, p grain.SandstormApi_drop) error {
	token, err := p.Args().Token()
	if err != nil {
		return exc.WrapError("SandstormApi.drop", err)
	}
	tx, err := api.db.Begin()
	if err != nil {
		return exc.WrapError("SandstormApi.drop", err)
	}
	defer tx.Rollback()

	ref, found, err := tx.DeleteGrainRefByToken(api.grainID, token)
	if err != nil {
		return exc.WrapError("SandstormApi.drop", err)
	}
	if !found {
		return nil
	}
	last, err := api.lastRefGone(tx, ref.ObjectID)
	if err != nil {
		return exc.WrapError("SandstormApi.drop", err)
	}
	if err := tx.Commit(); err != nil {
		return exc.WrapError("SandstormApi.drop", err)
	}
	if !last {
		return nil
	}
	return api.notifyObjectDropped(ctx, ref.ObjectID)
}

// Deleted handles the app telling the supervisor that one of its objects is
// gone, so every incoming reference to it is dead. The grain's saved tokens for
// that object are removed; a user's keyring entry for the same object is not
// this grain's to delete (and the shell's grain list does not show per-view
// rows, so it is not visible either), but it still counts as a reference when
// deciding whether to tell the app the object is free.
//
// Idempotent: an object with no references left is a no-op, and MainView.drop
// is not called a second time for it.
func (api sandstormApiImpl) Deleted(ctx context.Context, p grain.SandstormApi_deleted) error {
	refPtr, err := p.Args().Ref()
	if err != nil {
		return exc.WrapError("SandstormApi.deleted", err)
	}
	objectID := refPtr.Struct()
	if !objectID.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.deleted",
			"the object id is not a struct; Tempest can only persist struct object ids")
	}
	tx, err := api.db.Begin()
	if err != nil {
		return exc.WrapError("SandstormApi.deleted", err)
	}
	defer tx.Rollback()

	removed, err := tx.DeleteRefsToObject(api.grainID, objectID)
	if err != nil {
		return exc.WrapError("SandstormApi.deleted", err)
	}
	remaining, err := tx.CountRefsToObject(api.grainID, objectID)
	if err != nil {
		return exc.WrapError("SandstormApi.deleted", err)
	}
	if err := tx.Commit(); err != nil {
		return exc.WrapError("SandstormApi.deleted", err)
	}
	if removed == 0 || remaining > 0 {
		return nil
	}
	return api.notifyObjectDropped(ctx, objectID)
}

// lastRefGone reports whether one reference to objectID was the last. The count
// runs in the same transaction as the delete: computing it in a separate one
// lets two concurrent drops both believe they removed the last reference (and
// then both call MainView.drop, or neither).
func (api sandstormApiImpl) lastRefGone(tx database.Tx, objectID capnp.Struct) (bool, error) {
	if !objectID.IsValid() {
		// A row with no object id is not an app object (keyring and
		// external-api rows); there is nothing for the app to drop.
		return false, nil
	}
	n, err := tx.CountRefsToObject(api.grainID, objectID)
	if err != nil {
		return false, err
	}
	return n == 0, nil
}

// notifyObjectDropped calls MainView.drop once no reference to the object
// remains. It runs outside the database transaction (R4), so a slow app cannot
// hold a write transaction open. The call is advisory (grain.capnp says the app
// must make drop idempotent), and a grain that is not running has nothing to
// notify: its MainView is gone and will restore from the database next time.
func (api sandstormApiImpl) notifyObjectDropped(ctx context.Context, objectID capnp.Struct) error {
	if api.view == nil {
		return nil
	}
	mainView := api.view.get()
	if !mainView.IsValid() {
		if api.log != nil {
			api.log.Debug("not calling MainView.drop: the grain is not running",
				"grainId", string(api.grainID))
		}
		return nil
	}
	defer mainView.Release()
	if api.log != nil {
		api.log.Debug("calling MainView.drop: the object has no references left",
			"grainId", string(api.grainID))
	}
	fut, rel := mainView.Drop(ctx, func(params grain.MainView_drop_Params) error {
		return params.SetObjectId(objectID.ToPtr())
	})
	defer rel()
	if _, err := fut.Struct(); err != nil {
		return exc.WrapError("SandstormApi: MainView.drop", err)
	}
	return nil
}

func (sandstormApiImpl) StayAwake(context.Context, grain.SandstormApi_stayAwake) error {
	return exc.New(exc.Unimplemented, "SandstormApi", "TODO")
}

// BackgroundActivity posts an event with no acting user (grain.capnp):
// the only recipient is the grain owner, because there is nobody else the
// platform can say the event concerns.
func (api sandstormApiImpl) BackgroundActivity(_ context.Context, p grain.SandstormApi_backgroundActivity) error {
	ev, err := p.Args().Event()
	if err != nil {
		return err
	}
	tx, err := api.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	owner, err := tx.GrainOwner(api.grainID)
	if err != nil {
		return err
	}
	if err := recordActivity(tx, api.log, api.grainID, owner, ev, true); err != nil {
		return err
	}
	return tx.Commit()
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
