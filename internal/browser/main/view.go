package browsermain

import (
	"fmt"
	"strconv"
	"strings"
	"syscall/js"

	"zenhack.net/go/jsapi/streams"
	"zenhack.net/go/tea"
	"zenhack.net/go/tea/events"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/maps"
	"zenhack.net/go/util/slices"
)

var (
	h = builder.H
)

type (
	a = builder.A
	e = builder.E
)

func t(l10n intl.L10N, key string, args ...any) vdom.VNode {
	return builder.T(l10n.T(key, args...))
}

var dummyNode = h("div", a{"class": "dummy-node"}, nil)

func (m Model) pageTitle() string {
	switch m.CurrentFocus {
	case FocusOpenGrain, FocusShareGrain:
		return m.L10N.T("title.grain", m.Grains[m.FocusedGrain].Title)
	case FocusGrainList:
		return m.L10N.T("title.grains")
	case FocusTrash:
		return m.L10N.T("title.trash")
	case FocusApps:
		return m.L10N.T("title.apps")
	case FocusMarket:
		return m.L10N.T("title.market")
	case FocusLoadShared:
		return m.L10N.T("title.loading_shared")
	case FocusSharedLinks:
		return m.L10N.T("title.shared_links")
	case FocusAccountSessions:
		return m.L10N.T("title.active_sessions")
	case FocusAccountProfile:
		return m.L10N.T("title.account_profile")
	case FocusActivity:
		return m.L10N.T("title.activity")
	case FocusPublishedSites:
		return m.L10N.T("title.published_sites")
	case FocusAPITokens:
		return m.L10N.T("title.api_tokens")
	default:
		return m.L10N.T("title.default")
	}
}

func (m Model) View(ms tea.MessageSender[Model]) vdom.VNode {
	// Hack: a bit gross to be setting the title imperatively in View;
	// maybe integrate something more declarative into go-tea. This
	// is the best place to do it for now though, since we know
	// the state is up to date wrt. what's going to end up on the page
	// too.
	js.Global().Get("document").Set("title", m.pageTitle())

	content := dummyNode
	session, loginReady := m.LoginSessions.Get()
	if !loginReady {
		content = t(m.L10N, "common.loading")
	} else if session.Err() != nil {
		// TODO: deferrentiate between disconnects/failures. Or maybe just
		// tweak the API to return all this info in-band?
		content = viewLoginForm(m.L10N, m.LoginForm, ms)
	} else {
		switch m.CurrentFocus {
		case FocusGrainList:
			kvs := maps.Items(m.Grains)
			slices.SortOn(kvs, func(kv maps.KV[types.GrainID, Grain]) string {
				return kv.Value.Title
			})
			var grainNodes []vdom.VNode
			for _, kv := range kvs {
				grainNodes = append(
					grainNodes,
					viewGrain(m.L10N, ms, kv.Key, kv.Value),
				)
			}
			kids := []vdom.VNode{viewNavLinks(grainNodes...)}
			if m.HasUser() {
				// Restore creates a grain, so visitors (who cannot create
				// grains) do not get the control.
				kids = append(kids, viewRestoreBackupForm(m.L10N, ms))
			}
			content = h("div", nil, nil, kids...)
		case FocusApps:
			content = m.viewApps(ms)
		case FocusMarket:
			content = m.viewMarket(ms)
		case FocusOpenGrain:
			if m.FocusedGrain == "" {
				content = t(m.L10N, "grains.placeholder")
			}
		case FocusShareGrain:
			content = m.viewShareGrainDialog(ms)
		case FocusTrash:
			content = m.viewTrash(ms)
		case FocusLoadShared:
			content = t(m.L10N, "common.loading")
		case FocusSharedLinks:
			content = m.viewSharedLinks(ms)
		case FocusAccountSessions:
			content = m.viewAccountSessions(ms)
		case FocusAccountProfile:
			content = m.viewAccountProfile(ms)
		case FocusActivity:
			content = m.viewActivity(ms)
		case FocusPublishedSites:
			content = m.viewPublishedSites(ms)
		case FocusAPITokens:
			content = m.viewAPITokens(ms)
		case FocusGrainSettings:
			content = m.viewGrainSettings(ms)
		default:
			panic("Unknown focus value")
		}
	}
	keys := maps.Keys(m.OpenGrains)
	slices.SortOn(keys, func(k types.GrainID) string {
		return m.Grains[k].Title
	})
	var activeGrainNodes []vdom.VNode
	for _, k := range keys {
		activeGrainNodes = append(
			activeGrainNodes,
			viewOpenGrain(m.L10N, ms, k, m.Grains[k], m.OpenGrains[k], m.FocusedGrain == k, m.HasUser()),
		)
	}
	var iframes []vdom.VNode
	for _, id := range m.GrainDomOrder.Items {
		var vnode vdom.VNode
		if id == "" {
			vnode = dummyNode
		} else {
			vnode = viewGrainIframe(m, id)
		}
		iframes = append(iframes, vnode)
	}
	contentNodes := make([]vdom.VNode, 0, len(iframes)+2)
	if m.DemoBannerText != "" || m.DemoResetInterval != "" {
		contentNodes = append(contentNodes, viewDemoBanner(m.L10N, m.DemoBannerText, m.DemoResetInterval))
	}
	if m.IsAnonymous() && session.Err() == nil {
		// A guest opened a share link: say so, because the identity
		// is local to this browser and the account-only pages are
		// hidden rather than broken.
		contentNodes = append(contentNodes, viewGuestBanner(m.L10N))
	}
	contentNodes = append(contentNodes, content)
	// Ongoing notifications (M4-06b) sit above the page: the app is still
	// running (e.g. recording) and the user needs one control to stop it.
	if strip, ok := m.viewOngoingNotifications(ms); ok {
		contentNodes = append([]vdom.VNode{strip}, contentNodes...)
	}
	contentNodes = append(contentNodes, iframes...)

	sidebarClass := "main-ui__sidebar"
	if m.SidebarCollapsed {
		sidebarClass += " main-ui__sidebar--collapsed"
	}
	mainUiNodes := []vdom.VNode{
		h("div", a{"class": "main-ui__main"}, nil,
			h("div", a{"class": sidebarClass}, nil,
				h("div", a{"class": "main-ui__sidebar-header"}, nil,
					h("h1", nil, nil,
						h("a", a{"href": "#"}, nil,
							t(m.L10N, "common.tempest"),
						),
					),
					// R6: in the narrow layout the sidebar is a top bar and
					// this toggle collapses its navigation. Hidden on wide
					// screens by CSS (the nav is always shown there).
					h("button", a{
						"type":          "button",
						"class":         "nav-toggle",
						"aria-label":    m.L10N.T("nav.toggle_label"),
						"aria-expanded": strconv.FormatBool(!m.SidebarCollapsed),
						"aria-controls": "main-sidebar-nav",
					}, e{"click": ms.Event(ToggleSidebar{})},
						t(m.L10N, "nav.menu"),
					),
				),
				h("div", a{"id": "main-sidebar-nav", "class": "main-ui__sidebar-nav"}, nil,
					viewNavLinks(m.sidebarNavLinks()...),
					// Logout is a same-origin form post: SameSite=Strict keeps the
					// cookie on the request, and the server redirects to the root,
					// which reloads the shell without a session.
					h("form", a{"action": "/logout", "method": "post", "class": "logout-form"}, nil,
						h("button", a{"type": "submit"}, nil, t(m.L10N, "auth.logout")),
					),
					h("h2", nil, nil, t(m.L10N, "nav.grains")),
					h("nav", nil, nil,
						h("ul", a{"class": "nav-links"}, nil, activeGrainNodes...),
					),
				),
			),
			h("div", a{"class": "main-ui__content"}, nil, contentNodes...),
		),
	}

	for _, e := range m.Errors {
		mainUiNodes = append(
			mainUiNodes,
			// TODO: figure out how translating the error should work.
			h("div", a{"class": "error-notice"}, nil, builder.T(e.Error())),
		)
	}

	// A powerbox offer (M4-04b) is a modal over whatever page is showing.
	if dialog, ok := m.viewOfferDialog(ms); ok {
		mainUiNodes = append(mainUiNodes, dialog)
	}
	// An app's powerbox request (M4-04c) is the same kind of modal.
	if dialog, ok := m.viewPowerboxRequestDialog(ms); ok {
		mainUiNodes = append(mainUiNodes, dialog)
	}
	// The grain settings revoke confirmation (M8-02) is the same kind of
	// modal, so it gets the same focus trap and Escape handling.
	if dialog, ok := m.viewRevokeCapabilityDialog(ms); ok {
		mainUiNodes = append(mainUiNodes, dialog)
	}

	// Track modal open/close transitions for focus trapping and trigger
	// restoration (M7-03b R2).
	syncModalFocus(m)

	return h("body", nil, nil,
		h("div", a{"class": "main-ui"}, nil, mainUiNodes...),
	)
}

// viewPowerboxRequestDialog renders the picker for an app's powerbox request
// (M4-04c): the user's grains whose ViewInfo.matchRequests answer the app's
// query, plus Cancel. Choosing one sends the pick to the server, which mints
// the single-use token the app claims.
//
// Like the offer dialog, nothing here autofocuses: the grain iframe owns the
// focus, and the buttons are ordinary tab-order elements.
func (m Model) viewPowerboxRequestDialog(ms tea.MessageSender[Model]) (vdom.VNode, bool) {
	req := m.PowerboxRequest
	if req == nil {
		return dummyNode, false
	}
	requestingTitle := m.Grains[req.GrainID].Title
	if requestingTitle == "" {
		requestingTitle = string(req.GrainID)
	}

	onCancel := func(vdom.Event) any {
		ms.Send(PowerboxCancelRequest{})
		return nil
	}
	var kids []vdom.VNode
	kids = append(kids, h("h2", nil, nil, t(m.L10N, "powerbox.select_capability")))
	kids = append(kids, h("p", a{"class": "powerbox-request__from"}, nil,
		t(m.L10N, "share.requesting_capability", requestingTitle)))

	switch {
	case req.Error != "":
		kids = append(kids, h("p", a{"class": "powerbox-request__error"}, nil,
			builder.T(req.Error)))
	case len(req.Candidates) == 0:
		kids = append(kids, h("p", a{"class": "powerbox-request__empty"}, nil,
			t(m.L10N, "powerbox.no_candidates")))
	default:
		var rows []vdom.VNode
		for _, candidate := range req.Candidates {
			if candidate.Network {
				rows = append(rows, m.viewNetworkCandidate(ms, candidate))
				continue
			}
			grainID := candidate.GrainID
			label := candidate.Title
			if label == "" {
				label = string(grainID)
			}
			onSelect := func(vdom.Event) any {
				ms.Send(PowerboxSelectRequest{GrainID: grainID})
				return nil
			}
			rows = append(rows, h("li", a{"class": "powerbox-request__candidate"}, nil,
				h("button", a{"type": "button", "class": "powerbox-request__pick"},
					e{"click": &onSelect},
					builder.T(label),
				),
			))
		}
		kids = append(kids, h("ul", a{"class": "powerbox-request__candidates"}, nil, rows...))
	}
	kids = append(kids, h("div", a{"class": "powerbox-request__actions"}, nil,
		h("button", a{"type": "button", "class": "powerbox-request__cancel"},
			e{"click": &onCancel},
			t(m.L10N, "common.cancel"),
		),
	))

	content := h("div", a{"class": "powerbox-request"}, nil, kids...)
	closeBtn := h("button",
		a{
			"type":       "button",
			"class":      "close-button",
			"aria-label": m.L10N.T("powerbox.cancel_request"),
		},
		e{"click": &onCancel},
		t(m.L10N, "powerbox.cancel_request"),
	)
	return viewModal(m.L10N.T("powerbox.select_capability"), content, closeBtn), true
}

// viewNetworkCandidate renders the platform's IP network candidate (M4-09b):
// the host allowlist field and its Grant button. The button stays disabled
// while the field is empty, because an unrestricted grant is never offered
// (R3); the server would refuse it too.
func (m Model) viewNetworkCandidate(ms tea.MessageSender[Model], candidate PowerboxCandidate) vdom.VNode {
	req := m.PowerboxRequest
	if req == nil {
		return dummyNode
	}
	hosts := req.Hosts
	grantAttrs := a{"type": "button", "class": "powerbox-request__grant"}
	if len(powerbox.ParseHostList(hosts)) == 0 {
		grantAttrs["disabled"] = "disabled"
	}
	onGrant := func(vdom.Event) any {
		ms.Send(PowerboxGrantNetworkRequest{})
		return nil
	}
	return h("li", a{"class": "powerbox-request__candidate powerbox-request__candidate--network"}, nil,
		h("p", a{"class": "powerbox-request__network-title"}, nil,
			t(m.L10N, "powerbox.network_title")),
		h("p", a{"class": "powerbox-request__network-explain"}, nil,
			t(m.L10N, "powerbox.network_explain")),
		h("input", a{
			"type":        "text",
			"class":       "powerbox-request__hosts",
			"name":        "hosts",
			"value":       hosts,
			"placeholder": m.L10N.T("powerbox.network_placeholder"),
		}, e{
			"input": events.OnInput(func(value string) {
				ms.Send(EditPowerboxHosts{NewValue: value})
			}),
		}),
		h("button", grantAttrs, e{"click": &onGrant},
			t(m.L10N, "powerbox.grant_network")),
	)
}

// viewOfferDialog renders the powerbox offer dialog (M4-04b): the oldest
// pending offer, its display text, and the four actions the server
// understands. Only one dialog is on screen at a time; resolving it reveals the
// next queued offer.
//
// Keyboard and focus (R6): the buttons are ordinary <button> elements inside
// the modal, so they are in the tab order and answer Enter/Space without a
// handler. Nothing here autofocuses: the grain iframe is a separate document
// with its own focus, moving focus into the shell dialog would pull the user
// out of whatever they were typing, and dismissing the dialog removes its nodes
// without calling focus() anywhere, so the iframe keeps the focus it had.
func (m Model) viewOfferDialog(ms tea.MessageSender[Model]) (vdom.VNode, bool) {
	if len(m.Offers) == 0 {
		return dummyNode, false
	}
	offer := m.Offers[0]
	title := offer.Title
	if title == "" {
		// Sandstorm's convention: a null title means "the whole grain".
		title = m.Grains[types.GrainID(offer.GrainID)].Title
	}
	if title == "" {
		title = m.L10N.T("offer.default_title")
	}

	actionButton := func(class string, label vdom.VNode, action string) vdom.VNode {
		onClick := func(vdom.Event) any {
			ms.Send(AcceptOffer{
				Token:   offer.Token,
				GrainID: offer.GrainID,
				Action:  action,
			})
			return nil
		}
		return h("button",
			a{"type": "button", "class": class},
			e{"click": &onClick},
			label,
		)
	}

	kids := []vdom.VNode{
		h("h2", nil, nil, builder.T(title)),
	}
	if offer.VerbPhrase != "" {
		kids = append(kids, h("p", a{"class": "offer-dialog__verb"}, nil,
			builder.T(offer.VerbPhrase)))
	}
	if offer.Description != "" {
		kids = append(kids, h("p", a{"class": "offer-dialog__description"}, nil,
			builder.T(offer.Description)))
	}

	buttons := []vdom.VNode{
		actionButton("offer-dialog__add", t(m.L10N, "offer.add"), "add"),
	}
	if offer.GrainID != "" {
		buttons = append(buttons, actionButton("offer-dialog__open", t(m.L10N, "offer.open"), "open"))
	}
	buttons = append(buttons,
		actionButton("offer-dialog__save", t(m.L10N, "offer.save"), "save"),
		actionButton("offer-dialog__dismiss", t(m.L10N, "common.dismiss"), "dismiss"),
	)
	kids = append(kids, h("div", a{"class": "offer-dialog__actions"}, nil, buttons...))

	content := h("div", a{"class": "offer-dialog"}, nil, kids...)
	onDismiss := func(vdom.Event) any {
		ms.Send(AcceptOffer{
			Token:   offer.Token,
			GrainID: offer.GrainID,
			Action:  "dismiss",
		})
		return nil
	}
	closeBtn := h("button",
		a{
			"type":       "button",
			"class":      "close-button",
			"aria-label": m.L10N.T("offer.dismiss_close"),
		},
		e{"click": &onDismiss},
		t(m.L10N, "offer.dismiss_close"),
	)
	return viewModal(title, content, closeBtn), true
}

// viewShareGrainDialog renders the share dialog: the app's roles and
// permissions, a note, an expiry, and then the finished link. The dialog reads
// the app's ViewInfo from the keyring sync (the server caches it when the
// grain is created, and refreshes it on every web-session boot), so it can
// only offer a picker once the app's permissions are known (M2-01 R1/R2).
func (m Model) viewShareGrainDialog(ms tea.MessageSender[Model]) vdom.VNode {
	id := m.FocusedGrain
	grain := m.Grains[id]
	dialog := m.Share
	onClose := func(vdom.Event) any {
		// Leaving the dialog drops the one-time link from the model; the
		// token is only ever shown here.
		navigate("#/grain/" + string(id))
		return nil
	}
	closeBtn := h("button",
		a{
			"type":       "button",
			"class":      "close-button",
			"aria-label": m.L10N.T("share.close"),
		},
		e{"click": &onClose},
		t(m.L10N, "share.close"),
	)
	var content vdom.VNode
	switch {
	case dialog.Link != "":
		content = viewShareLink(m.L10N, grain, dialog)
	case !grain.ViewInfoKnown:
		// An empty permission list means "unknown" here, not "the app
		// declares none": the grain has never run.
		content = h("div", a{"class": "share-dialog"}, nil,
			h("h2", nil, nil, t(m.L10N, "share.title", grain.Title)),
			h("p", nil, nil,
				t(m.L10N, "share.not_run")),
			h("p", nil, nil,
				t(m.L10N, "share.not_run_help")),
		)
	default:
		content = viewShareForm(m.L10N, ms, id, grain, dialog)
	}
	return viewModal(m.L10N.T("share.title", grain.Title), content, closeBtn)
}

// viewShareForm renders the permission picker. Obsolete permissions are hidden
// but stay in the requested set: permission ids are indexes, so dropping a bit
// would shift every later permission.
func viewShareForm(
	l10n intl.L10N,
	ms tea.MessageSender[Model],
	id types.GrainID,
	grain Grain,
	dialog ShareDialog,
) vdom.VNode {
	kids := []vdom.VNode{
		h("h2", nil, nil, t(l10n, "share.title", grain.Title)),
	}

	if n := len(grain.ViewInfo.Permissions); n == 0 {
		// R7: the app declares no permissions, so there is nothing to pick.
		kids = append(kids, h("p", a{"class": "share-dialog__no-permissions"}, nil,
			t(l10n, "share.no_permissions_full")))
	} else {
		kids = append(kids, viewShareRoleSelect(l10n, ms, grain, dialog))

		var rows []vdom.VNode
		for i, perm := range grain.ViewInfo.Permissions {
			if perm.Obsolete {
				continue
			}
			rows = append(rows, viewSharePermissionRow(l10n, ms, i, perm, dialog))
		}
		kids = append(kids,
			h("ul", a{"class": "share-permissions"}, nil, rows...),
		)
	}

	kids = append(kids, viewSharePeople(l10n, ms, id, grain, dialog))

	// Note: the label says why it exists; the server stores it for the
	// shared-links list (M2-02).
	kids = append(kids,
		h("div", a{"class": "share-note"},
			nil,
			h("label", a{"for": "share-note"}, nil, t(l10n, "share.note")),
			h("input", a{
				"id":          "share-note",
				"name":        "share-note",
				"maxlength":   strconv.Itoa(maxShareNoteLen),
				"placeholder": l10n.T("share.note_placeholder"),
				"value":       dialog.Note,
			}, e{
				"input": events.OnInput(func(v string) {
					ms.Send(EditShareNote{Note: v})
				}),
			}),
		),
	)

	kids = append(kids, viewShareExpirySelect(l10n, ms, dialog))

	buttonAttrs := a{"type": "button", "class": "share-create"}
	if len(grain.ViewInfo.Permissions) > 0 && !anyChecked(dialog.Checked) {
		// The server refuses an empty request when the caller holds any
		// permission; disable instead of letting the click error.
		buttonAttrs["disabled"] = "disabled"
	}
	kids = append(kids,
		h("button", buttonAttrs,
			e{"click": ms.Event(ConfirmShare{ID: id})},
			t(l10n, "share.create_link"),
		),
	)
	return h("div", a{"class": "share-dialog"}, nil, kids...)
}

// viewSharePeople renders the "People" section (M2-04 R8): the grain's named
// grants, a remove button per grant, and an add-by-email/handle field whose
// autocomplete results are clickable. Adding uses the dialog's current
// permission set and note, so the picker above doubles as the grant's role.
func viewSharePeople(
	l10n intl.L10N,
	ms tea.MessageSender[Model],
	id types.GrainID,
	grain Grain,
	dialog ShareDialog,
) vdom.VNode {
	kids := []vdom.VNode{
		h("h3", a{"class": "share-people__heading"}, nil, t(l10n, "share.people")),
	}

	switch {
	case !dialog.GrantsLoaded:
		kids = append(kids, h("p", a{"class": "share-people__loading"}, nil,
			t(l10n, "common.loading")))
	case len(dialog.Grants) == 0:
		kids = append(kids, h("p", a{"class": "share-people__empty"}, nil,
			t(l10n, "share.no_people")))
	default:
		var rows []vdom.VNode
		for _, grant := range dialog.Grants {
			label := grant.DisplayName
			if label == "" {
				label = grant.Handle
			}
			if label == "" {
				label = grant.AccountID
			}
			removeAttrs := a{
				"type":  "button",
				"class": "share-people__remove",
			}
			rows = append(rows, h("li", a{"class": "share-people__row"},
				nil,
				h("span", a{"class": "share-people__name"}, nil,
					builder.T(label)),
				h("span", a{"class": "share-people__perms"}, nil,
					builder.T(describeGrant(l10n, grain, grant.Permissions))),
				h("button", removeAttrs,
					e{"click": ms.Event(RemoveGrant{ID: id, AccountID: grant.AccountID})},
					t(l10n, "common.remove"),
				),
			))
		}
		kids = append(kids, h("ul", a{"class": "share-people__list"}, nil, rows...))
	}

	// Add-by-email/handle. Typing triggers UserSession.findAccounts; each
	// result is a button that sends addGrant with the current permission set.
	kids = append(kids, h("input", a{
		"id":          "share-add-person",
		"name":        "share-add-person",
		"placeholder": l10n.T("share.add_placeholder"),
		"value":       dialog.AddQuery,
	}, e{
		"input": events.OnInput(func(v string) {
			ms.Send(EditGrantQuery{Query: v})
		}),
	}))
	if len(dialog.AddMatches) > 0 {
		var buttons []vdom.VNode
		for _, match := range dialog.AddMatches {
			label := match.DisplayName
			if label == "" {
				label = match.Handle
			}
			if label == "" {
				label = match.Email
			}
			if label == "" {
				label = match.ID
			}
			buttons = append(buttons, h("button", a{
				"type":  "button",
				"class": "share-people__match",
			},
				e{"click": ms.Event(AddGrant{ID: id, AccountID: match.ID})},
				builder.T(label),
			))
		}
		kids = append(kids, h("div", a{"class": "share-people__matches"}, nil, buttons...))
	}
	return h("div", a{"class": "share-people"}, nil, kids...)
}

// describeGrant summarizes a grant's permission set against the app's current
// permission list: "Full access" when every live permission is held, "No
// permissions" when none is, otherwise the titles joined by commas.
func describeGrant(l10n intl.L10N, grain Grain, perms []bool) string {
	n := len(grain.ViewInfo.Permissions)
	if n == 0 {
		// The app declares no permissions: anyone shared gets full access.
		return l10n.T("share.full_access")
	}
	var names []string
	held := false
	all := true
	for i, def := range grain.ViewInfo.Permissions {
		granted := i < len(perms) && perms[i]
		if granted {
			held = true
		}
		if !def.Obsolete && !granted {
			all = false
		}
		if granted && !def.Obsolete {
			label := def.Title
			if label == "" {
				label = def.Name
			}
			if label == "" {
				label = l10n.T("share.permission_index", strconv.Itoa(i+1))
			}
			names = append(names, label)
		}
	}
	if !held {
		return l10n.T("share.no_permissions")
	}
	if all {
		return l10n.T("share.full_access")
	}
	return strings.Join(names, ", ")
}

// viewShareRoleSelect renders the optional role dropdown. "Full access" is
// always offered; a custom set (the user edited a checkbox) shows as its own
// entry so the dropdown never claims the checkboxes match a role they no longer
// match.
func viewShareRoleSelect(
	l10n intl.L10N,
	ms tea.MessageSender[Model],
	grain Grain,
	dialog ShareDialog,
) vdom.VNode {
	var options []vdom.VNode
	options = append(options, shareRoleOption(
		l10n, l10n.T("share.role_full"), ShareRoleFullAccess, dialog.Role,
	))
	if dialog.Role == ShareRoleCustom {
		options = append(options, shareRoleOption(
			l10n, l10n.T("share.role_custom"), ShareRoleCustom, dialog.Role,
		))
	}
	for i, role := range grain.ViewInfo.Roles {
		if role.Obsolete {
			continue
		}
		label := role.VerbPhrase
		if label == "" {
			label = role.Title
		}
		if label == "" {
			label = l10n.T("share.role_index", strconv.Itoa(i+1))
		}
		options = append(options, shareRoleOption(l10n, label, i, dialog.Role))
	}
	onChange := func(e vdom.Event) any {
		role, err := strconv.Atoi(e.Value.Get("target").Get("value").String())
		if err != nil {
			return nil
		}
		ms.Send(EditShareRole{Role: role})
		return nil
	}
	return h("div", a{"class": "share-role"},
		nil,
		h("label", a{"for": "share-role"}, nil, t(l10n, "share.role")),
		h("select", a{"id": "share-role", "name": "share-role"},
			e{"change": &onChange},
			options...,
		),
	)
}

// shareRoleOption renders one <option>. Labels come from the app and are not
// translated here.
func shareRoleOption(l10n intl.L10N, label string, value, selected int) vdom.VNode {
	attrs := a{"value": strconv.Itoa(value)}
	if value == selected {
		attrs["selected"] = ""
	}
	return h("option", attrs, nil, builder.T(label))
}

// viewSharePermissionRow renders one permission checkbox. The label is the
// app's title, with the description as the tooltip.
func viewSharePermissionRow(
	l10n intl.L10N,
	ms tea.MessageSender[Model],
	index int,
	perm GrainPermission,
	dialog ShareDialog,
) vdom.VNode {
	label := perm.Title
	if label == "" {
		label = perm.Name
	}
	if label == "" {
		label = l10n.T("share.permission_index", strconv.Itoa(index+1))
	}
	attrs := a{
		"type":  "checkbox",
		"name":  "share-permission-" + strconv.Itoa(index),
		"value": "on",
	}
	if index < len(dialog.Checked) && dialog.Checked[index] {
		attrs["checked"] = ""
	}
	onChange := func(e vdom.Event) any {
		checked := e.Value.Get("target").Get("checked").Bool()
		ms.Send(EditSharePermission{Index: index, Checked: checked})
		return nil
	}
	labelAttrs := a{"class": "share-permission"}
	if perm.Description != "" {
		labelAttrs["title"] = perm.Description
	}
	return h("li", nil, nil,
		h("label", labelAttrs, nil,
			h("input", attrs, e{"change": &onChange}),
			builder.T(label),
		),
	)
}

// viewShareExpirySelect renders the fixed lifetime menu from M2-01 R4.
func viewShareExpirySelect(l10n intl.L10N, ms tea.MessageSender[Model], dialog ShareDialog) vdom.VNode {
	shareExpiryOptions := []struct {
		Label   vdom.VNode
		Seconds uint32
	}{
		{t(l10n, "share.expiry_never"), 0},
		{t(l10n, "share.expiry_1day"), 24 * 60 * 60},
		{t(l10n, "share.expiry_7days"), 7 * 24 * 60 * 60},
		{t(l10n, "share.expiry_30days"), 30 * 24 * 60 * 60},
	}
	var options []vdom.VNode
	for _, opt := range shareExpiryOptions {
		attrs := a{"value": strconv.FormatUint(uint64(opt.Seconds), 10)}
		if opt.Seconds == dialog.Expiry {
			attrs["selected"] = ""
		}
		options = append(options, h("option", attrs, nil, opt.Label))
	}
	onChange := func(e vdom.Event) any {
		seconds, err := strconv.ParseUint(e.Value.Get("target").Get("value").String(), 10, 32)
		if err != nil {
			return nil
		}
		ms.Send(EditShareExpiry{Seconds: uint32(seconds)})
		return nil
	}
	return h("div", a{"class": "share-expiry"},
		nil,
		h("label", a{"for": "share-expiry"}, nil, t(l10n, "share.link_expires")),
		h("select", a{"id": "share-expiry", "name": "share-expiry"},
			e{"change": &onChange},
			options...,
		),
	)
}

// viewShareLink renders the finished link with a copy button. For security the
// token is only ever displayed here; the shared-links list identifies entries
// by their hash (M2-02).
func viewShareLink(l10n intl.L10N, grain Grain, dialog ShareDialog) vdom.VNode {
	link := dialog.Link
	onCopy := func(vdom.Event) any {
		copyTextToClipboard(link)
		return nil
	}
	kids := []vdom.VNode{
		h("h2", nil, nil, t(l10n, "share.link_created")),
		h("p", nil, nil,
			t(l10n, "share.copy_hint", grain.Title)),
		h("div", a{"class": "share-link"},
			nil,
			h("input", a{
				"type":     "text",
				"readonly": "",
				"class":    "share-link__url",
				"value":    link,
			}, nil),
			h("button", a{"type": "button", "class": "share-link__copy"},
				e{"click": &onCopy},
				t(l10n, "share.copy_link"),
			),
		),
		h("p", a{"class": "share-link__warning"}, nil,
			t(l10n, "share.single_show_warning")),
	}
	if dialog.Note != "" {
		kids = append(kids, h("p", nil, nil, t(l10n, "share.note_value", dialog.Note)))
	}
	return h("div", a{"class": "share-dialog"}, nil, kids...)
}

// viewSharedLinks renders the cross-grain "Shared links" page: one section per
// grain with live links, each row identifying a link by its note, permissions
// and creation date. The token string is not stored, so there is deliberately
// no "copy link" control here (R2/Pitfalls).
func (m Model) viewSharedLinks(ms tea.MessageSender[Model]) vdom.VNode {
	header := h("h2", nil, nil, t(m.L10N, "nav.shared_links"))
	if !m.HasUser() {
		return h("div", a{"class": "shared-links"}, nil,
			header,
			t(m.L10N, "share.visitor_notice"),
		)
	}
	help := []vdom.VNode{
		h("p", a{"class": "shared-links__help"}, nil,
			t(m.L10N, "share.full_only_once")),
		h("p", a{"class": "shared-links__help"}, nil,
			t(m.L10N, "share.revoke_help")),
	}
	if !m.SharingLinksLoaded {
		return h("div", a{"class": "shared-links"}, nil,
			append([]vdom.VNode{header, t(m.L10N, "common.loading")}, help...)...)
	}
	if len(m.SharingLinks) == 0 {
		return h("div", a{"class": "shared-links"}, nil,
			append([]vdom.VNode{header,
				t(m.L10N, "share.no_links"),
			}, help...)...)
	}
	var sections []vdom.VNode
	for _, group := range m.SharingLinks {
		sections = append(sections, m.viewSharingLinkGroup(ms, group))
	}
	return h("div", a{"class": "shared-links"}, nil,
		header, help[0], help[1],
		h("ul", a{"class": "shared-links__list"}, nil, sections...),
	)
}

// viewSharingLinkGroup renders one grain's header and its links. The title
// comes from the server so the page is readable before a keyring sync.
func (m Model) viewSharingLinkGroup(ms tea.MessageSender[Model], group GrainSharingLinks) vdom.VNode {
	grain := m.Grains[group.GrainID]
	title := group.GrainTitle
	if title == "" {
		title = grain.Title
	}
	var rows []vdom.VNode
	for _, token := range group.Tokens {
		rows = append(rows, viewSharingLinkRow(m.L10N, ms, group.GrainID, grain, title, token))
	}
	return h("li", a{"class": "shared-links__grain"}, nil,
		h("h3", nil, nil, builder.T(title)),
		h("ul", a{"class": "shared-links__tokens"}, nil, rows...),
	)
}

// viewSharingLinkRow renders one listed link. It shows the note, the
// permissions it grants, and when it was created; the hash is not rendered.
func viewSharingLinkRow(
	l10n intl.L10N,
	ms tea.MessageSender[Model],
	grainID types.GrainID,
	grain Grain,
	grainTitle string,
	token SharingToken,
) vdom.VNode {
	note := token.Note
	if note == "" {
		note = l10n.T("share.no_note")
	}
	created := l10n.T("common.unknown")
	if !token.Created.IsZero() {
		created = token.Created.Local().Format("2006-01-02")
	}
	onRevoke := func(vdom.Event) any {
		msg := l10n.T("share.revoke_confirm", note, grainTitle)
		if js.Global().Call("confirm", msg).Bool() {
			ms.Send(RevokeSharingToken{ID: grainID, TokenID: token.ID})
		}
		return nil
	}
	return h("li", a{"class": "shared-link"}, nil,
		h("span", a{"class": "shared-link__note"}, nil, builder.T(note)),
		h("span", a{"class": "shared-link__permissions"}, nil,
			builder.T(sharePermissionSummary(l10n, grain, token.Permissions))),
		h("span", a{"class": "shared-link__created"}, nil,
			t(l10n, "share.created_at", created)),
		h("button", a{"type": "button", "class": "shared-link__revoke"},
			e{"click": &onRevoke},
			t(l10n, "common.revoke"),
		),
	)
}

// sharePermissionSummary names the permissions a listed link grants. The
// token's set was sized when it was created, so an index past the app's
// current list is reported as unknown rather than misnamed; when no ViewInfo
// is cached the page can only say how many permissions there are.
func sharePermissionSummary(l10n intl.L10N, grain Grain, perms []bool) string {
	n := 0
	for _, granted := range perms {
		if granted {
			n++
		}
	}
	if n == 0 {
		return l10n.T("share.no_permissions")
	}
	if !grain.ViewInfoKnown {
		return l10n.T("share.permission_count", n)
	}
	var names []string
	for i, granted := range perms {
		if !granted {
			continue
		}
		if i >= len(grain.ViewInfo.Permissions) {
			names = append(names, l10n.T("share.unknown_permission"))
			continue
		}
		perm := grain.ViewInfo.Permissions[i]
		label := perm.Title
		if label == "" {
			label = perm.Name
		}
		if label == "" {
			label = l10n.T("share.permission_index", strconv.Itoa(i+1))
		}
		names = append(names, label)
	}
	return strings.Join(names, ", ")
}

// anyChecked reports whether at least one permission is requested.
func anyChecked(perms []bool) bool {
	for _, ok := range perms {
		if ok {
			return true
		}
	}
	return false
}

// copyTextToClipboard copies text, falling back to the legacy execCommand path
// when the async Clipboard API is unavailable (e.g. a plain-http dev server).
func copyTextToClipboard(text string) {
	nav := js.Global().Get("navigator")
	if js.Global().Get("isSecureContext").Bool() && nav.Get("clipboard").Truthy() {
		nav.Get("clipboard").Call("writeText", text)
		return
	}
	doc := js.Global().Get("document")
	el := doc.Call("createElement", "textarea")
	el.Set("value", text)
	doc.Get("body").Call("appendChild", el)
	el.Call("select")
	doc.Call("execCommand", "copy")
	doc.Get("body").Call("removeChild", el)
}

// viewModal renders a modal dialog; the argument is centered over a semi-transparent
// background covering the parent element. title is the accessible name of the
// dialog (R2); the overlay carries role="dialog" and aria-modal so screen
// readers announce it as a modal.
func viewModal(title string, dialog, closeBtn vdom.VNode) vdom.VNode {
	return h("div", a{
		"class":      "modal-dialog",
		"role":       "dialog",
		"aria-modal": "true",
		"aria-label": title,
	}, nil,
		h("div", a{"class": "modal-dialog__popup", "tabindex": "-1"},
			nil,
			h("div", a{"class": "modal-dialog__content"}, nil, dialog),
			h("div", a{"class": "modal-dialog__close"}, nil, closeBtn),
		),
	)
}

// viewAccountSessions renders the "Active sessions" page: every live login
// with its browser, address and timestamps, plus revoke controls. Session ids
// are only shown as a short prefix, so a screenshot is not a credential.
func (m Model) viewAccountSessions(ms tea.MessageSender[Model]) vdom.VNode {
	header := h("h2", nil, nil, t(m.L10N, "nav.active_sessions"))
	help := h("p", a{"class": "account-sessions__help"}, nil,
		t(m.L10N, "sessions.revoke_help"))
	if !m.AccountSessionsLoaded {
		return h("div", a{"class": "account-sessions"}, nil,
			header, t(m.L10N, "common.loading"))
	}
	if len(m.AccountSessions) == 0 {
		return h("div", a{"class": "account-sessions"}, nil,
			header, t(m.L10N, "sessions.empty"))
	}
	var rows []vdom.VNode
	hasOthers := false
	for _, sess := range m.AccountSessions {
		rows = append(rows, viewAccountSessionRow(m.L10N, ms, sess))
		if !sess.Current {
			hasOthers = true
		}
	}
	nodes := []vdom.VNode{
		header,
		help,
		h("ul", a{"class": "account-sessions__list"}, nil, rows...),
	}
	if hasOthers {
		onRevokeAll := func(vdom.Event) any {
			msg := m.L10N.T("sessions.revoke_all_confirm")
			if js.Global().Call("confirm", msg).Bool() {
				ms.Send(RevokeAllAccountSessions{})
			}
			return nil
		}
		nodes = append(nodes,
			h("button", a{"type": "button", "class": "account-sessions__revoke-all"},
				e{"click": &onRevokeAll},
				t(m.L10N, "sessions.revoke_all"),
			),
		)
	}
	return h("div", a{"class": "account-sessions"}, nil, nodes...)
}

// viewAccountSessionRow renders one listed login. The current session is
// marked and has no revoke button: logging out is the sidebar's job.
func viewAccountSessionRow(l10n intl.L10N, ms tea.MessageSender[Model], sess AccountSession) vdom.VNode {
	browser := sess.UserAgent
	if browser == "" {
		browser = l10n.T("sessions.unknown_browser")
	}
	parts := []vdom.VNode{
		h("span", a{"class": "account-session__browser"}, nil, builder.T(browser)),
		h("span", a{"class": "account-session__id"}, nil,
			t(l10n, "sessions.session_id", sess.IDPrefix)),
	}
	if sess.RemoteAddr != "" {
		parts = append(parts,
			h("span", a{"class": "account-session__address"}, nil, builder.T(sess.RemoteAddr)))
	}
	if !sess.CreatedAt.IsZero() {
		parts = append(parts,
			h("span", a{"class": "account-session__created"}, nil,
				t(l10n, "sessions.signed_in", sess.CreatedAt.Local().Format("2006-01-02 15:04"))))
	}
	if !sess.LastSeenAt.IsZero() {
		parts = append(parts,
			h("span", a{"class": "account-session__seen"}, nil,
				t(l10n, "sessions.last_seen", sess.LastSeenAt.Local().Format("2006-01-02 15:04"))))
	}
	if sess.Current {
		parts = append(parts,
			h("span", a{"class": "account-session__current"}, nil,
				t(l10n, "sessions.this_device")))
		return h("li", a{"class": "account-session account-session--current"}, nil, parts...)
	}
	onRevoke := func(vdom.Event) any {
		msg := l10n.T("sessions.revoke_confirm", sess.IDPrefix)
		if js.Global().Call("confirm", msg).Bool() {
			ms.Send(RevokeAccountSession{ID: sess.ID})
		}
		return nil
	}
	parts = append(parts,
		h("button", a{"type": "button", "class": "account-session__revoke"},
			e{"click": &onRevoke},
			t(l10n, "common.revoke"),
		),
	)
	return h("li", a{"class": "account-session"}, nil, parts...)
}

func (m Model) viewApps(ms tea.MessageSender[Model]) vdom.VNode {
	// Visitors cannot install apps or create grains. Say so instead of
	// offering controls that would fail against a null capability.
	if !m.HasUser() {
		return h("div", a{"class": "visitor-notice"}, nil,
			t(m.L10N, "apps.visitor_notice"),
		)
	}

	var appItems []vdom.VNode
	for _, warning := range m.AppWarnings {
		appItems = append(appItems, h("li",
			a{"class": "error-notice app-warning"},
			nil,
			builder.T(warning),
		))
	}
	for _, app := range m.Apps {
		// App text is the app author's, not ours: do not pass it
		// through the shell's translation catalog (see M7-03).
		title := app.Title
		if app.Unknown || title == "" {
			title = m.L10N.T("apps.unknown")
		}

		// The icon is served from the manifest by the server. A legacy
		// package with no appId still has a package id to ask with.
		icon := h("span", a{"class": "app-icon app-icon--missing"}, nil)
		if app.Key != "" {
			icon = h("img", a{
				"class": "app-icon",
				"src":   "/app-icon/" + app.Key + "/" + appinfo.IconAppGrid,
				"alt":   "",
				// No icon (or a package uninstalled in another tab)
				// is normal; show the placeholder rather than the
				// browser's broken-image glyph.
				"onerror": "this.classList.add('app-icon--missing');this.removeAttribute('src')",
			}, nil)
		}

		heading := []vdom.VNode{
			icon,
			h("h3", a{"class": "app-card__title"}, nil, builder.T(title)),
		}
		if app.MarketingVersion != "" {
			heading = append(heading,
				h("span", a{"class": "app-card__marketing-version"}, nil,
					builder.T(app.MarketingVersion)))
		}
		card := []vdom.VNode{
			h("div", a{"class": "app-card__heading"}, nil, heading...),
		}
		if app.Description != "" {
			card = append(card, h("p", a{"class": "app-card__description"}, nil,
				builder.T(app.Description)))
		}

		versions := make([]string, len(app.Packages))
		for i, installed := range app.Packages {
			versions[i] = strconv.FormatUint(uint64(installed.Version), 10)
		}
		card = append(card, h("div", a{"class": "app-card__versions"}, nil,
			t(m.L10N, "apps.installed_versions", strings.Join(versions, ", "))))

		// One control creates a grain from the newest installed version,
		// using the manifest action selected in the dropdown.
		if len(app.Actions) > 0 {
			selected := m.AppAction[app.Key]
			if selected < 0 || selected >= len(app.Actions) {
				selected = 0
			}
			var options []vdom.VNode
			for _, action := range app.Actions {
				attrs := a{"value": strconv.Itoa(action.Index)}
				if action.Index == selected {
					attrs["selected"] = "selected"
				}
				options = append(options, h("option", attrs, nil,
					builder.T(m.appActionLabel(action))))
			}
			appKey := app.Key
			newestPkgID := types.ID[external.Package](app.Packages[0].ID)
			onActionChange := func(e vdom.Event) any {
				idx, err := strconv.Atoi(e.Value.Get("target").Get("value").String())
				if err != nil {
					return nil
				}
				ms.Send(EditAppAction{Key: appKey, Index: idx})
				return nil
			}
			onCreate := func(e vdom.Event) any {
				ms.Send(SpawnGrain{Index: selected, PkgID: newestPkgID})
				return nil
			}
			card = append(card, h("div", a{"class": "app-card__create"}, nil,
				h("select", a{"class": "app-card__action"},
					e{"change": &onActionChange}, options...),
				h("button", a{"type": "button"},
					e{"click": &onCreate},
					t(m.L10N, "apps.create_grain")),
			))
		}

		// Uninstall stays per installed version: the server refuses while
		// any grain still uses that package, and the reason names the
		// version that is actually in the way.
		for _, installed := range app.Packages {
			pkgID := types.ID[external.Package](installed.ID)
			version := strconv.FormatUint(uint64(installed.Version), 10)
			onUninstall := func(e vdom.Event) any {
				// Naming the app makes the confirmation unambiguous;
				// the count of blocking grains is known only to the
				// server, which reports it inline if refused.
				msg := m.L10N.T(
					"apps.uninstall_confirm",
					title,
				)
				if js.Global().Call("confirm", msg).Bool() {
					ms.Send(UninstallPackage{ID: pkgID})
				}
				return nil
			}
			uninstallLabel := m.L10N.T("apps.uninstall_version", version)
			card = append(card,
				h("button", a{"type": "button", "class": "app-uninstall"},
					e{"click": &onUninstall},
					builder.T(uninstallLabel)))
			if reason, ok := m.PackageErrors[pkgID]; ok {
				card = append(card, h("div",
					a{"class": "error-notice app-uninstall-error"},
					nil,
					builder.T(reason),
				))
			}
		}

		appItems = append(appItems,
			h("li", a{"class": "app-card"}, nil, card...))
	}

	onPkgChange := func(e vdom.Event) any {
		// TODO: give the input an id or class or something, to
		// make this robust if we ever add another file input somewhere:
		file := js.Global().Get("document").
			Call("querySelector", "input[type=file]").Get("files").Index(0)
		name := file.Get("name").String()
		size := file.Get("size").Int()
		reader := streams.ReadableStreamDefaultReader{
			Value: file.Call("stream").Call("getReader"),
		}
		ms.Send(NewAppPkgFile{
			Name:   name,
			Size:   size,
			Reader: reader,
		})
		return nil
	}
	uploadControls := []vdom.VNode{
		h("label",
			a{"for": "package"},
			nil,
			t(m.L10N, "apps.upload")),
		h("input",
			a{"type": "file", "name": "package"},
			e{"change": &onPkgChange},
		),
	}
	// Only admins may install for everyone; the checkbox must be set before
	// choosing the file, because selection starts the install immediately.
	// Gate on the AdminSession capability, not the isAdmin bit (M3-09).
	if m.HasAdmin() {
		globalAttrs := a{"type": "checkbox", "name": "install-global"}
		if m.InstallGlobal {
			globalAttrs["checked"] = ""
		}
		onGlobalChange := func(e vdom.Event) any {
			checked := e.Value.Get("target").Get("checked").Bool()
			ms.Send(EditInstallGlobal{Global: checked})
			return nil
		}
		uploadControls = append(uploadControls,
			h("label",
				a{"for": "install-global"},
				nil,
				t(m.L10N, "apps.install_global")),
			h("input",
				globalAttrs,
				e{"change": &onGlobalChange},
			),
		)
	}
	return h("div", nil, nil,
		append(uploadControls, h("ul", a{"class": "app-list"}, nil, appItems...))...,
	)
}

// appActionLabel names one manifest action in the create dropdown. The
// manifest's title is preferred; nounPhrase ("spreadsheet") reads naturally
// with a "New" prefix when an app only provides that.
func (m Model) appActionLabel(action appinfo.Action) string {
	if action.Title != "" {
		return action.Title
	}
	if action.NounPhrase != "" {
		return m.L10N.T("apps.new_action", action.NounPhrase)
	}
	return m.L10N.T("apps.new_grain")
}

func (lf LoginForm) View(l10n intl.L10N, ms tea.MessageSender[Model]) vdom.VNode {
	submitAttrs := a{"type": "submit"}
	if lf.TokenSent {
		if lf.TokenInput == "" {
			submitAttrs["disabled"] = "disabled"
		}

		return h("div", nil, nil,
			h("label", a{"for": "token"}, nil,
				t(l10n, "login.token"),
			),
			h("input",
				a{"name": "token", "value": lf.TokenInput},
				e{
					"input": events.OnInput(func(value string) {
						ms.Send(EditEmailToken{NewValue: value})
					}),
				}),
			h("button",
				submitAttrs,
				e{"click": ms.Event(SubmitEmailToken{})},
				t(l10n, "login.log_in"),
			),
		)
	} else {
		if !strings.Contains(lf.EmailInput, "@") {
			// TODO: maybe check for a TLD too?
			submitAttrs["disabled"] = "disabled"
		}
		return h("div", nil, nil,
			h("label", a{"for": "address"}, nil,
				t(l10n, "login.email_address"),
			),
			h("input", a{
				"name":        "address",
				"placeholder": l10n.T("login.email_placeholder"),
				"value":       lf.EmailInput,
			}, e{
				"input": events.OnInput(func(value string) {
					ms.Send(EditEmailLogin{NewValue: value})
				}),
			}),
			h("button",
				submitAttrs,
				e{"click": ms.Event(SubmitEmailLogin{})},
				t(l10n, "login.send_token"),
			),
		)
	}
}

func viewLoginForm(l10n intl.L10N, lf LoginForm, ms tea.MessageSender[Model]) vdom.VNode {
	return h("div", nil, nil,
		h("form", a{"action": "/login/dev", "method": "post"}, nil,
			h("label", a{"for": "name"}, nil,
				t(l10n, "login.dev_account"),
			),
			h("input", a{
				"name":        "name",
				"placeholder": l10n.T("login.dev_placeholder"),
			}, nil),
			h("button", a{"type": "submit"}, nil, t(l10n, "common.submit")),
		),
		lf.View(l10n, ms),
	)
}

func viewOpenGrain(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, grain Grain, og OpenGrain, isFocused, canShare bool) vdom.VNode {
	classes := "open-grain-tab"
	if isFocused {
		classes += " open-grain-tab--focused"
	} else {
		classes += " open-grain-tab--unfocused"
	}
	titleRow := h("div", a{"class": "open-grain-tab__title-row"}, nil,
		h("a",
			a{
				"href":  "#/grain/" + string(id),
				"class": "open-grain-tab__title",
			},
			nil,
			builder.T(grain.Title),
		),
		h("button",
			a{
				"type":       "button",
				"class":      "close-button",
				"aria-label": l10n.T("grain.close"),
			},
			e{"click": ms.Event(CloseGrain{ID: id})},
			t(l10n, "grain.close"),
		),
	)
	kids := []vdom.VNode{titleRow}
	if isFocused {
		kids = append(kids, viewOpenGrainMenu(l10n, ms, id, grain, canShare))
		kids = append(kids, viewRenameForm(l10n, ms, id, grain.RenameInput))
		if og.UsageLoaded {
			kids = append(kids, viewGrainUsagePanel(l10n, og))
		}
		if og.DebugLogOpen {
			kids = append(kids, viewDebugLogPanel(l10n, og))
		}
	}
	return h("li", a{"class": classes}, nil, kids...)
}

// viewGrainUsagePanel renders the focused grain's live cgroup v2 usage and
// limits (M6-05a R5). The numbers come from the server's periodic getUsage
// poll; when cgroup v2 is unavailable the panel says so and shows the
// configured limits that would apply.
func viewGrainUsagePanel(l10n intl.L10N, og OpenGrain) vdom.VNode {
	u := og.Usage
	formatBytes := func(n uint64) string {
		const mib = 1024 * 1024
		if n >= mib {
			return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
		}
		return fmt.Sprintf("%d KiB", n/1024)
	}
	unlimited := l10n.T("grain.unlimited")
	memLimit := unlimited
	if u.MemoryMax != 0 {
		memLimit = formatBytes(u.MemoryMax)
	}
	cpuLimit := unlimited
	if u.CPUMaxQuota != 0 && u.CPUMaxPeriod != 0 {
		pct := float64(u.CPUMaxQuota) * 100 / float64(u.CPUMaxPeriod)
		cpuLimit = fmt.Sprintf("%.0f%%", pct)
	}
	pidsLimit := unlimited
	if u.PidsMax != 0 {
		pidsLimit = strconv.FormatUint(u.PidsMax, 10)
	}
	diskLimit := unlimited
	if u.DiskQuotaBytes != 0 {
		diskLimit = formatBytes(u.DiskQuotaBytes)
	}
	diskRow := l10n.T("grain.disk_usage", formatBytes(u.DiskUsedBytes), diskLimit)
	if u.DiskOverQuota {
		if u.DiskQuotaEnforced {
			diskRow += l10n.T("grain.disk_over_hard")
		} else {
			diskRow += l10n.T("grain.disk_over_soft")
		}
	} else if !u.DiskQuotaEnforced {
		diskRow += l10n.T("grain.disk_size_check")
	}
	cpuUsed := fmt.Sprintf("%.1fs", float64(u.CPUUsageUsec)/1e6)
	var rows []vdom.VNode
	if !u.Available {
		rows = append(rows, h("div", a{"class": "grain-usage__unavailable"}, nil,
			builder.T(l10n.T("grain.cgroup_unavailable"))))
	}
	rows = append(rows,
		h("div", a{"class": "grain-usage__row"}, nil,
			builder.T(l10n.T("grain.memory_usage", formatBytes(u.MemoryCurrent), memLimit))),
		h("div", a{"class": "grain-usage__row"}, nil,
			builder.T(l10n.T("grain.cpu_usage", cpuUsed, cpuLimit))),
		h("div", a{"class": "grain-usage__row"}, nil,
			builder.T(l10n.T("grain.pids_usage", strconv.FormatUint(u.PidsCurrent, 10), pidsLimit))),
		h("div", a{"class": "grain-usage__row"}, nil,
			builder.T(diskRow)),
	)
	if u.MemoryPeak != 0 {
		rows = append(rows, h("div", a{"class": "grain-usage__row"}, nil,
			builder.T(l10n.T("grain.memory_peak", formatBytes(u.MemoryPeak)))))
	}
	if u.MemoryAnon != 0 || u.MemoryFile != 0 || u.MemoryKernel != 0 ||
		u.MemorySlab != 0 || u.MemorySock != 0 || u.MemoryShmem != 0 {
		rows = append(rows, h("div", a{"class": "grain-usage__row grain-usage__breakdown"}, nil,
			builder.T(l10n.T("grain.memory_breakdown",
				formatBytes(u.MemoryAnon), formatBytes(u.MemoryFile),
				formatBytes(u.MemoryKernel), formatBytes(u.MemorySlab),
				formatBytes(u.MemorySock), formatBytes(u.MemoryShmem)))))
	}
	if u.MemoryEventsMax > 0 || u.MemoryEventsOOMKill > 0 {
		rows = append(rows, h("div", a{"class": "grain-usage__row grain-usage__limit-hit"}, nil,
			builder.T(l10n.T("grain.memory_limit_hit",
				strconv.FormatUint(u.MemoryEventsMax, 10),
				strconv.FormatUint(u.MemoryEventsOOMKill, 10)))))
	}
	return h("div", a{"class": "grain-usage"}, nil,
		append([]vdom.VNode{h("h3", nil, nil, builder.T(l10n.T("grain.resource_usage")))}, rows...)...,
	)
}

// viewDebugLogPanel renders the tail of the grain's stdout/stderr that the
// server keeps in memory. It is only rendered while the panel is open; the
// shell polls the server every couple of seconds and appends what arrives.
//
// The copy button reads the model, not the DOM, so it copies whole lines even
// when the visible box has scrolled.
func viewDebugLogPanel(l10n intl.L10N, og OpenGrain) vdom.VNode {
	var rows []vdom.VNode
	var copy strings.Builder
	for _, ln := range og.DebugLog {
		line := ln.Text
		if !ln.Time.IsZero() {
			line = ln.Time.Local().Format("15:04:05") + " " + ln.Stream + ": " + line
		} else {
			line = ln.Stream + ": " + line
		}
		copy.WriteString(line)
		copy.WriteString("\n")
		rows = append(rows, h("div",
			a{"class": "debug-log-line debug-log-line--" + ln.Stream},
			nil,
			builder.T(line),
		))
	}
	if len(rows) == 0 {
		rows = []vdom.VNode{h("div", a{"class": "debug-log-line debug-log-line--empty"},
			nil, t(l10n, "grain.no_output"))}
	}
	logText := copy.String()
	onCopy := func(vdom.Event) any {
		if logText == "" {
			return nil
		}
		// The Clipboard API is only available in a secure context; a
		// plain-http dev server simply does nothing.
		nav := js.Global().Get("navigator")
		if !nav.Truthy() || !nav.Get("clipboard").Truthy() {
			return nil
		}
		nav.Get("clipboard").Call("writeText", logText)
		return nil
	}
	// Every render of an open panel scrolls to the newest line. The call is
	// deferred to a timeout so it runs after the DOM is patched.
	scrollDebugLogToBottom()
	return h("div", a{"class": "debug-log-panel"}, nil,
		h("div", a{"class": "debug-log-panel__header"}, nil,
			h("h3", nil, nil, t(l10n, "grain.debug_log")),
			h("button", a{"type": "button", "class": "debug-log-panel__copy"},
				e{"click": &onCopy},
				t(l10n, "common.copy"),
			),
		),
		h("div", a{"class": "debug-log-output"}, nil, rows...),
	)
}

// scrollDebugLogToBottom scrolls the log box after the pending DOM update.
func scrollDebugLogToBottom() {
	var fn js.Func
	fn = js.FuncOf(func(js.Value, []js.Value) any {
		defer fn.Release()
		el := js.Global().Get("document").Call("querySelector", ".debug-log-output")
		if el.Truthy() {
			el.Set("scrollTop", el.Get("scrollHeight"))
		}
		return nil
	})
	js.Global().Call("setTimeout", fn, 0)
}

// viewRenameForm renders the rename box for the focused grain. The title is
// validated by the server; the client only avoids an obviously empty submit.
func viewRenameForm(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, value string) vdom.VNode {
	buttonAttrs := a{"type": "button"}
	if strings.TrimSpace(value) == "" {
		buttonAttrs["disabled"] = "disabled"
	}
	return h("div", a{"class": "rename-grain-form"}, nil,
		h("input", a{
			"name":        "title",
			"placeholder": l10n.T("grain.rename_placeholder"),
			"value":       value,
		}, e{
			"input": events.OnInput(func(v string) {
				ms.Send(EditGrainTitle{ID: id, NewValue: v})
			}),
		}),
		h("button", buttonAttrs,
			e{"click": ms.Event(RenameGrain{ID: id, Title: value})},
			t(l10n, "grain.rename"),
		),
	)
}

// viewRestoreBackupForm renders the "restore from backup" control on the
// grains page. The endpoint takes a raw application/zip body, which a form
// post cannot produce, so the change handler hands the File to a message whose
// command posts it with fetch(); on success the grain list is resynced.
func viewRestoreBackupForm(l10n intl.L10N, ms tea.MessageSender[Model]) vdom.VNode {
	onRestoreChange := func(vdom.Event) any {
		// TODO: give the input an id or class instead of relying on the name,
		// as the app upload form does with input[type=file].
		input := js.Global().Get("document").Call("querySelector", "input[name=grain-backup]")
		files := input.Get("files")
		if files.Length() == 0 {
			return nil
		}
		ms.Send(RestoreBackupFile{File: files.Index(0)})
		// Clear the input so selecting the same file again re-fires change.
		input.Set("value", "")
		return nil
	}
	return h("div", a{"class": "restore-backup-form"}, nil,
		h("label", a{"for": "grain-backup"}, nil,
			t(l10n, "grains.restore_placeholder")),
		h("input", a{
			"type":   "file",
			"name":   "grain-backup",
			"accept": ".zip,application/zip",
		}, e{"change": &onRestoreChange}),
	)
}

// sidebarNavLinks is the top-level navigation. The account-only pages need
// the user role, so a guest identity (M2-05) does not get links that would
// only show an error; the server re-checks the role on every endpoint.
func (m Model) sidebarNavLinks() []vdom.VNode {
	links := []vdom.VNode{
		h("a", a{"href": "#/apps"}, nil,
			t(m.L10N, "nav.apps"),
		),
		h("a", a{"href": "#/market"}, nil,
			t(m.L10N, "nav.market"),
		),
		h("a", a{"href": "#/grains"}, nil,
			t(m.L10N, "nav.grains"),
		),
		h("a", a{"href": "#/trash"}, nil,
			t(m.L10N, "nav.trash_count", strconv.Itoa(len(m.TrashedGrains))),
		),
	}
	if m.IsAnonymous() {
		return links
	}
	links = append(links,
		// M4-06a: the activity bell. It is a nav link rather than an icon
		// because the shell ships no icon set; the visible label carries the
		// unread count, so a screen reader reads the same number the badge
		// shows.
		h("a", a{"href": "#/activity", "class": "activity-bell"}, nil,
			t(m.L10N, "nav.activity_count", strconv.Itoa(m.UnreadActivity)),
		),
		h("a", a{"href": "#/sharing"}, nil,
			t(m.L10N, "nav.shared_links"),
		),
		h("a", a{"href": "#/published"}, nil,
			t(m.L10N, "nav.published_sites"),
		),
		h("a", a{"href": "#/api-tokens"}, nil,
			t(m.L10N, "nav.api_tokens"),
		),
		h("a", a{"href": "#/account/sessions"}, nil,
			t(m.L10N, "nav.active_sessions"),
		),
		h("a", a{"href": "#/account/profile"}, nil,
			t(m.L10N, "nav.account_profile"),
		),
	)
	// The admin panel is server-rendered plain HTML (it must work without
	// the shell bundle), so this is an ordinary link to /admin. Gate it on
	// the AdminSession capability; the server re-checks the role (M3-09).
	if m.HasAdmin() {
		links = append(links,
			h("a", a{"href": "/admin"}, nil,
				t(m.L10N, "nav.administration"),
			),
		)
	}
	return links
}

// viewDemoBanner renders the demo-mode banner (M5-07): the configured text
// plus the reset cadence. Either part may be empty.
func viewDemoBanner(l10n intl.L10N, text, interval string) vdom.VNode {
	var kids []vdom.VNode
	if text != "" {
		kids = append(kids, h("strong", nil, nil, builder.T(text)))
	}
	if interval != "" {
		kids = append(kids, h("div", nil, nil,
			builder.T(l10n.T("demo.reset_banner", interval)),
		))
	}
	return h("div", a{"class": "demo-banner", "role": "status"}, nil, kids...)
}

// viewGuestBanner explains a share-link visitor's identity: it lives only in
// this browser, and the account-only pages are hidden rather than broken.
// There is no generic login page yet (M3-05), so the banner links nowhere; an
// invite or a provider URL still works.
func viewGuestBanner(l10n intl.L10N) vdom.VNode {
	return h("div", a{"class": "guest-banner", "role": "status"}, nil,
		builder.T(l10n.T("guest.banner")),
	)
}

func viewNavLinks(links ...vdom.VNode) vdom.VNode {
	for i := range links {
		links[i] = h("li", nil, nil, links[i])
	}
	return h("nav", nil, nil, h("ul", a{"class": "nav-links"}, nil, links...))
}

func viewOpenGrainMenu(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, grain Grain, canShare bool) vdom.VNode {
	var items []vdom.VNode
	if canShare {
		// A guest or a visitor-role account cannot mint links (M2-05 R6),
		// so the control would only produce an error. The server enforces
		// the rule regardless.
		items = append(items, viewOpenGrainMenuItem(
			t(l10n, "grain.share_access"),
			"share",
			"#/share-grain/"+string(id),
		))
	}
	items = append(items,
		viewOpenGrainMenuItem(
			t(l10n, "grain.settings"),
			"settings",
			"#/grain-settings/"+string(id),
		),
	)
	items = append(items,
		viewDownloadBackupItem(l10n, id),
		viewRestartGrainMenuItem(l10n, ms, id, grain.Title),
		viewDebugLogMenuItem(l10n, ms, id),
		viewTrashGrainMenuItem(l10n, ms, id, grain.Title),
	)
	if grain.UpdateAvailable {
		// The update control sits first: it is the one action that changes
		// which app version runs.
		items = append([]vdom.VNode{viewUpdateGrainMenuItem(l10n, ms, id, grain)}, items...)
	}
	return viewNavLinks(items...)
}

// viewUpdateGrainMenuItem renders the "Update app" control on the grain page.
// When the newer version cannot upgrade from the current one, it explains why
// instead of offering a button that would fail.
func viewUpdateGrainMenuItem(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, grain Grain) vdom.VNode {
	if !grain.UpdateUpgradable {
		return h("span",
			a{"class": "open-grain-menu-item update-unavailable"},
			nil,
			t(l10n, "grain.update_unavailable",
				strconv.FormatUint(uint64(grain.AppVersion), 10),
				strconv.FormatUint(uint64(grain.UpdateAppVersion), 10)),
		)
	}
	onUpdate := func(vdom.Event) any {
		msg := l10n.T(
			"grain.update_confirm",
			grain.Title,
			strconv.FormatUint(uint64(grain.AppVersion), 10),
			strconv.FormatUint(uint64(grain.UpdateAppVersion), 10),
		)
		if js.Global().Call("confirm", msg).Bool() {
			ms.Send(UpdateGrainApp{ID: id})
		}
		return nil
	}
	return h("button",
		a{"class": "open-grain-menu-item open-grain-menu-update-item"},
		e{"click": &onUpdate},
		t(l10n, "grain.update_to",
			strconv.FormatUint(uint64(grain.UpdateAppVersion), 10)),
	)
}

// viewDebugLogMenuItem renders the debug log toggle. The panel itself is
// rendered by viewDebugLogPanel when OpenGrain.DebugLogOpen is set.
func viewDebugLogMenuItem(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID) vdom.VNode {
	return h("button",
		a{"class": "open-grain-menu-item open-grain-menu-debug-log-item"},
		e{"click": ms.Event(ToggleDebugLog{ID: id})},
		t(l10n, "grain.debug_log"),
	)
}

// viewRestartGrainMenuItem renders the "Restart app" control. It asks for
// confirmation in the browser, because an app that keeps state in memory
// loses it; the grain's data on disk is untouched.
func viewRestartGrainMenuItem(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, title string) vdom.VNode {
	onRestart := func(vdom.Event) any {
		msg := l10n.T(
			"grain.restart_confirm",
			title,
		)
		if js.Global().Call("confirm", msg).Bool() {
			ms.Send(RestartGrain{ID: id})
		}
		return nil
	}
	return h("button",
		a{"class": "open-grain-menu-item open-grain-menu-restart-item"},
		e{"click": &onRestart},
		t(l10n, "grain.restart"),
	)
}

// viewDownloadBackupItem renders a plain link to the backup endpoint. The
// browser handles the download; the URL is on the root origin (this page),
// not the grain's ui- subdomain. The title spells out the side effect: the
// server stops the grain so it can copy a consistent snapshot.
func viewDownloadBackupItem(l10n intl.L10N, id types.GrainID) vdom.VNode {
	return h("a", a{
		"href":  "/grain/" + string(id) + "/backup",
		"class": "open-grain-menu-item open-grain-menu-download-item",
		"title": l10n.T("grain.download_title"),
	}, nil, t(l10n, "grain.download_backup"))
}

// viewTrashGrainMenuItem renders the destructive "Trash" control. It asks for
// confirmation in the browser before sending the message; trashing is
// reversible, so a second in-app dialog would be overkill.
func viewTrashGrainMenuItem(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, title string) vdom.VNode {
	onTrash := func(vdom.Event) any {
		msg := l10n.T("grain.trash_confirm", title)
		if js.Global().Call("confirm", msg).Bool() {
			ms.Send(TrashGrain{ID: id})
		}
		return nil
	}
	return h("button",
		a{"class": "open-grain-menu-item open-grain-menu-trash-item"},
		e{"click": &onTrash},
		t(l10n, "common.trash"),
	)
}

// viewTrash renders the trash list: every trashed grain with a restore
// control. Trashed grains are not links, so they cannot be opened.
func (m Model) viewTrash(ms tea.MessageSender[Model]) vdom.VNode {
	if len(m.TrashedGrains) == 0 {
		return h("div", a{"class": "trash-grain-list"}, nil,
			h("h2", nil, nil, t(m.L10N, "common.trash")),
			t(m.L10N, "grains.trash_empty"),
		)
	}
	kvs := maps.Items(m.TrashedGrains)
	slices.SortOn(kvs, func(kv maps.KV[types.GrainID, Grain]) string {
		return kv.Value.Title
	})
	var rows []vdom.VNode
	for _, kv := range kvs {
		rows = append(rows, viewTrashedGrain(m.L10N, ms, kv.Key, kv.Value))
	}
	return h("div", a{"class": "trash-grain-list"}, nil,
		h("h2", nil, nil, t(m.L10N, "common.trash")),
		h("p", nil, nil,
			t(m.L10N, "grains.trash_help"),
		),
		h("ul", a{"class": "nav-links"}, nil, rows...),
	)
}

func viewTrashedGrain(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, grain Grain) vdom.VNode {
	onRestore := func(vdom.Event) any {
		ms.Send(RestoreGrain{ID: id})
		return nil
	}
	// Permanent deletion is irreversible, so it always asks for confirmation,
	// naming the grain and saying the data cannot be recovered.
	onDelete := func(vdom.Event) any {
		msg := l10n.T(
			"grain.delete_forever_confirm",
			grain.Title,
		)
		if js.Global().Call("confirm", msg).Bool() {
			ms.Send(DeletePermanently{ID: id})
		}
		return nil
	}
	return h("li", a{"class": "trashed-grain"}, nil,
		h("span", a{"class": "trashed-grain__title"}, nil, builder.T(grain.Title)),
		h("button", a{"type": "button"},
			e{"click": &onRestore},
			t(l10n, "common.restore"),
		),
		h("button", a{"type": "button", "class": "trashed-grain__delete"},
			e{"click": &onDelete},
			t(l10n, "grain.delete_forever"),
		),
	)
}

func viewOpenGrainMenuItem(label vdom.VNode, name, href string) vdom.VNode {
	return h("a",
		a{
			"href":  href,
			"class": "open-grain-menu-item open-grain-menu-" + name + "-item",
		}, nil,
		label,
	)
}

// viewGrain renders one entry in the grain list. An available app update gets
// a badge: either a button (when the new version can upgrade) or a short
// explanation (when it cannot). The confirmation mirrors the grain page's
// control, because updating restarts the app.
func viewGrain(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, grain Grain) vdom.VNode {
	kids := []vdom.VNode{
		h("a", a{"href": "#/grain/" + string(id)}, nil,
			builder.T(grain.Title),
		),
	}
	if grain.UpdateAvailable {
		kids = append(kids, viewGrainUpdateBadge(l10n, ms, id, grain))
	}
	return h("span", a{"class": "grain-list-item"}, nil, kids...)
}

func viewGrainUpdateBadge(l10n intl.L10N, ms tea.MessageSender[Model], id types.GrainID, grain Grain) vdom.VNode {
	if !grain.UpdateUpgradable {
		return h("span",
			a{"class": "grain-update-badge grain-update-badge--unavailable"},
			nil,
			builder.T(l10n.T("grain.update_unavailable",
				grain.AppVersion, grain.UpdateAppVersion)),
		)
	}
	onUpdate := func(vdom.Event) any {
		msg := l10n.T(
			"grain.update_confirm",
			grain.Title,
			grain.AppVersion,
			grain.UpdateAppVersion,
		)
		if js.Global().Call("confirm", msg).Bool() {
			ms.Send(UpdateGrainApp{ID: id})
		}
		return nil
	}
	return h("button",
		a{"class": "grain-update-badge grain-update-badge--available"},
		e{"click": &onUpdate},
		builder.T(l10n.T("grain.update_to", grain.UpdateAppVersion)),
	)
}

// HasGrain returns whether or not the focus should display the current grain's iframe.
func (f Focus) HasGrain() bool {
	switch f {
	case FocusOpenGrain, FocusShareGrain:
		return true
	default:
		return false
	}
}

func viewGrainIframe(m Model, id types.GrainID) vdom.VNode {
	grain := m.Grains[id]
	grainUrl := m.ServerAddr.Subdomain("ui-" + grain.Subdomain)
	qvs := grainUrl.Query()
	qvs.Set("sandstorm-sid", grain.SessionToken)
	// The path an activity item links to (M4-06a); empty means the root. It
	// is always a local path, so the init handler's redirect check accepts it.
	path := m.OpenGrains[id].Path
	if path == "" {
		path = "/"
	} else {
		path = "/" + strings.TrimLeft(path, "/")
	}
	qvs.Set("path", path)
	qvs.Set("sandstorm-tab", tabID())
	if reload := m.OpenGrains[id].ReloadCount; reload > 0 {
		// After a restart the old iframe is dead. A changed URL makes the
		// browser load the fresh container; the init handler ignores
		// unknown query parameters.
		qvs.Set("sandstorm-reload", strconv.Itoa(reload))
	}
	grainUrl.Path = "/_sandstorm-init"
	grainUrl.RawQuery = qvs.Encode()
	class := "grain-iframe"
	if !m.CurrentFocus.HasGrain() || m.FocusedGrain != id {
		class += " grain-iframe--inactive"
	}
	// R3: name the grain in the iframe title for screen readers.
	titleName := grain.Title
	if titleName == "" {
		titleName = string(id)
	}
	return h("iframe", a{
		"src":   grainUrl.String(),
		"class": class,
		"title": m.L10N.T("grain.iframe_title", titleName),
	}, nil)
}

// viewOngoingNotifications renders the strip of live ongoing notifications
// (M4-06b R5): the app's caption, the grain it belongs to, and a dismiss
// button. ok is false when there is nothing to show, so an ordinary page has
// no empty strip. Nothing autofocuses: the grain iframe owns the focus.
func (m Model) viewOngoingNotifications(ms tea.MessageSender[Model]) (vdom.VNode, bool) {
	if len(m.OngoingNotifications) == 0 {
		return dummyNode, false
	}
	items := make([]vdom.VNode, 0, len(m.OngoingNotifications))
	for _, n := range m.OngoingNotifications {
		n := n
		onDismiss := func(vdom.Event) any {
			ms.Send(DismissNotification{ID: n.ID})
			return nil
		}
		label := n.Caption
		if label == "" {
			label = m.L10N.T("grain.ongoing")
		}
		items = append(items,
			h("li", a{"class": "ongoing-notification"}, nil,
				h("a", a{"href": "#/grain/" + string(n.GrainID)}, nil,
					builder.T(n.GrainTitle),
				),
				builder.T(m.L10N.T("grain.ongoing_label", label)),
				h("button", a{
					"type":  "button",
					"class": "ongoing-notification__dismiss",
				}, e{"click": &onDismiss},
					t(m.L10N, "common.dismiss"),
				),
			),
		)
	}
	return h("div", a{"class": "ongoing-notifications", "role": "status"}, nil,
		h("ul", a{"class": "ongoing-notifications__list"}, nil, items...),
	), true
}

// viewActivity renders the activity feed (M4-06a), grouped by grain in the
// order the server returned (newest event first, so the group with the newest
// event leads). Each item links into the grain at the event's path; opening it
// marks the event read, and the server's reply updates the badge.
func (m Model) viewActivity(ms tea.MessageSender[Model]) vdom.VNode {
	header := h("h2", nil, nil, t(m.L10N, "activity.title"))
	if !m.ActivityLoaded {
		return h("div", nil, nil, header, t(m.L10N, "common.loading"))
	}
	if len(m.ActivityFeed) == 0 {
		return h("div", nil, nil, header, t(m.L10N, "activity.empty"))
	}

	// Group without sorting: the feed arrives newest first, so the first
	// appearance of a grain fixes its position.
	type group struct {
		id    types.GrainID
		title string
		rows  []ActivityEntry
	}
	var groups []group
	index := make(map[types.GrainID]int, len(m.ActivityFeed))
	for _, entry := range m.ActivityFeed {
		i, ok := index[entry.GrainID]
		if !ok {
			i = len(groups)
			index[entry.GrainID] = i
			groups = append(groups, group{id: entry.GrainID, title: entry.GrainTitle})
		}
		groups[i].rows = append(groups[i].rows, entry)
	}

	sections := make([]vdom.VNode, 0, len(groups))
	for _, g := range groups {
		rows := make([]vdom.VNode, 0, len(g.rows))
		for _, entry := range g.rows {
			rows = append(rows, viewActivityItem(m.L10N, ms, entry))
		}
		sections = append(sections,
			h("section", a{"class": "activity-grain"}, nil,
				h("h3", nil, nil, builder.T(g.title)),
				h("ul", a{"class": "activity-list"}, nil, rows...),
			),
		)
	}
	return h("div", nil, nil, header,
		h("div", a{"class": "activity-feed"}, nil, sections...),
	)
}

func viewActivityItem(l10n intl.L10N, ms tea.MessageSender[Model], entry ActivityEntry) vdom.VNode {
	link := "#/grain/" + string(entry.GrainID)
	if entry.Path != "" {
		link += "/" + strings.TrimLeft(entry.Path, "/")
	}
	onClick := func(vdom.Event) any {
		// Marking read is idempotent server-side; skipping it for an already
		// read item keeps a re-open from writing a second time.
		if !entry.Read {
			ms.Send(MarkActivityRead{ID: entry.ID})
		}
		navigate(link)
		return nil
	}
	class := "activity-item"
	if !entry.Read {
		class += " activity-item--unread"
	}
	when := entry.Created.Format("2006-01-02 15:04")
	return h("li", a{"class": class}, nil,
		h("a", a{"href": link}, e{"click": &onClick},
			builder.T(entry.Title),
			h("span", a{"class": "activity-time"}, nil, builder.T(when)),
		),
	)
}

// viewGrainSettings renders the grain settings page (M8-02): the capabilities
// the app offers and the capabilities the grain has saved, with a revoke
// control per saved row. Only the owner or an admin is offered the page (the
// menu item is not gated in the shell, and the server refuses non-owners).
func (m Model) viewGrainSettings(ms tea.MessageSender[Model]) vdom.VNode {
	state := m.GrainSettings
	id := state.GrainID
	if id == "" {
		id = m.FocusedGrain
	}
	grain := m.Grains[id]
	title := grain.Title
	if title == "" {
		title = string(id)
	}
	nodes := []vdom.VNode{
		h("h2", nil, nil, t(m.L10N, "grain.settings_title", title)),
	}
	if state.Error != "" {
		nodes = append(nodes, h("p",
			a{"class": "grain-settings__error", "role": "alert"},
			nil, builder.T(state.Error)))
	}
	if !state.Loaded {
		nodes = append(nodes, t(m.L10N, "common.loading"))
		return h("div", a{"class": "grain-settings"}, nil, nodes...)
	}
	if state.LoadFailed {
		return h("div", a{"class": "grain-settings"}, nil, nodes...)
	}
	nodes = append(nodes,
		viewOfferedCapabilities(m.L10N, state.Offered),
		viewSavedCapabilities(m.L10N, ms, id, state.Saved),
	)
	return h("div", a{"class": "grain-settings"}, nil, nodes...)
}

// viewOfferedCapabilities renders the offered-capability section: one
// descriptor per table body, one row per tag, with quality on the first row.
func viewOfferedCapabilities(l10n intl.L10N, offered []GrainOfferedCapability) vdom.VNode {
	header := h("h3", nil, nil, t(l10n, "capabilities.offered"))
	if len(offered) == 0 {
		return h("section", a{"class": "grain-settings__section"}, nil,
			header,
			h("p", a{"class": "grain-settings__empty"}, nil,
				t(l10n, "capabilities.offered_empty")),
		)
	}
	var rows []vdom.VNode
	for _, offer := range offered {
		if len(offer.Tags) == 0 {
			rows = append(rows, h("tr", nil, nil,
				h("td", a{"colspan": "2"}, nil, t(l10n, "capabilities.untagged")),
				h("td", nil, nil, builder.T(offer.Quality)),
			))
			continue
		}
		for j, tag := range offer.Tags {
			var nameKids []vdom.VNode
			if tag.InterfaceName != "" {
				nameKids = append(nameKids, h("div", nil, nil, builder.T(tag.InterfaceName)))
			} else {
				nameKids = append(nameKids, h("div", nil, nil,
					t(l10n, "capabilities.unknown_interface")))
			}
			nameKids = append(nameKids,
				h("small", nil, nil, h("code", nil, nil, builder.T(tag.ID))))
			var details []vdom.VNode
			if tag.CanonicalURL != "" {
				details = append(details, h("div", nil, nil,
					t(l10n, "capabilities.canonical_url", tag.CanonicalURL)))
			}
			if tag.Authentication != "" {
				details = append(details, h("div", nil, nil,
					t(l10n, "capabilities.authentication", tag.Authentication)))
			}
			if tag.OAuthRequired {
				if len(tag.OAuthScopes) == 0 {
					details = append(details, h("div", nil, nil,
						t(l10n, "capabilities.oauth_no_scopes")))
				} else {
					details = append(details, h("div", nil, nil,
						t(l10n, "capabilities.oauth_scopes", strings.Join(tag.OAuthScopes, ", "))))
				}
			}
			if tag.Unreadable {
				details = append(details, h("div", nil, nil,
					t(l10n, "capabilities.unreadable")))
			}
			if len(details) == 0 {
				details = append(details, h("div", nil, nil,
					t(l10n, "capabilities.no_details")))
			}
			cells := []vdom.VNode{
				h("td", nil, nil, nameKids...),
				h("td", nil, nil, details...),
			}
			if j == 0 {
				cells = append(cells, h("td",
					a{"rowspan": strconv.Itoa(len(offer.Tags))},
					nil, builder.T(offer.Quality)))
			}
			rows = append(rows, h("tr", nil, nil, cells...))
		}
	}
	table := h("table", a{"class": "capabilities-table"}, nil,
		h("thead", nil, nil, h("tr", nil, nil,
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.tags")),
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.details")),
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.quality")),
		)),
		h("tbody", nil, nil, rows...),
	)
	return h("section", a{"class": "grain-settings__section"}, nil,
		header,
		h("div", a{"class": "grain-settings__table-scroll"}, nil, table),
	)
}

// viewSavedCapabilities renders the saved-capability section: label, kind,
// source, creation date and a Revoke button per row. The row's hash prefix is
// carried in the confirmation request; no token is ever present.
func viewSavedCapabilities(
	l10n intl.L10N,
	ms tea.MessageSender[Model],
	id types.GrainID,
	saved []GrainSavedCapability,
) vdom.VNode {
	header := h("h3", nil, nil, t(l10n, "capabilities.saved"))
	if len(saved) == 0 {
		return h("section", a{"class": "grain-settings__section"}, nil,
			header,
			h("p", a{"class": "grain-settings__empty"}, nil,
				t(l10n, "capabilities.saved_empty")),
		)
	}
	var rows []vdom.VNode
	for _, cap := range saved {
		label := cap.Label
		if label == "" {
			label = l10n.T("capabilities.unlabeled")
		}
		source := cap.ProviderGrainID
		if source == "" {
			source = l10n.T("capabilities.no_value")
		}
		when := l10n.T("capabilities.no_value")
		if !cap.Created.IsZero() {
			when = cap.Created.Format("2006-01-02")
		}
		prefix := append([]byte(nil), cap.TokenHashPrefix...)
		rawLabel := cap.Label
		onRevoke := func(vdom.Event) any {
			ms.Send(RequestRevokeCapability{ID: id, Prefix: prefix, Label: rawLabel})
			return nil
		}
		rows = append(rows, h("tr", nil, nil,
			h("td", nil, nil, builder.T(label)),
			h("td", nil, nil, builder.T(capabilityKindText(l10n, cap.Kind))),
			h("td", nil, nil, builder.T(source)),
			h("td", nil, nil, builder.T(when)),
			h("td", nil, nil,
				h("button",
					a{
						"type":       "button",
						"class":      "capabilities-revoke-button",
						"aria-label": l10n.T("capabilities.revoke_aria", label),
					},
					e{"click": &onRevoke},
					t(l10n, "capabilities.revoke"),
				),
			),
		))
	}
	table := h("table", a{"class": "capabilities-table"}, nil,
		h("thead", nil, nil, h("tr", nil, nil,
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.label")),
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.type")),
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.source")),
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.saved_at")),
			h("th", a{"scope": "col"}, nil, t(l10n, "capabilities.actions")),
		)),
		h("tbody", nil, nil, rows...),
	)
	return h("section", a{"class": "grain-settings__section"}, nil,
		header,
		h("div", a{"class": "grain-settings__table-scroll"}, nil, table),
	)
}

// capabilityKindText translates the server's kind string for display.
func capabilityKindText(l10n intl.L10N, kind string) string {
	switch kind {
	case "grainObject":
		return l10n.T("capabilities.kind_grain_object")
	case "grainView":
		return l10n.T("capabilities.kind_grain_view")
	default:
		return l10n.T("capabilities.kind_unknown")
	}
}

// viewRevokeCapabilityDialog renders the in-shell confirmation modal for
// revoking a saved capability. It is a viewModal, so it gets the shared focus
// trap and Escape handling.
func (m Model) viewRevokeCapabilityDialog(ms tea.MessageSender[Model]) (vdom.VNode, bool) {
	confirm := m.GrainSettings.Confirm
	if confirm == nil {
		return dummyNode, false
	}
	label := confirm.Label
	if label == "" {
		label = m.L10N.T("capabilities.unlabeled")
	}
	onCancel := func(vdom.Event) any {
		ms.Send(CancelRevokeCapability{})
		return nil
	}
	onConfirm := func(vdom.Event) any {
		ms.Send(ConfirmRevokeCapability{ID: m.GrainSettings.GrainID})
		return nil
	}
	content := h("div", a{"class": "capabilities-revoke-dialog"}, nil,
		h("p", nil, nil, t(m.L10N, "capabilities.revoke_confirm", label)),
		h("p", a{"class": "capabilities-revoke-dialog__note"}, nil,
			t(m.L10N, "capabilities.revoke_confirm_note")),
		h("div", a{"class": "capabilities-revoke-dialog__actions"}, nil,
			h("button",
				a{"type": "button", "class": "capabilities-revoke-cancel"},
				e{"click": &onCancel},
				t(m.L10N, "common.cancel"),
			),
			h("button",
				a{"type": "button", "class": "capabilities-revoke-confirm"},
				e{"click": &onConfirm},
				t(m.L10N, "capabilities.revoke"),
			),
		),
	)
	closeBtn := h("button",
		a{
			"type":       "button",
			"class":      "close-button",
			"aria-label": m.L10N.T("common.cancel"),
		},
		e{"click": &onCancel},
		t(m.L10N, "common.cancel"),
	)
	return viewModal(m.L10N.T("capabilities.revoke_title"), content, closeBtn), true
}
