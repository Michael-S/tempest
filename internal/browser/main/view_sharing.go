package browsermain

// This file contains shell view builders for view_sharing.go.
// It was split out of view.go; builders are unchanged.

import (
	"strconv"
	"strings"
	"syscall/js"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/types"
)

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
