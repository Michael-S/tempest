package browsermain

// This file contains message types and Update handlers for messages_grains.go.
// A Msg type and its Update method live together in one domain file; message.go keeps the core wiring.

import (
	"context"
	"errors"
	"strings"
	"syscall/js"
	"time"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/tabstate"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/exn"
)

type UpsertGrain struct {
	ID    types.GrainID
	Grain Grain
}

type RemoveGrain struct {
	ID types.GrainID
}

type ClearGrains struct{}

type SpawnGrain struct {
	Index int
	PkgID types.ID[external.Package]
}

type CloseGrain struct {
	ID types.GrainID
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

// GrainRenamed records a successful rename. It updates the title in place and
// deliberately does not resync the keyring: a resync mints fresh session
// tokens, which changes the open grain's iframe URL and reloads the app.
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

// The user has selected a backup zip to restore as a new grain.
type RestoreBackupFile struct {
	File js.Value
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

					throw(p.SetTitle(l10n.T("grains.untitled", appTitleText, nounPhraseText)))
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
		return p.SetInto(collection.Pusher_ServerToClient(pusher[types.GrainID, external.UiView]{
			sendMsg: sendMsg,
			hooks:   hooks,
		}))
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
	// renameGrain validates and trims on the server; mirror the trim here so
	// the list, tab, and iframe title match what was stored. Do not resync:
	// the keyring would hand back a fresh session token, changing the iframe
	// URL and reloading the running app.
	grain.Title = strings.TrimSpace(msg.Title)
	grain.RenameInput = ""
	m.Grains[msg.ID] = grain
	return nil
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
