package browsermain

// This file contains shell view builders for view_dialogs.go.
// It was split out of view.go; builders are unchanged.

import (
	"strconv"
	"strings"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/events"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
)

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
