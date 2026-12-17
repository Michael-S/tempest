package browsermain

// This file contains shell view builders for view.go.
// It was split out of view.go; builders are unchanged.

import (
	"strconv"
	"syscall/js"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/internal/browser/intl"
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
