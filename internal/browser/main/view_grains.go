package browsermain

// This file contains shell view builders for view_grains.go.
// It was split out of view.go; builders are unchanged.

import (
	"fmt"
	"strconv"
	"strings"
	"syscall/js"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/events"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/maps"
	"zenhack.net/go/util/slices"
)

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
	var logText strings.Builder
	for _, ln := range og.DebugLog {
		line := ln.Text
		if !ln.Time.IsZero() {
			line = ln.Time.Local().Format("15:04:05") + " " + ln.Stream + ": " + line
		} else {
			line = ln.Stream + ": " + line
		}
		logText.WriteString(line)
		logText.WriteString("\n")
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
	logTextStr := logText.String()
	onCopy := func(vdom.Event) any {
		if logTextStr == "" {
			return nil
		}
		// The Clipboard API is only available in a secure context; a
		// plain-http dev server simply does nothing.
		nav := js.Global().Get("navigator")
		if !nav.Truthy() || !nav.Get("clipboard").Truthy() {
			return nil
		}
		nav.Get("clipboard").Call("writeText", logTextStr)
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
