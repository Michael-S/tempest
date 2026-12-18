package browsermain

// This file contains shell view builders for view_apps.go.
// It was split out of view.go; builders are unchanged.

import (
	"strconv"
	"strings"
	"syscall/js"

	"zenhack.net/go/jsapi/streams"
	"zenhack.net/go/tea"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/types"
)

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
		var versionLabel vdom.VNode
		if len(app.Packages) == 1 {
			versionLabel = t(m.L10N, "apps.installed_version", strings.Join(versions, ", "))
		} else {
			versionLabel = t(m.L10N, "apps.installed_versions", strings.Join(versions, ", "))
		}
		card = append(card, h("div", a{"class": "app-card__versions"}, nil, versionLabel))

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
