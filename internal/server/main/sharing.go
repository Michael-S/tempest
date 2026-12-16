package servermain

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"sync"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/server/database"
)

// ShareView implements SandstormApi.shareView (M4-05).
//
// It mints an ordinary sharing token for the grain and hands back the same
// UiView the app passed in. Returning the identical capability is deliberate:
// grain.capnp explains that a filtering wrapper cannot enforce anything (the
// app can always hand out the original), and permissions are applied when a
// recipient opens a session (newSession), not by wrapping.
//
// The app is the sharer here: SandstormApi is per-grain, not per-session, so
// there is no user identity to intersect with. The token grants every
// permission the view advertises, minus the view's own deniedPermissions
// (a shared sub-view carries the bits it may not pass on).
func (api sandstormApiImpl) ShareView(ctx context.Context, p grain.SandstormApi_shareView) error {
	view := p.Args().View()
	if !view.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.shareView", "no view to share")
	}

	permCount, denied, title, err := viewShareInfo(ctx, view)
	if err != nil {
		return exc.WrapError("SandstormApi.shareView", err)
	}
	perms := make([]bool, permCount)
	for i := range perms {
		perms[i] = true
	}
	for i := 0; i < len(denied) && i < len(perms); i++ {
		if denied[i] {
			perms[i] = false
		}
	}

	tx, err := api.db.BeginTx(ctx)
	if err != nil {
		return exc.WrapError("SandstormApi.shareView", err)
	}
	defer tx.Rollback()
	owner, err := tx.GrainOwner(api.grainID)
	if err != nil {
		return exc.WrapError("SandstormApi.shareView", err)
	}
	// The org policy that governs link sharing (M3-08) applies to an app
	// minting a link too: it is the same capability an admin turned off.
	if err := canCreateSharingLink(tx, owner); err != nil {
		return exc.WrapError("SandstormApi.shareView", err)
	}
	if title == "" {
		info, err := tx.GrainInfo(api.grainID)
		if err != nil {
			return exc.WrapError("SandstormApi.shareView", err)
		}
		title = info.Title
	}
	note := "Shared by " + title
	// No expiry: the app can hand the link out at any time, and the link
	// capability (or the owner's sharing UI) is what revokes it.
	token, err := tx.NewSharingToken(api.grainID, perms, note, time.Time{})
	if err != nil {
		return exc.WrapError("SandstormApi.shareView", err)
	}
	if err := tx.Commit(); err != nil {
		return exc.WrapError("SandstormApi.shareView", err)
	}

	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	if err := results.SetSharedView(grain.UiView(view.AddRef())); err != nil {
		return exc.WrapError("SandstormApi.shareView", err)
	}
	link := grain.ViewSharingLink_ServerToClient(&viewSharingLinkImpl{
		db:        api.db,
		log:       api.log,
		token:     []byte(token),
		title:     title,
		allAccess: len(denied) == 0 || !anyTrue(denied),
		denied:    append([]bool(nil), denied...),
	})
	// SetLink takes ownership of the client reference; the caller releases
	// it, which is what revokes the share (see Shutdown below).
	return results.SetLink(link)
}

// ShareCap is deliberately unsupported (M4-05 R2). A correct membrane around
// an arbitrary capability is a large sub-project, almost no app uses it, and
// handing back a fake capability would be worse than a clear refusal.
func (sandstormApiImpl) ShareCap(context.Context, grain.SandstormApi_shareCap) error {
	return exc.New(exc.Unimplemented, "SandstormApi.shareCap",
		"shareCap is not supported; use SessionContext.offer or shareView")
}

// viewShareInfo reads a view's permission count, deniedPermissions and app
// title. The returned title is empty when the app did not set one.
func viewShareInfo(ctx context.Context, view grain.UiView) (int, []bool, string, error) {
	fut, rel := view.GetViewInfo(ctx, nil)
	defer rel()
	info, err := fut.Struct()
	if err != nil {
		return 0, nil, "", err
	}
	perms, err := info.Permissions()
	if err != nil {
		return 0, nil, "", err
	}
	deniedList, err := info.DeniedPermissions()
	if err != nil {
		return 0, nil, "", err
	}
	denied := make([]bool, deniedList.Len())
	for i := range denied {
		denied[i] = deniedList.At(i)
	}
	var title string
	if appTitle, err := info.AppTitle(); err == nil {
		title, _ = appTitle.DefaultText()
	}
	return int(perms.Len()), denied, title, nil
}

func anyTrue(bits []bool) bool {
	for _, b := range bits {
		if b {
			return true
		}
	}
	return false
}

// viewSharingLinkImpl is the ViewSharingLink returned by shareView. It is an
// in-memory handle on the minted token: it answers the role/petname questions
// the sharing UI asks, and revoking the token when the last reference to it is
// dropped (grain.capnp: "the share is automatically revoked if link is
// discarded").
type viewSharingLinkImpl struct {
	db    database.DB
	log   *slog.Logger
	token []byte
	title string
	// allAccess is true when the token grants the view's full permission
	// set; otherwise denied names the bits it does not grant.
	allAccess bool
	denied    []bool
}

func (l *viewSharingLinkImpl) GetRoleAssignment(ctx context.Context, p grain.ViewSharingLink_getRoleAssignment) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetVar(util.Assignable_ServerToClient(&roleAssignmentAssignable{
		allAccess: l.allAccess,
		denied:    l.denied,
	}))
}

func (l *viewSharingLinkImpl) GetPetname(ctx context.Context, p grain.SharingLink_getPetname) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetName(util.Assignable_ServerToClient(&textAssignable{text: l.title}))
}

// Shutdown revokes the minted sharing token. It runs when the app drops its
// last reference to the link capability. Revocation is best effort: a
// database error is logged, and the owner can still revoke the link from the
// sharing UI.
func (l *viewSharingLinkImpl) Shutdown() {
	if l.db == (database.DB{}) {
		return
	}
	tx, err := l.db.Begin()
	if err != nil {
		l.logf("revoking shareView link", err)
		return
	}
	defer tx.Rollback()
	handle := sha256.Sum256(l.token)
	if err := tx.RevokeSharingToken(handle[:]); err != nil {
		l.logf("revoking shareView link", err)
		return
	}
	if err := tx.Commit(); err != nil {
		l.logf("revoking shareView link", err)
	}
}

func (l *viewSharingLinkImpl) logf(msg string, err error) {
	if l.log != nil {
		l.log.Warn(msg, "err", err)
	}
}

// roleAssignmentAssignable serves ViewSharingLink.RoleAssignment as an
// Assignable. The value is built per Get call, in that call's results segment:
// a pointer into an earlier message would dangle.
type roleAssignmentAssignable struct {
	allAccess bool
	denied    []bool
}

func (a *roleAssignmentAssignable) Get(ctx context.Context, p util.Assignable_get) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	ra, err := grain.NewViewSharingLink_RoleAssignment(results.Segment())
	if err != nil {
		return err
	}
	if a.allAccess {
		ra.SetAllAccess()
	} else {
		ra.SetNone()
		bits, err := ra.NewRemovePermissions(int32(len(a.denied)))
		if err != nil {
			return err
		}
		for i, d := range a.denied {
			bits.Set(i, d)
		}
	}
	if err := results.SetValue(ra.ToPtr()); err != nil {
		return err
	}
	// The role assignment of a link minted by the app is not user-editable;
	// the setter exists only to satisfy the Assignable shape.
	return results.SetSetter(util.Setter_ServerToClient(readOnlySetter{}))
}

func (a *roleAssignmentAssignable) AsGetter(ctx context.Context, p util.Assignable_asGetter) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetGetter(util.Getter_ServerToClient(assignableGetter{got: a.Get}))
}

func (a *roleAssignmentAssignable) AsSetter(ctx context.Context, p util.Assignable_asSetter) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetSetter(util.Setter_ServerToClient(readOnlySetter{}))
}

// textAssignable is a mutable in-memory LocalizedText cell: the petname the
// sharer assigned to the link. It is not persistent (it lives with the link
// capability).
type textAssignable struct {
	mu   sync.Mutex
	text string
}

func (a *textAssignable) snapshot() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.text
}

func (a *textAssignable) setText(s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.text = s
}

func (a *textAssignable) Get(ctx context.Context, p util.Assignable_get) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	lt, err := util.NewLocalizedText(results.Segment())
	if err != nil {
		return err
	}
	if err := lt.SetDefaultText(a.snapshot()); err != nil {
		return err
	}
	if err := results.SetValue(lt.ToPtr()); err != nil {
		return err
	}
	return results.SetSetter(util.Setter_ServerToClient(textSetter{a}))
}

func (a *textAssignable) AsGetter(ctx context.Context, p util.Assignable_asGetter) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetGetter(util.Getter_ServerToClient(assignableGetter{got: a.Get}))
}

func (a *textAssignable) AsSetter(ctx context.Context, p util.Assignable_asSetter) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetSetter(util.Setter_ServerToClient(textSetter{a}))
}

type textSetter struct{ a *textAssignable }

func (s textSetter) Set(ctx context.Context, p util.Setter_set) error {
	ptr, err := p.Args().Value()
	if err != nil {
		return err
	}
	lt := util.LocalizedText{}.DecodeFromPtr(ptr)
	text, err := lt.DefaultText()
	if err != nil {
		return err
	}
	s.a.setText(text)
	_, err = p.AllocResults()
	return err
}

// readOnlySetter refuses writes. Assignable requires a setter on Get; for a
// link the platform owns, there is nothing to write.
type readOnlySetter struct{}

func (readOnlySetter) Set(context.Context, util.Setter_set) error {
	return exc.New(exc.Failed, "SharingLink", "this value is read-only")
}

// assignableGetter adapts an Assignable.Get result to a Getter by calling it.
type assignableGetter struct {
	got func(context.Context, util.Assignable_get) error
}

func (g assignableGetter) Get(ctx context.Context, p util.Getter_get) error {
	return g.got(ctx, util.Assignable_get{Call: p.Call})
}

func (assignableGetter) Subscribe(context.Context, util.Getter_subscribe) error {
	return exc.New(exc.Unimplemented, "SharingLink",
		"this assignable does not change, so there is nothing to subscribe to")
}

// Compile-time checks that the sharing link implements the served interfaces.
var (
	_ grain.ViewSharingLink_Server = (*viewSharingLinkImpl)(nil)
	_ util.Assignable_Server       = (*roleAssignmentAssignable)(nil)
	_ util.Assignable_Server       = (*textAssignable)(nil)
)
