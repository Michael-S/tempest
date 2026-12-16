package browsermain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"syscall/js"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/jsapi/streams"
	"zenhack.net/go/tea"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/tabstate"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/pkg/exp/util/bytestream"
	"zenhack.net/go/util/exn"
	"zenhack.net/go/util/maybe"
	"zenhack.net/go/util/orerr"
)

type Cmd = func(context.Context, func(Msg))

type Msg = tea.Message[Model]

type NewError struct {
	Err error
}

type UpsertGrain struct {
	ID    types.GrainID
	Grain Grain
}

type RemoveGrain struct {
	ID types.GrainID
}

type ClearGrains struct{}

type UpsertPackage struct {
	ID  types.ID[external.Package]
	Pkg external.Package
}

type RemovePackage struct {
	ID types.ID[external.Package]
}

type ClearPackages struct{}

// ReloadPackages asks the server for the package list again, e.g. after a
// Market install, so the Apps page and app cards see the new package.
type ReloadPackages struct{}

// EditAppAction selects the manifest action used by the app's create button.
// Key is an appinfo.App.Key (an appId, or a package id for a legacy app).
type EditAppAction struct {
	Key   string
	Index int
}

// UninstallPackage asks the server to remove an installed app. The server
// refuses while any grain still uses it (and for a global package unless the
// caller is an admin); PackageUninstallFailed carries that reason back so the
// app list can show it inline.
type UninstallPackage struct {
	ID types.ID[external.Package]
}

// PackageUninstalled records a successful uninstall: the package is dropped
// from the app list and its controller reference released.
type PackageUninstalled struct {
	ID types.ID[external.Package]
}

// PackageUninstallFailed records a refused uninstall. Reason is user-facing
// text (the grain count, a permission explanation), not an RPC failure.
type PackageUninstallFailed struct {
	ID     types.ID[external.Package]
	Reason string
}

type SpawnGrain struct {
	Index int
	PkgID types.ID[external.Package]
}

type CloseGrain struct {
	ID types.GrainID
}

// EditSharePermission toggles one permission in the share dialog. Index is a
// position in the grain's ViewInfo.permissions; permission ids are indexes, so
// this is also the bit that the token will carry.
type EditSharePermission struct {
	Index   int
	Checked bool
}

// EditShareRole selects a role in the share dialog, replacing the permission
// checkboxes with that role's set. Role is ShareRoleFullAccess or an index
// into Grain.ViewInfo.Roles.
type EditShareRole struct {
	Role int
}

// EditShareNote updates the note that will be stored with the link.
type EditShareNote struct {
	Note string
}

// EditShareExpiry sets the link lifetime in seconds; 0 means never.
type EditShareExpiry struct {
	Seconds uint32
}

// ConfirmShare asks the grain controller to mint a link for the dialog's
// current permission set, note and expiry. The server clamps the set to what
// the caller holds.
type ConfirmShare struct {
	ID types.GrainID
}

// ShareLinkCreated stores the finished URL in the dialog. The token string is
// shown once; the link list only ever has its hash (M2-02).
type ShareLinkCreated struct {
	ID    types.GrainID
	Token string
}

// LoadGrants asks the grain controller for its named grants (M2-04). It is
// sent when the share dialog opens and after every add/remove.
type LoadGrants struct {
	ID types.GrainID
}

// GrantsResult fills the dialog's People section.
type GrantsResult struct {
	ID     types.GrainID
	Grants []GrainGrant
}

// EditGrantQuery updates the add-by-email/handle field and triggers the
// UserSession.findAccounts autocomplete.
type EditGrantQuery struct {
	Query string
}

// GrantMatchesResult carries the autocomplete hits for one query. The query is
// echoed so a late reply for stale text is ignored.
type GrantMatchesResult struct {
	Query   string
	Matches []AccountMatch
}

// AddGrant asks the grain controller to share with AccountID using the
// dialog's current permission set and note.
type AddGrant struct {
	ID        types.GrainID
	AccountID string
}

// GrantAdded is sent after a successful addGrant; it clears the picker and
// reloads the list.
type GrantAdded struct {
	ID types.GrainID
}

// RemoveGrant asks the controller to revoke the caller's grant to AccountID.
type RemoveGrant struct {
	ID        types.GrainID
	AccountID string
}

// GrantRemoved triggers a list refresh after removeGrant succeeds.
type GrantRemoved struct {
	ID        types.GrainID
	AccountID string
}

// ListSharingTokens asks the grain controller for the outstanding sharing
// links. M2-02 renders the result; the messages exist here so the browser
// model already models the state.
type ListSharingTokens struct {
	ID types.GrainID
}

type SharingTokensResult struct {
	ID     types.GrainID
	Tokens []SharingToken
}

type RevokeSharingToken struct {
	ID      types.GrainID
	TokenID []byte
}

type SharingTokenRevoked struct {
	ID      types.GrainID
	TokenID []byte
}

// LoadSharingLinks asks the user session for every owned grain's live links
// (the cross-grain "Shared links" page). It is sent when the page opens and
// after a revoke.
type LoadSharingLinks struct{}

// SharingLinksResult fills the shared-links page. Grains with no live links
// are absent; within a group the server returns newest first.
type SharingLinksResult struct {
	Grains []GrainSharingLinks
}

// LoadAccountSessions asks the server for the caller's live logins
// (GET /account/sessions). It is sent when the page opens and after a revoke.
type LoadAccountSessions struct{}

// AccountSessionsResult fills the "Active sessions" page. The current session
// is first and flagged.
type AccountSessionsResult struct {
	Sessions []AccountSession
}

// RevokeAccountSession asks the server to revoke one of the caller's sessions
// (POST /account/sessions/{id}/revoke).
type RevokeAccountSession struct {
	ID string
}

// RevokeAllAccountSessions keeps the current session and revokes the rest
// (POST /account/sessions/revoke-all).
type RevokeAllAccountSessions struct{}

// AccountSessionRevoked is the shell's local update after a successful revoke:
// the row is removed immediately, before the refreshed list arrives.
type AccountSessionRevoked struct {
	ID      string
	Current bool
}

// LoadActivity asks for the caller's feed and unread count (M4-06a). Since is
// the cursor from the previous result, or 0 to load the newest page. The
// poll chain sends it every activityPollInterval.
type LoadActivity struct {
	Since uint64
}

// ActivityResult delivers one poll's worth of events, newest first. Since echoes
// the request cursor so the model knows whether to replace the feed (0) or
// merge only the new events.
type ActivityResult struct {
	Since  uint64
	Events []ActivityEntry
	Next   uint64
	Unread int
	// Notifications is the ongoing-notification strip's contents (M4-06b),
	// fetched by the same poll so one tick refreshes both surfaces.
	// NotificationsFetched is false when the call failed: the strip then keeps
	// what it had instead of claiming every notification ended.
	Notifications        []OngoingNotification
	NotificationsFetched bool
}

// DismissNotification asks the server to dismiss an ongoing notification
// (M4-06b R5). The reply removes it from the strip; a failure leaves it, so a
// dead server never hides a notification the user still has.
type DismissNotification struct {
	ID string
}

// NotificationDismissed records a successful dismissal.
type NotificationDismissed struct {
	ID string
}

// MarkActivityRead is sent when the user opens a feed item. The server owns
// the read state; the shell updates its copy when the reply arrives.
type MarkActivityRead struct {
	ID uint64
}

// ActivityRead carries the server's remaining unread count after marking an
// event read, so the badge matches without a second call.
type ActivityRead struct {
	ID     uint64
	Unread int
}

// SetViews stores the visitor's grain keyring, so that actions which change
// grain metadata can resync it.
type SetViews struct {
	Views external.UiView_Keyring
}

// ResyncGrains re-runs the keyring Sync, refreshing the grain list from the
// server. Send it after a mutating action (e.g. a rename).
type ResyncGrains struct{}

// GrainsSynced is sent after a successful ResyncGrains snapshot has been
// pushed. The first one restores the saved open-grain tabs (M8-03); later
// ones are ignored.
type GrainsSynced struct{}

// EditGrainTitle updates the local draft of a grain's new title.
type EditGrainTitle struct {
	ID       types.GrainID
	NewValue string
}

// RenameGrain asks the grain controller to rename the grain.
type RenameGrain struct {
	ID    types.GrainID
	Title string
}

// GrainRenamed records a successful rename and refreshes the keyring.
type GrainRenamed struct {
	ID    types.GrainID
	Title string
}

// TrashGrain asks the grain controller to move the grain to the trash.
type TrashGrain struct {
	ID types.GrainID
}

// RestoreGrain asks the grain controller to restore a trashed grain.
type RestoreGrain struct {
	ID types.GrainID
}

// DeletePermanently asks the grain controller to delete a trashed grain and
// all of its data forever. It is only offered from the trash list.
type DeletePermanently struct {
	ID types.GrainID
}

// GrainTrashed records a successful trash and refreshes the grain lists.
type GrainTrashed struct {
	ID types.GrainID
}

// GrainRestored records a successful restore and refreshes the grain lists.
type GrainRestored struct {
	ID types.GrainID
}

// GrainPurged records a successful permanent delete and drops the grain from
// the trash list.
type GrainPurged struct {
	ID types.GrainID
}

// RestartGrain asks the grain controller to restart the app: the server stops
// the container and drops the cached sessions for the grain.
type RestartGrain struct {
	ID types.GrainID
}

// GrainRestarted records a successful restart and reloads the grain's iframe,
// which now points at a fresh container and session.
type GrainRestarted struct {
	ID types.GrainID
}

// UpdateGrainApp asks the grain controller to switch the grain to the newest
// installed version of its app that the caller can see. The server writes a
// backup and stops the app first.
type UpdateGrainApp struct {
	ID types.GrainID
}

// GrainAppUpdated records a successful update and reloads the grain's iframe,
// which now points at the new package.
type GrainAppUpdated struct {
	ID types.GrainID
}

// ToggleDebugLog opens or closes the grain's debug log panel. Opening fetches
// the buffered tail and starts polling; closing stops the polling by making
// later results stale.
type ToggleDebugLog struct {
	ID types.GrainID
}

// PollDebugLog asks for another fetch of the debug log. It is sent by a timer
// command, so it carries the epoch of the panel opening it belongs to.
type PollDebugLog struct {
	ID       types.GrainID
	Epoch    uint64
	SinceSeq uint64
}

// DebugLogLines delivers a batch of debug log lines and schedules the next
// poll. A batch whose epoch is stale (the panel was closed or reopened) is
// dropped.
type DebugLogLines struct {
	ID      types.GrainID
	Epoch   uint64
	Lines   []DebugLogLine
	NextSeq uint64
}

// PollGrainUsage asks for another fetch of the focused grain's cgroup usage
// (M6-05a R5). It is sent by a timer command and carries the focus epoch.
type PollGrainUsage struct {
	ID    types.GrainID
	Epoch uint64
}

// GrainUsageReceived delivers a usage snapshot and schedules the next poll.
type GrainUsageReceived struct {
	ID    types.GrainID
	Epoch uint64
	Usage GrainUsage
}

// LoadCapabilities asks the grain controller for its offered and saved
// capabilities (M8-02). Sent when the settings page opens, when the grain
// arrives after a deep link, and after a successful revoke.
type LoadCapabilities struct {
	ID types.GrainID
}

// CapabilitiesLoaded delivers listCapabilities' result. Err is set when the
// RPC failed; the page shows it inline rather than replacing the lists.
type CapabilitiesLoaded struct {
	ID      types.GrainID
	Offered []GrainOfferedCapability
	Saved   []GrainSavedCapability
	Err     error
}

// RequestRevokeCapability opens the in-shell confirmation modal for one saved
// capability. Nothing is revoked until ConfirmRevokeCapability is sent.
type RequestRevokeCapability struct {
	ID     types.GrainID
	Prefix []byte
	Label  string
}

// CancelRevokeCapability closes the revoke confirmation modal without acting.
type CancelRevokeCapability struct{}

// ConfirmRevokeCapability accepts the pending revoke and asks the server to
// delete the saved reference.
type ConfirmRevokeCapability struct {
	ID types.GrainID
}

// RevokeCapability calls UiView.Controller.revokeCapability for the prefix.
type RevokeCapability struct {
	ID     types.GrainID
	Prefix []byte
}

// CapabilityRevokeResult carries the server's ok/message answer (or the RPC
// error). OK triggers a reload of both lists; a refusal shows inline.
type CapabilityRevokeResult struct {
	ID      types.GrainID
	OK      bool
	Message string
}

// UpsertTrashedGrain adds or replaces a grain in the trash list.
type UpsertTrashedGrain struct {
	ID    types.GrainID
	Grain Grain
}

type RemoveTrashedGrain struct {
	ID types.GrainID
}

type ClearTrashedGrains struct{}

// SetTrashedViews stores the visitor's trash keyring, so a trash or restore
// can resync the trash list.
type SetTrashedViews struct {
	Views external.UiView_Keyring
}

type EditEmailLogin struct {
	NewValue string
}

type EditEmailToken struct {
	NewValue string
}

type SubmitEmailLogin struct {
}

type SubmitEmailToken struct {
}

type LoginSessionResult struct {
	Result orerr.OrErr[Sessions]
}

// The user has selected an spk file to upload & install
type NewAppPkgFile struct {
	Name   string
	Size   int
	Reader streams.ReadableStreamDefaultReader
}

// The admin-only "Install for everyone" checkbox changed. The file input
// starts the install on selection, so the flag must be set before choosing
// the file.
type EditInstallGlobal struct {
	Global bool
}

// The user has selected a backup zip to restore as a new grain.
type RestoreBackupFile struct {
	File js.Value
}

// ToggleSidebar collapses/expands the narrow-layout navigation (M7-03b R6).
type ToggleSidebar struct{}

// EscapeKey is sent by the modal keydown handler when the user presses Escape;
// Update closes the topmost dialog.
type EscapeKey struct{}

// Navigate is the URL has changed. We never send this one explicitly from UI code; instead
// we set up an event listener for the "hashchange" event in our main function.
// All of our URLs start with #, so this covers everything.
type Navigate struct {
	// Path & fragment parts of the new URL:
	Path, Fragment string
}

// OfferReceived is a powerbox offer the server pushed over ServerEvents
// (M4-04b). Offer carries no capnp pointers, so it survives the RPC message.
type OfferReceived struct {
	Offer powerbox.Offer
}

// OffersLoaded is the result of the pendingOffers fetch done on page load: the
// offers registered while no shell was subscribed. It is merged with anything
// already pushed, by token, so a reload-induced double delivery shows one
// dialog.
type OffersLoaded struct {
	Offers []powerbox.Offer
}

// AcceptOffer asks the server to resolve an offer dialog. Action is one of
// "add", "open", "save" or "dismiss"; GrainID is the offering grain, which the
// shell needs for "open" (the server re-derives it from the registration).
type AcceptOffer struct {
	Token   string
	GrainID string
	Action  string
}

// OfferResolved reports the outcome of AcceptOffer. The dialog entry is removed
// either way: an expired or refused token must not stay on screen, because
// clicking it again can only fail.
type OfferResolved struct {
	Token   string
	GrainID string
	Action  string
	ViewID  string
	Err     error
}

func (msg NewError) Update(m *Model) Cmd {
	m.Errors = append(m.Errors, msg.Err)
	return nil
}

func (msg ToggleSidebar) Update(m *Model) Cmd {
	m.SidebarCollapsed = !m.SidebarCollapsed
	return nil
}

// EscapeKey closes the topmost dialog, mirroring its own close button: the
// offer queue advances, the powerbox picker is cancelled, and the share dialog
// navigates back to the grain page.
func (msg EscapeKey) Update(m *Model) Cmd {
	if len(m.Offers) > 0 {
		offer := m.Offers[0]
		return AcceptOffer{
			Token:   offer.Token,
			GrainID: offer.GrainID,
			Action:  "dismiss",
		}.Update(m)
	}
	if m.PowerboxRequest != nil {
		return PowerboxCancelRequest{}.Update(m)
	}
	if m.CurrentFocus == FocusGrainSettings && m.GrainSettings.Confirm != nil {
		return CancelRevokeCapability{}.Update(m)
	}
	if m.CurrentFocus == FocusShareGrain {
		id := m.FocusedGrain
		return func(_ context.Context, _ func(Msg)) {
			if id != "" {
				navigate("#/grain/" + string(id))
			}
		}
	}
	return nil
}

func (msg UpsertGrain) Update(m *Model) Cmd {
	m.Grains[msg.ID].Controller.Release()
	m.Grains[msg.ID] = msg.Grain
	// A deep link to #/share-grain/<id> can arrive before the keyring sync
	// does; initialise the dialog as soon as the app's permissions are known.
	if m.CurrentFocus == FocusShareGrain && m.Share.GrainID == msg.ID {
		if !m.Share.Inited {
			m.Share = newShareDialog(msg.ID, msg.Grain)
			return LoadGrants{ID: msg.ID}.Update(m)
		}
		if !m.Share.GrantsLoaded {
			return LoadGrants{ID: msg.ID}.Update(m)
		}
	}
	if m.CurrentFocus == FocusGrainSettings && m.GrainSettings.GrainID == msg.ID &&
		!m.GrainSettings.Loaded {
		return LoadCapabilities{ID: msg.ID}.Update(m)
	}
	if m.CurrentFocus == FocusLoadShared {
		return func(context.Context, func(Msg)) {
			navigate("#/grain/" + string(msg.ID))
		}
	}
	if m.CurrentFocus == FocusOpenGrain && m.FocusedGrain == msg.ID {
		// A deep link can arrive before the keyring sync does; start the
		// usage poll as soon as the grain's controller is available.
		return startGrainUsage(m, msg.ID)
	}
	return nil
}

func (msg RemoveGrain) Update(m *Model) Cmd {
	m.Grains[msg.ID].Controller.Release()
	delete(m.Grains, msg.ID)
	return nil
}

func (ClearGrains) Update(m *Model) Cmd {
	// A resync (see ResyncGrains) pushes Clear then one Upsert per grain,
	// so release the controllers of the snapshot being replaced rather
	// than leaking them on every refresh.
	for _, grain := range m.Grains {
		grain.Controller.Release()
	}
	m.Grains = make(map[types.GrainID]Grain)
	return nil
}

func (msg UpsertTrashedGrain) Update(m *Model) Cmd {
	m.TrashedGrains[msg.ID].Controller.Release()
	m.TrashedGrains[msg.ID] = msg.Grain
	return nil
}

func (msg RemoveTrashedGrain) Update(m *Model) Cmd {
	m.TrashedGrains[msg.ID].Controller.Release()
	delete(m.TrashedGrains, msg.ID)
	return nil
}

func (ClearTrashedGrains) Update(m *Model) Cmd {
	// As in ClearGrains: release the snapshot being replaced, so a resync
	// does not leak one controller per trashed grain.
	for _, grain := range m.TrashedGrains {
		grain.Controller.Release()
	}
	m.TrashedGrains = make(map[types.GrainID]Grain)
	return nil
}

func (msg UpsertPackage) Update(m *Model) Cmd {
	m.Packages[msg.ID].Controller().Release()
	m.Packages[msg.ID] = msg.Pkg
	refreshApps(m)
	return nil
}

func (msg RemovePackage) Update(m *Model) Cmd {
	// TODO(perf): release the whole message?
	m.Packages[msg.ID].Controller().Release()
	delete(m.Packages, msg.ID)
	delete(m.PackageErrors, msg.ID)
	refreshApps(m)
	return nil
}

func (ClearPackages) Update(m *Model) Cmd {
	m.Packages = make(map[types.ID[external.Package]]external.Package)
	// A full list refresh means the refusal texts no longer describe the
	// list the user is looking at.
	m.PackageErrors = make(map[types.ID[external.Package]]string)
	refreshApps(m)
	return nil
}

// EditAppAction only changes local UI state; no RPC is involved.
func (msg EditAppAction) Update(m *Model) Cmd {
	m.AppAction[msg.Key] = msg.Index
	return nil
}

func (msg UninstallPackage) Update(m *Model) Cmd {
	l10n := m.L10N
	res, ok := m.LoginSessions.Get()
	if !ok {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.no_login_uninstall"))})
		}
	}
	login, err := res.Get()
	if err != nil {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: err})
		}
	}
	if !login.HasUser() {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.visitor_role"))})
		}
	}
	user := login.User.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.UninstallPackage(ctx,
			func(p external.UserSession_uninstallPackage_Params) error {
				return p.SetId(string(id))
			})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		if !res.Ok() {
			reason, err := res.Reason()
			if err != nil {
				reason = err.Error()
			}
			sendMsg(PackageUninstallFailed{ID: id, Reason: reason})
			return
		}
		sendMsg(PackageUninstalled{ID: id})
	}
}

// PackageUninstalled drops the app from the list and clears any refusal text
// left over from an earlier attempt. Releasing the controller only drops this
// client's reference; the server has already deleted the package.
func (msg PackageUninstalled) Update(m *Model) Cmd {
	if pkg, ok := m.Packages[msg.ID]; ok {
		pkg.Controller().Release()
		delete(m.Packages, msg.ID)
	}
	delete(m.PackageErrors, msg.ID)
	refreshApps(m)
	return nil
}

func (msg PackageUninstallFailed) Update(m *Model) Cmd {
	if m.PackageErrors == nil {
		m.PackageErrors = make(map[types.ID[external.Package]]string)
	}
	m.PackageErrors[msg.ID] = msg.Reason
	return nil
}

func (msg CloseGrain) Update(m *Model) Cmd {
	g, ok := m.OpenGrains[msg.ID]
	if ok {
		delete(m.OpenGrains, msg.ID)
		if m.CurrentFocus == FocusOpenGrain && m.FocusedGrain == msg.ID {
			m.CurrentFocus = FocusGrainList
			m.FocusedGrain = ""
		}
		m.GrainDomOrder.Remove(g.DomIndex)
	}
	persistOpenTabs(m)
	return nil
}

func (msg SpawnGrain) Update(m *Model) Cmd {
	l10n := m.L10N
	pkg := m.Packages[msg.PkgID]
	ctrl := pkg.Controller().AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		err := exn.Try0(func(throw exn.Thrower) {

			defer ctrl.Release()
			fut, rel := ctrl.Create(ctx, func(p external.Package_Controller_create_Params) error {
				return exn.Try0(func(throw exn.Thrower) {
					manifest, err := pkg.Manifest()
					throw(err)
					appTitle, err := manifest.AppTitle()
					throw(err)
					appTitleText, err := appTitle.DefaultText()
					throw(err)

					actions, err := manifest.Actions()
					throw(err)
					nounPhrase, err := actions.At(msg.Index).NounPhrase()
					throw(err)
					nounPhraseText, err := nounPhrase.DefaultText()
					throw(err)

					p.SetTitle(l10n.T("grains.untitled", appTitleText, nounPhraseText))
					p.SetActionIndex(uint32(msg.Index))
				})
			})
			defer rel()
			res, err := fut.Struct()
			throw(err)

			id, err := res.Id()
			throw(err)
			view, err := res.View()
			throw(err)
			grain, err := uiViewToGrain(view)
			throw(err)

			sendMsg(UpsertGrain{
				ID:    types.GrainID(id),
				Grain: grain,
			})
			navigate("#/grain/" + id)
		})
		if err != nil {
			sendMsg(NewError{Err: err})
		}
	}
}

func (msg LoginSessionResult) Update(m *Model) Cmd {
	m.LoginSessions = maybe.New(msg.Result)
	sess, err := msg.Result.Get()
	if err != nil {
		return nil
	}
	m.DemoBannerText = sess.DemoBannerText
	m.DemoResetInterval = sess.DemoResetInterval
	if sess.Locale != "" {
		m.L10N = intl.ForLocale(sess.Locale)
	}
	if !sess.HasUser() {
		// A visitor has no user session capability; there are no packages
		// to list and calling ListPackages would hit a null client. The
		// Apps page explains how to get the role.
		return nil
	}
	// M4-06a: the same session also starts the activity poll chain. The
	// first ActivityResult schedules the next poll, so there is exactly one
	// chain per page load.
	loadActivity := LoadActivity{}.Update(m)
	pkgs := listPackagesCommand(m)
	return func(ctx context.Context, sendMsg func(Msg)) {
		// TODO: there's no actual reason to wait for the result before doing all this:
		if loadActivity != nil {
			go loadActivity(ctx, sendMsg)
		}
		if pkgs != nil {
			pkgs(ctx, sendMsg)
		}
	}
}

// ReloadPackages re-runs the package listing for the current login session.
func (msg ReloadPackages) Update(m *Model) Cmd {
	return listPackagesCommand(m)
}

// listPackagesCommand returns a command that starts a ListPackages push for
// the current login session, or nil when there is no user session to ask.
func listPackagesCommand(m *Model) Cmd {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	login, err := res.Get()
	if err != nil || !login.HasUser() {
		return nil
	}
	user := login.User.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		pusher := collection.Pusher_ServerToClient(pusher[types.ID[external.Package], external.Package]{
			sendMsg: sendMsg,
			hooks:   pkgPusher{},
		})
		ret, rel := user.ListPackages(context.Background(), func(p external.UserSession_listPackages_Params) error {
			p.SetInto(pusher)
			return nil
		})
		defer rel()
		_, err := ret.Struct()
		if err != nil {
			println("listPackages(): " + err.Error())
		}
	}
}

func (msg EditEmailLogin) Update(m *Model) Cmd {
	m.LoginForm.EmailInput = msg.NewValue
	return nil
}

func (msg EditEmailToken) Update(m *Model) Cmd {
	m.LoginForm.TokenInput = msg.NewValue
	return nil
}

func (msg SubmitEmailLogin) Update(m *Model) Cmd {
	api := m.API
	address := m.LoginForm.EmailInput
	m.LoginForm.TokenSent = true
	m.LoginForm.EmailInput = ""
	return func(ctx context.Context, sendMsg func(Msg)) {
		authFut, relAuth := api.Authenticator(ctx, nil)
		defer relAuth()
		sendFut, relSend := authFut.Authenticator().
			SendEmailAuthToken(ctx, func(p external.Authenticator_sendEmailAuthToken_Params) error {
				return p.SetAddress(address)
			})
		defer relSend()
		if _, err := sendFut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
		}
	}
}

func (msg SubmitEmailToken) Update(m *Model) Cmd {
	return func(context.Context, func(Msg)) {
		js.Global().Get("location").Set("href", "/login/email/"+strings.TrimSpace(m.LoginForm.TokenInput))
	}
}

func (msg EditInstallGlobal) Update(m *Model) Cmd {
	m.InstallGlobal = msg.Global
	return nil
}

func (msg NewAppPkgFile) Update(m *Model) Cmd {
	l10n := m.L10N
	res, ok := m.LoginSessions.Get()
	if !ok {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.no_login_install"))})
		}
	}
	login, err := res.Get()
	if err != nil {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: err})
		}
	}
	if !login.HasUser() {
		return func(ctx context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.visitor_role"))})
		}
	}
	userSess := login.User.AddRef()
	global := m.InstallGlobal && m.IsAdmin()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer userSess.Release()
		c := js.Global().Get("console")
		c.Call("log", msg.Name, msg.Size, msg.Reader.Value)
		ipFut, rel := userSess.InstallPackage(ctx,
			func(p external.UserSession_installPackage_Params) error {
				p.SetGlobal(global)
				return nil
			})
		defer rel()

		// FIXME(M6-06 accepted risk, doc/hardening.md): See issue #11; probably a capnp bug but
		// blocking here gets rid of a spurrious unimplemented
		// exception.
		ipRes, err := ipFut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}

		stream := ipRes.Stream()
		pkgFut, rel := stream.GetPackage(ctx, nil)
		defer rel()
		wc := bytestream.ToWriteCloser(ctx, util.ByteStream(stream))
		_, err = msg.Reader.WriteTo(wc)
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		err = wc.Close()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		pkgRes, err := pkgFut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		pkgId, err := pkgRes.Id()
		if err != nil {
			sendMsg(NewError{Err: err})
		}
		pkg, err := pkgRes.Package()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		pkg, err = cloneStruct(pkg)
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(UpsertPackage{
			ID:  types.ID[external.Package](pkgId),
			Pkg: pkg,
		})

	}
}

func (msg EditSharePermission) Update(m *Model) Cmd {
	if msg.Index < 0 || msg.Index >= len(m.Share.Checked) {
		return nil
	}
	m.Share.Checked[msg.Index] = msg.Checked
	// The checkboxes no longer match any role the app offers.
	m.Share.Role = ShareRoleCustom
	return nil
}

func (msg EditShareRole) Update(m *Model) Cmd {
	grain, ok := m.Grains[m.Share.GrainID]
	if !ok || !grain.ViewInfoKnown {
		return nil
	}
	n := len(grain.ViewInfo.Permissions)
	switch {
	case msg.Role == ShareRoleFullAccess:
		m.Share.Role = ShareRoleFullAccess
		m.Share.Checked = allPermissions(n)
	case msg.Role >= 0 && msg.Role < len(grain.ViewInfo.Roles):
		m.Share.Role = msg.Role
		m.Share.Checked = rolePermissions(grain.ViewInfo.Roles[msg.Role], n)
	}
	return nil
}

func (msg EditShareNote) Update(m *Model) Cmd {
	m.Share.Note = msg.Note
	return nil
}

func (msg EditShareExpiry) Update(m *Model) Cmd {
	m.Share.Expiry = msg.Seconds
	return nil
}

// maxShareNoteLen bounds the note stored with a share link. The input has a
// matching maxlength; this clamp covers a value that slipped past it.
const maxShareNoteLen = 255

func (msg ConfirmShare) Update(m *Model) Cmd {
	l10n := m.L10N
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.grain_not_loaded_share"))})
		}
	}
	if msg.ID != m.Share.GrainID || m.Share.Link != "" {
		// The dialog moved on (or the link was already created); a second
		// click must not mint another token.
		return nil
	}
	ctrl := grain.Controller.AddRef()
	// Snapshot the dialog: the user may keep editing (or the dialog may be
	// reset) while the RPC is in flight.
	checked := append([]bool(nil), m.Share.Checked...)
	note := truncateRunes(m.Share.Note, maxShareNoteLen)
	expiry := m.Share.Expiry
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.MakeSharingToken(
			ctx,
			func(p external.UiView_Controller_makeSharingToken_Params) error {
				perms, err := p.NewPermissions(int32(len(checked)))
				if err != nil {
					return err
				}
				for i, granted := range checked {
					perms.Set(i, granted)
				}
				if err := p.SetNote(note); err != nil {
					return err
				}
				p.SetExpiresInSeconds(expiry)
				return nil
			},
		)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		token, err := res.Token()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(ShareLinkCreated{ID: msg.ID, Token: token})
		// R6: refresh the grain's link list so the new entry appears.
		// M2-02 is what renders it; the model field exists already.
		sendMsg(ListSharingTokens(msg))
	}
}

// truncateRunes cuts s to at most n runes, so a multi-byte character is never
// split in half.
func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func (msg ListSharingTokens) Update(m *Model) Cmd {
	grain := m.Grains[msg.ID]
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.ListSharingTokens(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		infos, err := res.Tokens()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		tokens := make([]SharingToken, 0, infos.Len())
		for i := 0; i < infos.Len(); i++ {
			token, err := sharingTokenFromInfo(infos.At(i))
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			tokens = append(tokens, token)
		}
		sendMsg(SharingTokensResult{ID: id, Tokens: tokens})
	}
}

// sharingTokenFromInfo copies one listed token out of its message. The result
// must not keep pointing into the RPC response, which is released with the
// call.
func sharingTokenFromInfo(info external.SharingTokenInfo) (SharingToken, error) {
	var token SharingToken
	id, err := info.Id()
	if err != nil {
		return token, err
	}
	token.ID = append([]byte(nil), id...)
	token.Note, err = info.Note()
	if err != nil {
		return token, err
	}
	permList, err := info.Permissions()
	if err != nil {
		return token, err
	}
	token.Permissions = make([]bool, permList.Len())
	for j := range token.Permissions {
		token.Permissions[j] = permList.At(j)
	}
	// 0 means the row predates the createdAt column (or was imported); the
	// page renders "unknown" rather than the Unix epoch.
	if created := info.Created(); created != 0 {
		token.Created = time.Unix(int64(created), 0)
	}
	return token, nil
}

func (msg SharingTokensResult) Update(m *Model) Cmd {
	grain := m.OpenGrains[msg.ID]
	grain.SharingTokens = msg.Tokens
	m.OpenGrains[msg.ID] = grain
	return nil
}

// LoadSharingLinks calls UserSession.listSharingTokens. A visitor has no user
// session capability, so the shell never reaches this page for one; guard
// anyway rather than calling a null client.
func (msg LoadSharingLinks) Update(m *Model) Cmd {
	l10n := m.L10N
	res, ok := m.LoginSessions.Get()
	if !ok {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(m.L10N.T("errors.no_login_shared_links"))})
		}
	}
	sessions, err := res.Get()
	if err != nil {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: err})
		}
	}
	if !sessions.HasUser() {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.visitor_role"))})
		}
	}
	user := sessions.User.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.ListSharingTokens(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		groups, err := res.Grains()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		out := make([]GrainSharingLinks, groups.Len())
		for i := range out {
			group := groups.At(i)
			grainID, err := group.GrainId()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			title, err := group.GrainTitle()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			infos, err := group.Tokens()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			tokens := make([]SharingToken, infos.Len())
			for j := range tokens {
				token, err := sharingTokenFromInfo(infos.At(j))
				if err != nil {
					sendMsg(NewError{Err: err})
					return
				}
				tokens[j] = token
			}
			out[i] = GrainSharingLinks{
				GrainID:    types.GrainID(grainID),
				GrainTitle: title,
				Tokens:     tokens,
			}
		}
		sendMsg(SharingLinksResult{Grains: out})
	}
}
func (msg SharingLinksResult) Update(m *Model) Cmd {
	m.SharingLinks = msg.Grains
	m.SharingLinksLoaded = true
	return nil
}

func (msg RevokeSharingToken) Update(m *Model) Cmd {
	grain := m.Grains[msg.ID]
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	tokenID := append([]byte(nil), msg.TokenID...)
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.RevokeSharingToken(
			ctx,
			func(p external.UiView_Controller_revokeSharingToken_Params) error {
				return p.SetId(tokenID)
			},
		)
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(SharingTokenRevoked{ID: id, TokenID: tokenID})
	}
}

func (msg SharingTokenRevoked) Update(m *Model) Cmd {
	grain := m.OpenGrains[msg.ID]
	remaining := grain.SharingTokens[:0]
	for _, token := range grain.SharingTokens {
		if !bytes.Equal(token.ID, msg.TokenID) {
			remaining = append(remaining, token)
		}
	}
	grain.SharingTokens = remaining
	m.OpenGrains[msg.ID] = grain

	// The shared-links page is fetched as one grouped snapshot, so drop the
	// row there too. A grain whose last link was revoked disappears from
	// the page, matching the server's "only grains with live links" rule.
	groups := m.SharingLinks[:0]
	for _, group := range m.SharingLinks {
		if group.GrainID != msg.ID {
			groups = append(groups, group)
			continue
		}
		tokens := group.Tokens[:0]
		for _, token := range group.Tokens {
			if !bytes.Equal(token.ID, msg.TokenID) {
				tokens = append(tokens, token)
			}
		}
		if len(tokens) == 0 {
			continue
		}
		group.Tokens = tokens
		groups = append(groups, group)
	}
	m.SharingLinks = groups
	return nil
}

func (msg ShareLinkCreated) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		// The dialog was closed or reset while the RPC was in flight.
		return nil
	}
	// The share URL is rooted at the server the shell itself was loaded
	// from, not the request host; that keeps it correct behind a proxy.
	root := m.ServerAddr.Root()
	m.Share.Link = root.String() + "/#/shared/" + msg.Token
	return nil
}

// grantFromInfo copies one listed grant out of its capnp message, which is
// released when the RPC ends.
func grantFromInfo(info external.GrantInfo) (GrainGrant, error) {
	var g GrainGrant
	id, err := info.AccountId()
	if err != nil {
		return g, err
	}
	g.AccountID = id
	if g.DisplayName, err = info.DisplayName(); err != nil {
		return g, err
	}
	if g.Handle, err = info.Handle(); err != nil {
		return g, err
	}
	permList, err := info.Permissions()
	if err != nil {
		return g, err
	}
	g.Permissions = make([]bool, permList.Len())
	for i := range g.Permissions {
		g.Permissions[i] = permList.At(i)
	}
	if g.Note, err = info.Note(); err != nil {
		return g, err
	}
	if created := info.Created(); created != 0 {
		g.Created = time.Unix(int64(created), 0)
	}
	if g.GrantorID, err = info.GrantorId(); err != nil {
		return g, err
	}
	return g, nil
}

// LoadGrants fetches the grain's named grants. A grain whose controller has
// not been handed to the shell yet is skipped; UpsertGrain retries once it is.
func (msg LoadGrants) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok || !grain.Controller.IsValid() {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.ListGrants(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		infos, err := res.Grants()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		grants := make([]GrainGrant, 0, infos.Len())
		for i := 0; i < infos.Len(); i++ {
			g, err := grantFromInfo(infos.At(i))
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			grants = append(grants, g)
		}
		sendMsg(GrantsResult{ID: id, Grants: grants})
	}
}

func (msg GrantsResult) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		return nil
	}
	m.Share.Grants = msg.Grants
	m.Share.GrantsLoaded = true
	return nil
}

// EditGrantQuery runs UserSession.findAccounts for the add field. The lookup
// never creates accounts, so an unknown address simply yields no match.
func (msg EditGrantQuery) Update(m *Model) Cmd {
	m.Share.AddQuery = msg.Query
	query := strings.TrimSpace(msg.Query)
	if query == "" {
		m.Share.AddMatches = nil
		return nil
	}
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	sessions, err := res.Get()
	if err != nil || !sessions.HasUser() {
		return nil
	}
	user := sessions.User.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.FindAccounts(ctx, func(p external.UserSession_findAccounts_Params) error {
			return p.SetQuery(query)
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		accounts, err := res.Accounts()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		matches := make([]AccountMatch, 0, accounts.Len())
		for i := 0; i < accounts.Len(); i++ {
			account := accounts.At(i)
			var match AccountMatch
			if match.ID, err = account.Id(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			if match.DisplayName, err = account.DisplayName(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			if match.Handle, err = account.Handle(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			if match.Email, err = account.Email(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			matches = append(matches, match)
		}
		sendMsg(GrantMatchesResult{Query: query, Matches: matches})
	}
}

func (msg GrantMatchesResult) Update(m *Model) Cmd {
	// Ignore a reply for text the user has already changed.
	if msg.Query != strings.TrimSpace(m.Share.AddQuery) {
		return nil
	}
	m.Share.AddMatches = msg.Matches
	return nil
}

// AddGrant shares with one account using the dialog's current permission set
// and note, then reloads the People list.
func (msg AddGrant) Update(m *Model) Cmd {
	l10n := m.L10N
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.grain_not_loaded_share"))})
		}
	}
	if msg.ID != m.Share.GrainID {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	grantee := msg.AccountID
	checked := append([]bool(nil), m.Share.Checked...)
	note := truncateRunes(m.Share.Note, maxShareNoteLen)
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.AddGrant(ctx, func(p external.UiView_Controller_addGrant_Params) error {
			if err := p.SetGrantee(grantee); err != nil {
				return err
			}
			perms, err := p.NewPermissions(int32(len(checked)))
			if err != nil {
				return err
			}
			for i, granted := range checked {
				perms.Set(i, granted)
			}
			return p.SetNote(note)
		})
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrantAdded{ID: msg.ID})
	}
}
func (msg GrantAdded) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		return nil
	}
	m.Share.AddQuery = ""
	m.Share.AddMatches = nil
	return LoadGrants(msg).Update(m)
}

// RemoveGrant revokes the caller's grant to one account, then reloads the
// People list.
func (msg RemoveGrant) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok || !grain.Controller.IsValid() {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	grantee := msg.AccountID
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.RemoveGrant(ctx, func(p external.UiView_Controller_removeGrant_Params) error {
			return p.SetGrantee(grantee)
		})
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrantRemoved{ID: id, AccountID: grantee})
	}
}

func (msg GrantRemoved) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		return nil
	}
	return LoadGrants{ID: msg.ID}.Update(m)
}

func (msg SetViews) Update(m *Model) Cmd {
	m.Views.Release()
	m.Views = msg.Views
	return nil
}

func (msg SetTrashedViews) Update(m *Model) Cmd {
	m.TrashedViews.Release()
	m.TrashedViews = msg.Views
	return nil
}

// syncGrains runs one keyring Sync into a pusher that feeds the model. It
// blocks until the server has pushed the full snapshot and reports whether
// the sync completed without an error.
func syncGrains(ctx context.Context, views external.UiView_Keyring, hooks pusherHooks[types.GrainID, external.UiView], sendMsg func(Msg)) bool {
	syncFut, rel := views.Sync(ctx, func(p collection.Puller_sync_Params) error {
		p.SetInto(collection.Pusher_ServerToClient(pusher[types.GrainID, external.UiView]{
			sendMsg: sendMsg,
			hooks:   hooks,
		}))
		return nil
	})
	defer rel()
	if _, err := syncFut.Struct(); err != nil {
		sendMsg(NewError{Err: err})
		return false
	}
	return true
}

func (msg RestoreBackupFile) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		init := js.Global().Get("Object").New()
		init.Set("method", "POST")
		headers := js.Global().Get("Object").New()
		// The restore endpoint takes a raw application/zip body, which a form
		// post cannot produce; sending the File object as the body keeps the
		// upload streaming.
		headers.Set("Content-Type", "application/zip")
		init.Set("headers", headers)
		init.Set("body", msg.File)

		var onOK, onFail js.Func
		onFail = js.FuncOf(func(this js.Value, args []js.Value) any {
			defer onFail.Release()
			reason := l10n.T("errors.restore_request_failed")
			if len(args) > 0 {
				reason = args[0].Get("message").String()
			}
			sendMsg(NewError{Err: errors.New(reason)})
			return nil
		})
		onOK = js.FuncOf(func(this js.Value, args []js.Value) any {
			defer onOK.Release()
			resp := args[0]
			if resp.Get("ok").Bool() {
				// Refresh the grain list; the new grain is in the keyring.
				sendMsg(ResyncGrains{})
				return nil
			}
			var onText js.Func
			onText = js.FuncOf(func(this js.Value, args []js.Value) any {
				defer onText.Release()
				reason := l10n.T("errors.restore_failed")
				if len(args) > 0 {
					if text := strings.TrimSpace(args[0].String()); text != "" {
						reason = text
					}
				}
				sendMsg(NewError{Err: errors.New(reason)})
				return nil
			})
			resp.Call("text").Call("then", onText)
			return nil
		})
		js.Global().Call("fetch", "/grain/restore", init).Call("then", onOK, onFail)
	}
}

func (msg ResyncGrains) Update(m *Model) Cmd {
	views := m.Views.AddRef()
	trashed := m.TrashedViews.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer views.Release()
		defer trashed.Release()
		ok := syncGrains(ctx, views, grainPusher{}, sendMsg)
		if capnp.Client(trashed).IsValid() {
			syncGrains(ctx, trashed, trashedGrainPusher{}, sendMsg)
		}
		if ok {
			// Queued after every Upsert pushed by the sync, so the model has
			// the full grain list when GrainsSynced is processed.
			sendMsg(GrainsSynced{})
		}
	}
}

// GrainsSynced restores the persisted open-grain tabs after the initial
// keyring snapshot is in the model (M8-03 R3). It runs once: later resyncs
// (a rename, a trash) carry the same flag and do nothing.
func (msg GrainsSynced) Update(m *Model) Cmd {
	if m.TabStateReady {
		return nil
	}
	m.TabStateReady = true

	visible := make(map[string]bool, len(m.Grains))
	for id := range m.Grains {
		visible[string(id)] = true
	}
	// Filter against the freshly synced keyring before using any stored id;
	// a grain trashed, deleted or unshared while the page was closed must
	// not produce a tab or a request.
	saved := tabstate.Filter(loadSavedTabs(), visible)
	for _, tab := range saved.Tabs {
		id := types.GrainID(tab.ID)
		if _, ok := m.OpenGrains[id]; ok {
			// A deep link already opened this grain; keep its path.
			continue
		}
		m.openGrainTab(id, tab.Path)
	}

	// An explicit hash route (a grain deep link, the share dialog, another
	// page) owns the focus. Only the default grain-list focus adopts the
	// saved focused tab.
	var cmd Cmd
	if m.CurrentFocus == InitialFocus {
		if target := types.GrainID(tabstate.ChooseFocus("", saved)); target != "" {
			path := ""
			for _, tab := range saved.Tabs {
				if tab.ID == string(target) {
					path = tab.Path
					break
				}
			}
			m.FocusGrainPath(target, path)
			cmd = startGrainUsage(m, target)
		}
	}
	// The filtered list replaces the stored one, so stale ids are dropped
	// and the >1 rule applies to what actually survived.
	persistOpenTabs(m)
	return cmd
}

func (msg EditGrainTitle) Update(m *Model) Cmd {
	grain := m.Grains[msg.ID]
	grain.RenameInput = msg.NewValue
	m.Grains[msg.ID] = grain
	return nil
}

func (msg RenameGrain) Update(m *Model) Cmd {
	grain := m.Grains[msg.ID]
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	title := msg.Title
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.Rename(ctx, func(p external.UiView_Controller_rename_Params) error {
			return p.SetTitle(title)
		})
		defer rel()
		if _, err := fut.Struct(); err != nil {
			// Validation (empty/too long) and authorization failures
			// arrive here; surface them as ordinary UI errors.
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrainRenamed{ID: id, Title: title})
	}
}

func (msg GrainRenamed) Update(m *Model) Cmd {
	grain := m.Grains[msg.ID]
	grain.Title = msg.Title
	grain.RenameInput = ""
	m.Grains[msg.ID] = grain
	// The optimistic title above keeps the tab and list consistent
	// immediately; the sync makes the server's (trimmed) title
	// authoritative.
	return ResyncGrains{}.Update(m)
}

func (msg TrashGrain) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.Trash(ctx, nil)
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrainTrashed{ID: id})
	}
}

func (msg RestoreGrain) Update(m *Model) Cmd {
	grain, ok := m.TrashedGrains[msg.ID]
	if !ok {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.Restore(ctx, nil)
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrainRestored{ID: id})
	}
}

// GrainTrashed moves the grain out of the live list immediately, closes its
// tab (a trashed grain cannot be viewed), and asks for a resync of both
// lists. Moving the Grain keeps its controller reference alive for the trash
// list; releasing it here would be a double release when the resync replaces
// the snapshot.
func (msg GrainTrashed) Update(m *Model) Cmd {
	if grain, ok := m.Grains[msg.ID]; ok {
		delete(m.Grains, msg.ID)
		m.TrashedGrains[msg.ID] = grain
	}
	CloseGrain(msg).Update(m)
	return ResyncGrains{}.Update(m)
}

func (msg GrainRestored) Update(m *Model) Cmd {
	if grain, ok := m.TrashedGrains[msg.ID]; ok {
		delete(m.TrashedGrains, msg.ID)
		m.Grains[msg.ID] = grain
	}
	return ResyncGrains{}.Update(m)
}

func (msg DeletePermanently) Update(m *Model) Cmd {
	grain, ok := m.TrashedGrains[msg.ID]
	if !ok {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.DeletePermanently(ctx, nil)
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrainPurged{ID: id})
	}
}

// GrainPurged removes the grain from the trash list and resyncs it. The data
// is gone; releasing the controller only drops this client's reference.
func (msg GrainPurged) Update(m *Model) Cmd {
	if grain, ok := m.TrashedGrains[msg.ID]; ok {
		grain.Controller.Release()
		delete(m.TrashedGrains, msg.ID)
	}
	return ResyncGrains{}.Update(m)
}

func (msg RestartGrain) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.Restart(ctx, nil)
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrainRestarted{ID: id})
	}
}

// GrainRestarted bumps the grain's reload counter, which changes its iframe
// URL and makes the browser navigate it to the freshly started container.
func (msg GrainRestarted) Update(m *Model) Cmd {
	grain, ok := m.OpenGrains[msg.ID]
	if !ok {
		return nil
	}
	grain.ReloadCount++
	m.OpenGrains[msg.ID] = grain
	return nil
}

func (msg UpdateGrainApp) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.UpdateApp(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		message, err := res.Message_()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		if !res.Ok() {
			// A refusal (not upgradable, legacy app) is a normal UI outcome
			// with an explanation, not an RPC failure.
			sendMsg(NewError{Err: errors.New(message)})
			return
		}
		sendMsg(GrainAppUpdated{ID: id})
	}
}

// GrainAppUpdated clears the badge optimistically, reloads an open iframe (the
// old page belongs to the stopped old container) and resyncs the grain list so
// the update state comes from the server.
func (msg GrainAppUpdated) Update(m *Model) Cmd {
	if grain, ok := m.Grains[msg.ID]; ok {
		grain.AppVersion = grain.UpdateAppVersion
		grain.UpdateAvailable = false
		grain.UpdateUpgradable = false
		m.Grains[msg.ID] = grain
	}
	if og, ok := m.OpenGrains[msg.ID]; ok {
		og.ReloadCount++
		m.OpenGrains[msg.ID] = og
	}
	return ResyncGrains{}.Update(m)
}

// debugLogPollInterval is how often an open debug log panel asks the server
// for new lines. The server keeps the log in memory, so a poll is cheap.
const debugLogPollInterval = 2 * time.Second

// debugLogMaxDomLines caps how many lines the shell keeps. The server's ring
// evicts old lines on its own; this is a second bound so a long-open panel
// does not grow the DOM without limit.
const debugLogMaxDomLines = 2000

func (msg ToggleDebugLog) Update(m *Model) Cmd {
	og, ok := m.OpenGrains[msg.ID]
	if !ok {
		return nil
	}
	og.DebugLogEpoch++
	og.DebugLog = nil
	og.DebugLogNextSeq = 0
	og.DebugLogOpen = !og.DebugLogOpen
	m.OpenGrains[msg.ID] = og
	if !og.DebugLogOpen {
		return nil
	}
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return nil
	}
	return fetchDebugLog(grain.Controller, msg.ID, og.DebugLogEpoch, 0)
}

// fetchDebugLog fetches lines newer than since and reports them as a
// DebugLogLines message.
func fetchDebugLog(ctrl external.UiView_Controller, id types.GrainID, epoch, since uint64) Cmd {
	ctrl = ctrl.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.GetDebugLog(ctx, func(p external.UiView_Controller_getDebugLog_Params) error {
			p.SetSinceSeq(since)
			return nil
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		list, err := res.Lines()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		lines := make([]DebugLogLine, list.Len())
		for i := range lines {
			item := list.At(i)
			text, err := item.Text()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			stream, err := item.Stream()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			// 0 means the server recorded no timestamp; keep the zero
			// time so the panel omits a misleading epoch timestamp.
			var at time.Time
			if ms := item.Time(); ms != 0 {
				at = time.UnixMilli(int64(ms))
			}
			lines[i] = DebugLogLine{
				Seq:    item.Seq(),
				Stream: stream,
				Time:   at,
				Text:   text,
			}
		}
		sendMsg(DebugLogLines{
			ID:      id,
			Epoch:   epoch,
			Lines:   lines,
			NextSeq: res.NextSeq(),
		})
	}
}

func (msg DebugLogLines) Update(m *Model) Cmd {
	og, ok := m.OpenGrains[msg.ID]
	if !ok || !og.DebugLogOpen || og.DebugLogEpoch != msg.Epoch {
		// The panel was closed or reopened while this fetch was in
		// flight; its lines belong to a panel that no longer exists.
		return nil
	}
	og.DebugLog = append(og.DebugLog, msg.Lines...)
	if n := len(og.DebugLog); n > debugLogMaxDomLines {
		og.DebugLog = og.DebugLog[n-debugLogMaxDomLines:]
	}
	og.DebugLogNextSeq = msg.NextSeq
	m.OpenGrains[msg.ID] = og
	id, epoch, since := msg.ID, og.DebugLogEpoch, msg.NextSeq
	return func(ctx context.Context, sendMsg func(Msg)) {
		select {
		case <-time.After(debugLogPollInterval):
		case <-ctx.Done():
			return
		}
		sendMsg(PollDebugLog{ID: id, Epoch: epoch, SinceSeq: since})
	}
}

func (msg PollDebugLog) Update(m *Model) Cmd {
	og, ok := m.OpenGrains[msg.ID]
	if !ok || !og.DebugLogOpen || og.DebugLogEpoch != msg.Epoch {
		return nil
	}
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return nil
	}
	return fetchDebugLog(grain.Controller, msg.ID, msg.Epoch, msg.SinceSeq)
}

// usagePollInterval is how often the focused grain's cgroup usage is
// refreshed while its page is open (M6-05a R5). Reading the cgroup files is
// cheap; five seconds keeps the numbers visibly live without busy polling.
const usagePollInterval = 5 * time.Second

// startGrainUsage begins the usage poll chain for a focused grain, unless a
// chain for this same focus epoch is already running.
func startGrainUsage(m *Model, id types.GrainID) Cmd {
	grain, ok := m.Grains[id]
	if !ok {
		return nil
	}
	og, ok := m.OpenGrains[id]
	if !ok || og.UsagePolling {
		return nil
	}
	og.UsagePolling = true
	m.OpenGrains[id] = og
	return fetchGrainUsage(grain.Controller, id, og.UsageEpoch)
}

// fetchGrainUsage reads the grain's live cgroup usage from the server.
func fetchGrainUsage(ctrl external.UiView_Controller, id types.GrainID, epoch uint64) Cmd {
	ctrl = ctrl.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.GetUsage(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		u, err := res.Usage()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		usage := GrainUsage{
			Available:           u.Available(),
			MemoryCurrent:       u.MemoryCurrent(),
			MemoryMax:           u.MemoryMax(),
			CPUUsageUsec:        u.CpuUsageUsec(),
			CPUMaxQuota:         u.CpuMaxQuota(),
			CPUMaxPeriod:        u.CpuMaxPeriod(),
			PidsCurrent:         u.PidsCurrent(),
			PidsMax:             u.PidsMax(),
			DiskUsedBytes:       u.DiskUsedBytes(),
			DiskQuotaBytes:      u.DiskQuotaBytes(),
			DiskOverQuota:       u.DiskOverQuota(),
			DiskQuotaEnforced:   u.DiskQuotaEnforced(),
			MemoryPeak:          u.MemoryPeak(),
			MemoryAnon:          u.MemoryAnon(),
			MemoryFile:          u.MemoryFile(),
			MemoryKernel:        u.MemoryKernel(),
			MemorySlab:          u.MemorySlab(),
			MemorySock:          u.MemorySock(),
			MemoryShmem:         u.MemoryShmem(),
			MemoryEventsHigh:    u.MemoryEventsHigh(),
			MemoryEventsMax:     u.MemoryEventsMax(),
			MemoryEventsOOM:     u.MemoryEventsOom(),
			MemoryEventsOOMKill: u.MemoryEventsOomKill(),
		}
		if ms := u.SampledAtMillis(); ms != 0 {
			usage.SampledAt = time.UnixMilli(int64(ms))
		}
		sendMsg(GrainUsageReceived{
			ID:    id,
			Epoch: epoch,
			Usage: usage,
		})
	}
}

func (msg GrainUsageReceived) Update(m *Model) Cmd {
	og, ok := m.OpenGrains[msg.ID]
	if !ok || og.UsageEpoch != msg.Epoch {
		return nil
	}
	og.Usage = msg.Usage
	og.UsageLoaded = true
	if m.CurrentFocus != FocusOpenGrain || m.FocusedGrain != msg.ID {
		og.UsagePolling = false
		m.OpenGrains[msg.ID] = og
		return nil
	}
	m.OpenGrains[msg.ID] = og
	id, epoch := msg.ID, og.UsageEpoch
	return func(ctx context.Context, sendMsg func(Msg)) {
		select {
		case <-time.After(usagePollInterval):
		case <-ctx.Done():
			return
		}
		sendMsg(PollGrainUsage{ID: id, Epoch: epoch})
	}
}

func (msg PollGrainUsage) Update(m *Model) Cmd {
	og, ok := m.OpenGrains[msg.ID]
	if !ok || og.UsageEpoch != msg.Epoch {
		return nil
	}
	if m.CurrentFocus != FocusOpenGrain || m.FocusedGrain != msg.ID {
		og.UsagePolling = false
		m.OpenGrains[msg.ID] = og
		return nil
	}
	grain, ok := m.Grains[msg.ID]
	if !ok {
		og.UsagePolling = false
		m.OpenGrains[msg.ID] = og
		return nil
	}
	return fetchGrainUsage(grain.Controller, msg.ID, msg.Epoch)
}

// accountSessionsPayload mirrors the server's GET /account/sessions body.
type accountSessionsPayload struct {
	Sessions []struct {
		ID         string `json:"id"`
		IDPrefix   string `json:"idPrefix"`
		Current    bool   `json:"current"`
		CreatedAt  string `json:"createdAt"`
		LastSeenAt string `json:"lastSeenAt"`
		UserAgent  string `json:"userAgent"`
		RemoteAddr string `json:"remoteAddr"`
	} `json:"sessions"`
}

// fetchSessionJSON posts (or gets) a JSON session endpoint and hands the
// response body to onBody when the status is 2xx. On a non-2xx status it sends
// the server's error text as a NewError instead.
func fetchSessionJSON(
	l10n intl.L10N,
	method, path string,
	sendMsg func(Msg),
	onBody func([]byte),
) {
	init := js.Global().Get("Object").New()
	init.Set("method", method)
	// Same-origin is fetch's default, but be explicit: the whole
	// authentication story is the cookie.
	init.Set("credentials", "same-origin")

	var onFail, onOK, onText js.Func
	ok := false
	onFail = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onFail.Release()
		reason := l10n.T("errors.request_failed")
		if len(args) > 0 {
			if msg := args[0].Get("message"); msg.Type() == js.TypeString && msg.String() != "" {
				reason = msg.String()
			}
		}
		sendMsg(NewError{Err: errors.New(reason)})
		return nil
	})
	onText = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onText.Release()
		body := []byte(args[0].String())
		if !ok {
			var payload struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &payload) == nil && payload.Error != "" {
				sendMsg(NewError{Err: errors.New(payload.Error)})
			} else {
				sendMsg(NewError{Err: errors.New(l10n.T("errors.request_failed"))})
			}
			return nil
		}
		onBody(body)
		return nil
	})
	onOK = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onOK.Release()
		resp := args[0]
		ok = resp.Get("ok").Bool()
		resp.Call("text").Call("then", onText)
		return nil
	})
	js.Global().Call("fetch", path, init).Call("then", onOK, onFail)
}

func (msg LoadAccountSessions) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchSessionJSON(l10n, "GET", "/account/sessions", sendMsg, func(body []byte) {
			var payload accountSessionsPayload
			if err := json.Unmarshal(body, &payload); err != nil {
				sendMsg(NewError{Err: errors.New(l10n.T("errors.session_list_read"))})
				return
			}
			sessions := make([]AccountSession, len(payload.Sessions))
			for i, s := range payload.Sessions {
				var created, lastSeen time.Time
				if t, err := time.Parse(time.RFC3339, s.CreatedAt); err == nil {
					created = t
				}
				if t, err := time.Parse(time.RFC3339, s.LastSeenAt); err == nil {
					lastSeen = t
				}
				sessions[i] = AccountSession{
					ID:         s.ID,
					IDPrefix:   s.IDPrefix,
					Current:    s.Current,
					CreatedAt:  created,
					LastSeenAt: lastSeen,
					UserAgent:  s.UserAgent,
					RemoteAddr: s.RemoteAddr,
				}
			}
			sendMsg(AccountSessionsResult{Sessions: sessions})
		})
	}
}

func (msg AccountSessionsResult) Update(m *Model) Cmd {
	m.AccountSessions = msg.Sessions
	m.AccountSessionsLoaded = true
	return nil
}

func (msg RevokeAccountSession) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		path := "/account/sessions/" + msg.ID + "/revoke"
		fetchSessionJSON(l10n, "POST", path, sendMsg, func(body []byte) {
			var payload struct {
				Current bool `json:"current"`
			}
			// A missing body is not an error: the revoke succeeded.
			json.Unmarshal(body, &payload)
			sendMsg(AccountSessionRevoked{ID: msg.ID, Current: payload.Current})
		})
	}
}

func (msg RevokeAllAccountSessions) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchSessionJSON(l10n, "POST", "/account/sessions/revoke-all", sendMsg, func([]byte) {
			sendMsg(LoadAccountSessions{})
		})
	}
}

func (msg AccountSessionRevoked) Update(m *Model) Cmd {
	if msg.Current {
		// The server expired the cookie in the same response. Reload so
		// the shell comes back with no session and shows the login form.
		js.Global().Get("location").Call("reload")
		return nil
	}
	remaining := m.AccountSessions[:0]
	for _, s := range m.AccountSessions {
		if s.ID != msg.ID {
			remaining = append(remaining, s)
		}
	}
	m.AccountSessions = remaining
	return LoadAccountSessions{}.Update(m)
}

func (msg Navigate) Update(m *Model) Cmd {
	loc := strings.TrimLeft(msg.Fragment, "/#")
	loc = strings.TrimRight(loc, "/")
	// The show-once token belongs to the API tokens page; leaving the page
	// (or reloading the hash) must not keep displaying it from memory.
	if loc != "api-tokens" {
		m.APITokenShown = ""
	}
	if !strings.HasPrefix(loc, "grain-settings/") {
		m.GrainSettings.Confirm = nil
	}
	if loc == "" {
		m.CurrentFocus = InitialFocus
	} else if loc == "apps" {
		m.CurrentFocus = FocusApps
	} else if loc == "market" {
		m.CurrentFocus = FocusMarket
		return LoadMarket{}.Update(m)
	} else if loc == "grains" {
		m.CurrentFocus = FocusGrainList
	} else if loc == "trash" {
		m.CurrentFocus = FocusTrash
	} else if loc == "sharing" {
		m.CurrentFocus = FocusSharedLinks
		return LoadSharingLinks{}.Update(m)
	} else if loc == "published" {
		m.CurrentFocus = FocusPublishedSites
		return LoadPublishedSites{}.Update(m)
	} else if loc == "api-tokens" {
		m.CurrentFocus = FocusAPITokens
		return LoadAPITokens{}.Update(m)
	} else if loc == "account/sessions" {
		m.CurrentFocus = FocusAccountSessions
		return LoadAccountSessions{}.Update(m)
	} else if loc == "account/profile" {
		m.CurrentFocus = FocusAccountProfile
		return LoadAccountProfile{}.Update(m)
	} else if loc == "activity" {
		// The poll chain started at page load keeps the feed fresh, so
		// navigating only selects the page; it must not start a second
		// chain.
		m.CurrentFocus = FocusActivity
	} else if eatPrefix(&loc, "grain-settings/") {
		grainID := types.GrainID(strings.Split(loc, "/")[0])
		m.FocusGrain(grainID)
		m.CurrentFocus = FocusGrainSettings
		m.GrainSettings = GrainSettingsState{GrainID: grainID}
		return LoadCapabilities{ID: grainID}.Update(m)
	} else if eatPrefix(&loc, "grain/") {
		parts := strings.SplitN(loc, "/", 2)
		var path string
		if len(parts) == 2 {
			path = parts[1]
		}
		grainID := types.GrainID(parts[0])
		m.FocusGrainPath(grainID, path)
		return startGrainUsage(m, grainID)
	} else if eatPrefix(&loc, "share-grain/") {
		grainID := types.GrainID(strings.Split(loc, "/")[0])
		m.FocusGrain(grainID)
		m.CurrentFocus = FocusShareGrain
		m.OpenShareDialog(grainID)
		return LoadGrants{ID: grainID}.Update(m)
	} else if eatPrefix(&loc, "shared/") {
		m.CurrentFocus = FocusLoadShared
		api := m.API.AddRef()

		var visitorSession external.VisitorSession
		if res, ok := m.LoginSessions.Get(); ok {
			if sessions, err := res.Get(); err == nil {
				visitorSession = sessions.Visitor.AddRef()
			}
		}

		return func(ctx context.Context, send func(Msg)) {
			defer visitorSession.Release()
			err := exn.Try0(func(throw exn.Thrower) {
				defer api.Release()
				restoreFut, rel := api.Restore(ctx, func(p external.ExternalApi_restore_Params) error {
					return p.SetSturdyRef([]byte(loc))
				})
				defer rel()
				getFut, rel := util.Getter(restoreFut.Cap()).Get(ctx, nil)
				defer rel()
				getterValue, err := getFut.Value().Struct()
				throw(err)
				kv := util.KeyValue(getterValue)
				key, err := kv.Key()
				throw(err)
				grainID := types.GrainID(key.Text())
				value, err := kv.Value()
				throw(err)
				grain, err := uiViewToGrain(external.UiView(value.Struct()))
				throw(err)

				if visitorSession.IsValid() {
					viewsFut, rel := visitorSession.Views(ctx, nil)
					defer rel()
					attachFut, rel := viewsFut.Views().Attach(ctx, func(p external.UiView_Keyring_attach_Params) error {
						return p.SetController(grain.Controller.AddRef())
					})
					defer rel()
					go func() {
						if _, err = attachFut.Struct(); err == nil {
							return
						}
						send(NewError{
							Err: exc.WrapError("attaching grain to keyring", err),
						})
					}()
				}

				send(UpsertGrain{
					ID:    grainID,
					Grain: grain,
				})
			})
			if err != nil {
				send(NewError{Err: err})
				return
			}
		}
	}
	// TODO: catchall?
	return nil
}

func (m *Model) FocusGrain(grainID types.GrainID) {
	m.CurrentFocus = FocusOpenGrain
	m.FocusedGrain = grainID
	og, ok := m.OpenGrains[grainID]
	if !ok {
		index := m.GrainDomOrder.Add(grainID)
		og = OpenGrain{
			DomIndex: index,
		}
	}
	// A new focus starts a fresh usage poll chain; any timer from the
	// previous focus carries an older epoch and is ignored.
	og.UsageEpoch++
	og.UsagePolling = false
	m.OpenGrains[grainID] = og
	persistOpenTabs(m)
}

// FocusGrainPath opens a grain at a location within it. Activity items carry
// such a path (M4-06a); the path is part of the iframe URL, so an already-open
// grain at another location navigates there instead of staying on the old page.
func (m *Model) FocusGrainPath(grainID types.GrainID, path string) {
	m.FocusGrain(grainID)
	og := m.OpenGrains[grainID]
	og.Path = strings.TrimLeft(path, "/")
	m.OpenGrains[grainID] = og
	persistOpenTabs(m)
}

func eatPrefix(s *string, prefix string) (ok bool) {
	if !strings.HasPrefix(*s, prefix) {
		return false
	}
	*s = (*s)[len(prefix):]
	return true
}

// OfferReceived queues a pushed powerbox offer (M4-04b). It is folded into
// OffersLoaded so the push and fetch paths share one merge rule: a push and a
// pendingOffers result can race after a reload, and the token decides.
func (msg OfferReceived) Update(m *Model) Cmd {
	return OffersLoaded{Offers: []powerbox.Offer{msg.Offer}}.Update(m)
}

// OffersLoaded merges offers fetched on page load into the queue. Duplicates
// (same token) are dropped; the server's order is kept.
func (msg OffersLoaded) Update(m *Model) Cmd {
	known := make(map[string]bool, len(m.Offers))
	for _, offer := range m.Offers {
		known[offer.Token] = true
	}
	for _, offer := range msg.Offers {
		if known[offer.Token] {
			continue
		}
		known[offer.Token] = true
		m.Offers = append(m.Offers, offer)
	}
	return nil
}

// AcceptOffer sends the user's choice for one offer to the server. The RPC runs
// off the model so the dialog stays responsive; OfferResolved removes the entry
// when the outcome arrives, success or failure.
func (msg AcceptOffer) Update(m *Model) Cmd {
	queued := false
	for _, offer := range m.Offers {
		if offer.Token == msg.Token {
			queued = true
			break
		}
	}
	if !queued {
		// Already resolved (a double click, or the queue moved on).
		return nil
	}

	api := m.API.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer api.Release()
		fut, rel := api.AcceptOffer(ctx, func(p external.ExternalApi_acceptOffer_Params) error {
			if err := p.SetToken(msg.Token); err != nil {
				return err
			}
			return p.SetAction(msg.Action)
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(OfferResolved{Token: msg.Token, GrainID: msg.GrainID, Action: msg.Action, Err: err})
			return
		}
		id, err := res.ViewId()
		if err != nil {
			sendMsg(OfferResolved{Token: msg.Token, GrainID: msg.GrainID, Action: msg.Action, Err: err})
			return
		}
		// ViewId points into the results message; copy it out before rel().
		sendMsg(OfferResolved{
			Token:   msg.Token,
			GrainID: msg.GrainID,
			Action:  msg.Action,
			ViewID:  string(append([]byte(nil), id...)),
		})
	}
}

// OfferResolved drops the resolved offer from the queue and reflects the
// outcome. "add" and "save" add a keyring entry, so the grain list is resynced;
// "open" also navigates to the offering grain, which is the only destination
// the shell can render (the grain list shows one row per grain, M4-02b).
func (msg OfferResolved) Update(m *Model) Cmd {
	remaining := m.Offers[:0]
	for _, offer := range m.Offers {
		if offer.Token != msg.Token {
			remaining = append(remaining, offer)
		}
	}
	m.Offers = remaining

	if msg.Err != nil {
		return NewError{Err: msg.Err}.Update(m)
	}
	switch msg.Action {
	case "add", "save":
		return ResyncGrains{}.Update(m)
	case "open":
		grainID := msg.GrainID
		return func(_ context.Context, _ func(Msg)) {
			if grainID != "" {
				navigate("#/grain/" + grainID)
			}
		}
	}
	return nil
}

// activityPollInterval is how often the shell refreshes the feed and the
// unread badge (M4-06a R5). Polling is the accepted trade-off; websockets
// would need a server push protocol the schema does not have.
const activityPollInterval = 30 * time.Second

// activityFeedCap bounds the client-side feed. The server page is 200; this
// only matters after a long session where every poll prepends new events.
const activityFeedCap = 200

// LoadActivity fetches one page of the feed plus the unread count. A missing
// user session (a guest identity, or sessions not yet loaded) is a no-op: the
// poll chain starts from LoginSessionResult, which only exists for the user
// role.
func (msg LoadActivity) Update(m *Model) Cmd {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	sessions, err := res.Get()
	if err != nil || !sessions.HasUser() {
		return nil
	}
	user := sessions.User.AddRef()
	since := msg.Since
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.Activity(ctx, func(p external.UserSession_activity_Params) error {
			p.SetSince(since)
			return nil
		})
		defer rel()
		result, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		list, err := result.Events()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		events := make([]ActivityEntry, list.Len())
		for i := range events {
			entry, err := activityEntryFrom(list.At(i))
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			events[i] = entry
		}

		// The count is a separate call so the feed page and the badge share
		// one poll. A failed count leaves the previous badge rather than
		// showing zero unread.
		unread := -1
		countFut, countRel := user.UnreadCount(ctx, nil)
		countRes, err := countFut.Struct()
		countRel()
		if err == nil {
			unread = int(countRes.Count())
		}

		// The ongoing-notification strip (M4-06b) rides the same poll: one
		// tick refreshes both, and a failed call leaves the previous strip
		// rather than claiming the notifications ended.
		var notifications []OngoingNotification
		fetched := false
		notifFut, notifRel := user.OngoingNotifications(ctx, nil)
		notifRes, err := notifFut.Struct()
		notifRel()
		if err == nil {
			list, err := notifRes.Notifications()
			if err == nil {
				fetched = true
				notifications = make([]OngoingNotification, 0, list.Len())
				for i := 0; i < list.Len(); i++ {
					item, err := ongoingNotificationFrom(list.At(i))
					if err != nil {
						sendMsg(NewError{Err: err})
						return
					}
					notifications = append(notifications, item)
				}
			}
		}

		sendMsg(ActivityResult{
			Since:                since,
			Events:               events,
			Next:                 result.Next(),
			Unread:               unread,
			Notifications:        notifications,
			NotificationsFetched: fetched,
		})
	}
}

// ongoingNotificationFrom copies one external.OngoingNotificationInfo out of
// its message; the model never keeps the capnp struct.
func ongoingNotificationFrom(info external.OngoingNotificationInfo) (OngoingNotification, error) {
	var n OngoingNotification
	var err error
	if n.ID, err = info.Id(); err != nil {
		return OngoingNotification{}, err
	}
	grainID, err := info.GrainId()
	if err != nil {
		return OngoingNotification{}, err
	}
	n.GrainID = types.GrainID(grainID)
	if n.GrainTitle, err = info.GrainTitle(); err != nil {
		return OngoingNotification{}, err
	}
	if n.Caption, err = info.Caption(); err != nil {
		return OngoingNotification{}, err
	}
	if created := info.Created(); created != 0 {
		n.Created = time.Unix(int64(created), 0)
	}
	return n, nil
}

// DismissNotification calls ExternalApi.dismissNotification (M4-06b R5). The
// server deletes the row and releases the grain's stay-awake handle; the
// shell only drops the strip entry once that returned.
func (msg DismissNotification) Update(m *Model) Cmd {
	api := m.API
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		fut, rel := api.DismissNotification(ctx, func(p external.ExternalApi_dismissNotification_Params) error {
			return p.SetId(id)
		})
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(NotificationDismissed{ID: id})
	}
}

// NotificationDismissed removes one notification from the strip.
func (msg NotificationDismissed) Update(m *Model) Cmd {
	kept := m.OngoingNotifications[:0]
	for _, n := range m.OngoingNotifications {
		if n.ID != msg.ID {
			kept = append(kept, n)
		}
	}
	m.OngoingNotifications = kept
	return nil
}

// activityEntryFrom copies one external.ActivityInfo out of its message.
func activityEntryFrom(info external.ActivityInfo) (ActivityEntry, error) {
	var entry ActivityEntry
	entry.ID = info.Id()
	grainID, err := info.GrainId()
	if err != nil {
		return ActivityEntry{}, err
	}
	entry.GrainID = types.GrainID(grainID)
	if entry.GrainTitle, err = info.GrainTitle(); err != nil {
		return ActivityEntry{}, err
	}
	if entry.Path, err = info.Path(); err != nil {
		return ActivityEntry{}, err
	}
	if entry.ThreadPath, err = info.ThreadPath(); err != nil {
		return ActivityEntry{}, err
	}
	entry.TypeID = info.TypeId()
	if entry.Title, err = info.Title(); err != nil {
		return ActivityEntry{}, err
	}
	if entry.Body, err = info.Body(); err != nil {
		return ActivityEntry{}, err
	}
	entry.Created = time.Unix(int64(info.Created()), 0)
	entry.Read = info.Read()
	return entry, nil
}

// ActivityResult replaces or merges the feed, updates the badge, and schedules
// the next poll. The merge de-dupes by id so an event delivered by both the
// initial page and a poll (a race across a load) appears once.
func (msg ActivityResult) Update(m *Model) Cmd {
	if msg.Since == 0 {
		m.ActivityFeed = msg.Events
	} else {
		seen := make(map[uint64]bool, len(msg.Events)+len(m.ActivityFeed))
		merged := make([]ActivityEntry, 0, len(msg.Events)+len(m.ActivityFeed))
		for _, entry := range msg.Events {
			if seen[entry.ID] {
				continue
			}
			seen[entry.ID] = true
			merged = append(merged, entry)
		}
		for _, entry := range m.ActivityFeed {
			if seen[entry.ID] {
				continue
			}
			seen[entry.ID] = true
			merged = append(merged, entry)
		}
		if len(merged) > activityFeedCap {
			merged = merged[:activityFeedCap]
		}
		m.ActivityFeed = merged
	}
	m.ActivityLoaded = true
	m.ActivityNext = msg.Next
	if msg.Unread >= 0 {
		m.UnreadActivity = msg.Unread
	}
	if msg.NotificationsFetched {
		m.OngoingNotifications = msg.Notifications
	}

	next := m.ActivityNext
	return func(ctx context.Context, sendMsg func(Msg)) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(activityPollInterval):
			sendMsg(LoadActivity{Since: next})
		}
	}
}

// MarkActivityRead marks one item read on the server. It is a no-op without a
// user session; the feed and the click-through only exist for the user role.
func (msg MarkActivityRead) Update(m *Model) Cmd {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	sessions, err := res.Get()
	if err != nil || !sessions.HasUser() {
		return nil
	}
	user := sessions.User.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.MarkActivityRead(ctx, func(p external.UserSession_markActivityRead_Params) error {
			ids, err := p.NewIds(1)
			if err != nil {
				return err
			}
			ids.Set(0, id)
			return nil
		})
		defer rel()
		result, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(ActivityRead{ID: id, Unread: int(result.Unread())})
	}
}

// ActivityRead reflects the server's answer: the item is read and the badge is
// the count the server just computed.
func (msg ActivityRead) Update(m *Model) Cmd {
	for i := range m.ActivityFeed {
		if m.ActivityFeed[i].ID == msg.ID {
			m.ActivityFeed[i].Read = true
			break
		}
	}
	m.UnreadActivity = msg.Unread
	return nil
}

// LoadCapabilities fetches the grain's offered and saved capabilities (M8-02).
// A grain whose controller is not known yet is skipped; UpsertGrain retries
// once the keyring sync has delivered it.
func (msg LoadCapabilities) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok || !grain.Controller.IsValid() {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.ListCapabilities(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(CapabilitiesLoaded{ID: id, Err: err})
			return
		}
		offeredRes, err := res.Offered()
		if err != nil {
			sendMsg(CapabilitiesLoaded{ID: id, Err: err})
			return
		}
		offered := make([]GrainOfferedCapability, 0, offeredRes.Len())
		for i := 0; i < offeredRes.Len(); i++ {
			item := offeredRes.At(i)
			quality, err := item.Quality()
			if err != nil {
				sendMsg(CapabilitiesLoaded{ID: id, Err: err})
				return
			}
			oc := GrainOfferedCapability{Quality: quality}
			tagsRes, err := item.Tags()
			if err != nil {
				sendMsg(CapabilitiesLoaded{ID: id, Err: err})
				return
			}
			for j := 0; j < tagsRes.Len(); j++ {
				tag := tagsRes.At(j)
				var gt GrainOfferedTag
				if gt.ID, err = tag.Id(); err != nil {
					sendMsg(CapabilitiesLoaded{ID: id, Err: err})
					return
				}
				if gt.InterfaceName, err = tag.InterfaceName(); err != nil {
					sendMsg(CapabilitiesLoaded{ID: id, Err: err})
					return
				}
				if gt.CanonicalURL, err = tag.CanonicalUrl(); err != nil {
					sendMsg(CapabilitiesLoaded{ID: id, Err: err})
					return
				}
				if gt.Authentication, err = tag.Authentication(); err != nil {
					sendMsg(CapabilitiesLoaded{ID: id, Err: err})
					return
				}
				gt.OAuthRequired = tag.OauthRequired()
				scopes, err := tag.OauthScopes()
				if err != nil {
					sendMsg(CapabilitiesLoaded{ID: id, Err: err})
					return
				}
				for k := 0; k < scopes.Len(); k++ {
					scope, err := scopes.At(k)
					if err != nil {
						sendMsg(CapabilitiesLoaded{ID: id, Err: err})
						return
					}
					gt.OAuthScopes = append(gt.OAuthScopes, scope)
				}
				gt.Unreadable = tag.Unreadable()
				oc.Tags = append(oc.Tags, gt)
			}
			offered = append(offered, oc)
		}

		savedRes, err := res.Saved()
		if err != nil {
			sendMsg(CapabilitiesLoaded{ID: id, Err: err})
			return
		}
		saved := make([]GrainSavedCapability, 0, savedRes.Len())
		for i := 0; i < savedRes.Len(); i++ {
			item := savedRes.At(i)
			prefix, err := item.TokenHashPrefix()
			if err != nil {
				sendMsg(CapabilitiesLoaded{ID: id, Err: err})
				return
			}
			var gs GrainSavedCapability
			gs.TokenHashPrefix = append([]byte(nil), prefix...)
			if gs.Label, err = item.Label(); err != nil {
				sendMsg(CapabilitiesLoaded{ID: id, Err: err})
				return
			}
			if gs.Kind, err = item.Kind(); err != nil {
				sendMsg(CapabilitiesLoaded{ID: id, Err: err})
				return
			}
			if created := item.Created(); created != 0 {
				gs.Created = time.Unix(int64(created), 0)
			}
			if gs.ProviderGrainID, err = item.ProviderGrainId(); err != nil {
				sendMsg(CapabilitiesLoaded{ID: id, Err: err})
				return
			}
			if gs.ProviderRole, err = item.ProviderRole(); err != nil {
				sendMsg(CapabilitiesLoaded{ID: id, Err: err})
				return
			}
			saved = append(saved, gs)
		}
		sendMsg(CapabilitiesLoaded{ID: id, Offered: offered, Saved: saved})
	}
}

func (msg CapabilitiesLoaded) Update(m *Model) Cmd {
	if msg.ID != m.GrainSettings.GrainID {
		return nil
	}
	m.GrainSettings.Loaded = true
	if msg.Err != nil {
		m.GrainSettings.LoadFailed = true
		m.GrainSettings.Error = msg.Err.Error()
		return nil
	}
	m.GrainSettings.LoadFailed = false
	m.GrainSettings.Offered = msg.Offered
	m.GrainSettings.Saved = msg.Saved
	m.GrainSettings.Error = ""
	return nil
}

func (msg RequestRevokeCapability) Update(m *Model) Cmd {
	if msg.ID != m.GrainSettings.GrainID {
		return nil
	}
	m.GrainSettings.Error = ""
	m.GrainSettings.Confirm = &CapabilityRevokeConfirm{
		Prefix: append([]byte(nil), msg.Prefix...),
		Label:  msg.Label,
	}
	return nil
}

func (msg CancelRevokeCapability) Update(m *Model) Cmd {
	m.GrainSettings.Confirm = nil
	return nil
}

func (msg ConfirmRevokeCapability) Update(m *Model) Cmd {
	if msg.ID != m.GrainSettings.GrainID {
		return nil
	}
	confirm := m.GrainSettings.Confirm
	if confirm == nil {
		return nil
	}
	m.GrainSettings.Confirm = nil
	return RevokeCapability{ID: msg.ID, Prefix: confirm.Prefix}.Update(m)
}

func (msg RevokeCapability) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok || !grain.Controller.IsValid() {
		m.GrainSettings.Error = m.L10N.T("capabilities.revoke_failed")
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	prefix := append([]byte(nil), msg.Prefix...)
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.RevokeCapability(ctx,
			func(p external.UiView_Controller_revokeCapability_Params) error {
				return p.SetTokenHashPrefix(prefix)
			})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(CapabilityRevokeResult{ID: id, OK: false, Message: err.Error()})
			return
		}
		text, err := res.Message_()
		if err != nil {
			sendMsg(CapabilityRevokeResult{ID: id, OK: false, Message: err.Error()})
			return
		}
		sendMsg(CapabilityRevokeResult{ID: id, OK: res.Ok(), Message: text})
	}
}

func (msg CapabilityRevokeResult) Update(m *Model) Cmd {
	if msg.ID != m.GrainSettings.GrainID {
		return nil
	}
	if !msg.OK {
		message := msg.Message
		if message == "" {
			message = m.L10N.T("capabilities.revoke_failed")
		}
		m.GrainSettings.Error = message
		return nil
	}
	m.GrainSettings.Error = ""
	// Refresh both lists so the revoked row disappears and a concurrent
	// change is picked up.
	return LoadCapabilities{ID: msg.ID}.Update(m)
}
