package browsermain

// This file contains the shell's core model/dispatch wiring (Cmd, Msg and
// navigation). A feature's Msg types and their Update handlers live together
// in the messages_<feature>.go file for that domain.

import (
	"context"
	"strings"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tea"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/exn"
)

type Cmd = func(context.Context, func(Msg))

type Msg = tea.Message[Model]

type NewError struct {
	Err error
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
