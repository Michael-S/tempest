package browsermain

// This file contains shell view builders for view_account.go.
// It was split out of view.go; builders are unchanged.

import (
	"strconv"
	"strings"
	"syscall/js"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/events"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/types"
)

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
	}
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
