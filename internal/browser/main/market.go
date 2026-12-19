package browsermain

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"syscall/js"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/events"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/internal/browser/intl"
)

// MarketState is the shell's Market page state (M6-01b). The server's
// normalised index is the only source of app entries; the browser never
// fetches the index host or package URLs directly.
type MarketState struct {
	Apps     []MarketEntry
	Loaded   bool
	Error    string
	Query    string
	Category string
	// Installing tracks every appId with an install/update in flight. Several
	// installs may run at once, so this is a set, not a single slot.
	Installing map[string]bool
}

// MarketEntry mirrors one entry of GET /account/apps/index (M6-01a's
// market.Listing wire shape). It is a plain-Go copy so it outlives the fetch
// callback.
type MarketEntry struct {
	AppID            string   `json:"appId"`
	Name             string   `json:"name"`
	Tagline          string   `json:"tagline"`
	Description      string   `json:"description"`
	Categories       []string `json:"categories"`
	IconURL          string   `json:"iconUrl"`
	LatestVersion    string   `json:"latestVersion"`
	InstalledVersion string   `json:"installedVersion"`
	PackageURL       string   `json:"packageUrl"`
	PackageID        string   `json:"packageId"`
	LatestAppVersion *uint32  `json:"latestAppVersion"`
	UpToDate         bool     `json:"upToDate"`
}

// LoadMarket fetches GET /account/apps/index (R4) when the Market page opens.
type LoadMarket struct{}

// RefreshMarket posts to M6-01a's manual refresh endpoint (R5).
type RefreshMarket struct{}

// MarketLoaded replaces the list and clears any error banner.
type MarketLoaded struct {
	Apps []MarketEntry
}

// MarketFailed shows an error banner without discarding a cached list (R5).
type MarketFailed struct {
	Reason string
}

// EditMarketQuery updates the search box's local filter text.
type EditMarketQuery struct {
	Value string
}

// EditMarketCategory selects a category filter; empty means all categories.
type EditMarketCategory struct {
	Category string
}

// MarketInstall asks /account/apps/install-url to fetch and install the entry's
// package (R1/R2). Global is the admin checkbox's state; the server re-checks.
// Force bypasses the server's same-package guard (the explicit Reinstall
// action in M11-02b).
type MarketInstall struct {
	AppID  string
	URL    string
	Global bool
	Force  bool
}

// MarketInstallDone clears the in-flight marker and either reloads the list
// and installed packages or shows the server's reason.
type MarketInstallDone struct {
	AppID string
	Err   string
}

func (msg LoadMarket) Update(m *Model) Cmd {
	return marketFetchCommand(m.L10N, "GET", "/account/apps/index")
}

func (msg RefreshMarket) Update(m *Model) Cmd {
	return marketFetchCommand(m.L10N, "POST", "/account/apps/index/refresh")
}

// marketFetchCommand gets a market endpoint through the root host's JSON
// surface and turns the reply into MarketLoaded / MarketFailed.
func marketFetchCommand(l10n intl.L10N, method, path string) Cmd {
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint(l10n, method, path, "", js.Undefined(),
			func(body []byte) {
				var payload struct {
					Apps []MarketEntry `json:"apps"`
				}
				if err := json.Unmarshal(body, &payload); err != nil {
					sendMsg(MarketFailed{Reason: l10n.T("errors.market_index_read")})
					return
				}
				if payload.Apps == nil {
					payload.Apps = []MarketEntry{}
				}
				sendMsg(MarketLoaded{Apps: payload.Apps})
			},
			func(reason string) {
				sendMsg(MarketFailed{Reason: reason})
			})
	}
}

func (msg MarketLoaded) Update(m *Model) Cmd {
	m.Market.Apps = msg.Apps
	m.Market.Loaded = true
	m.Market.Error = ""
	return nil
}

func (msg MarketFailed) Update(m *Model) Cmd {
	m.Market.Error = msg.Reason
	return nil
}

func (msg EditMarketQuery) Update(m *Model) Cmd {
	m.Market.Query = msg.Value
	return nil
}

func (msg EditMarketCategory) Update(m *Model) Cmd {
	m.Market.Category = msg.Category
	return nil
}

func (msg MarketInstall) Update(m *Model) Cmd {
	if msg.URL == "" {
		m.Market.Error = m.L10N.T("errors.market_no_url")
		return nil
	}
	if m.Market.Installing == nil {
		m.Market.Installing = make(map[string]bool)
	}
	if m.Market.Installing[msg.AppID] {
		return nil
	}
	m.Market.Installing[msg.AppID] = true
	m.Market.Error = ""
	global := msg.Global && m.IsAdmin()
	body, err := json.Marshal(marketInstallPayload(msg.AppID, msg.URL, global, msg.Force))
	if err != nil {
		delete(m.Market.Installing, msg.AppID)
		m.Market.Error = m.L10N.T("errors.market_install")
		return nil
	}
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint(l10n, "POST", "/account/apps/install-url", "application/json",
			js.ValueOf(string(body)),
			func([]byte) {
				sendMsg(MarketInstallDone{AppID: msg.AppID})
			},
			func(reason string) {
				sendMsg(MarketInstallDone{AppID: msg.AppID, Err: reason})
			})
	}
}

// marketInstallPayload builds the JSON body for POST /account/apps/install-url.
// It is a pure helper so the pure-Go shell tests can assert the wire fields
// without a browser.
func marketInstallPayload(appID, pkgURL string, global, force bool) map[string]any {
	return map[string]any{
		"url":    pkgURL,
		"global": global,
		"appId":  appID,
		"force":  force,
	}
}

func (msg MarketInstallDone) Update(m *Model) Cmd {
	delete(m.Market.Installing, msg.AppID)
	if msg.Err != "" {
		m.Market.Error = msg.Err
		return nil
	}
	m.Market.Error = ""
	return func(ctx context.Context, sendMsg func(Msg)) {
		// Refresh both views a successful install changes: the Apps page's
		// package list and the Market's installedVersion markers.
		sendMsg(ReloadPackages{})
		sendMsg(LoadMarket{})
	}
}

// marketCategories returns the distinct, trimmed categories of apps, sorted.
func marketCategories(apps []MarketEntry) []string {
	seen := make(map[string]bool)
	var out []string
	for _, app := range apps {
		for _, raw := range app.Categories {
			c := strings.TrimSpace(raw)
			if c == "" || seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

// filterMarketEntries applies the search and category controls client-side;
// the server's list is already verified and normalised.
func filterMarketEntries(apps []MarketEntry, query, category string) []MarketEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	category = strings.TrimSpace(category)
	var out []MarketEntry
	for _, app := range apps {
		if category != "" {
			found := false
			for _, c := range app.Categories {
				if strings.EqualFold(strings.TrimSpace(c), category) {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if q != "" {
			haystack := strings.ToLower(strings.Join([]string{
				app.Name, app.Tagline, app.Description,
				strings.Join(app.Categories, " "), app.AppID,
			}, " "))
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		out = append(out, app)
	}
	return out
}

func (m Model) viewMarket(ms tea.MessageSender[Model]) vdom.VNode {
	// Visitors cannot install apps; say so instead of offering controls that
	// would fail against a null capability.
	if !m.HasUser() {
		return h("div", a{"class": "visitor-notice"}, nil,
			t(m.L10N, "market.visitor_notice"),
		)
	}

	state := m.Market
	nodes := []vdom.VNode{
		h("h2", nil, nil, t(m.L10N, "nav.market")),
	}

	onRefresh := func(vdom.Event) any {
		ms.Send(RefreshMarket{})
		return nil
	}
	nodes = append(nodes,
		h("div", a{"class": "market-actions"}, nil,
			h("button", a{"type": "button", "class": "market-refresh"},
				e{"click": &onRefresh},
				t(m.L10N, "market.refresh"),
			),
		),
	)

	if m.IsOffline() {
		nodes = append(nodes, h("p", a{"class": "offline-notice market-offline"}, nil,
			t(m.L10N, "market.offline_notice")))
	}
	if state.Error != "" {
		nodes = append(nodes, h("div", a{"class": "error-notice market-error"}, nil,
			builder.T(state.Error)))
	}

	controls := []vdom.VNode{
		h("label", a{"for": "market-search"}, nil, t(m.L10N, "market.search")),
		h("input", a{
			"type":        "search",
			"id":          "market-search",
			"class":       "market-search",
			"name":        "market-search",
			"value":       state.Query,
			"placeholder": m.L10N.T("market.search_placeholder"),
		}, e{
			"input": events.OnInput(func(value string) {
				ms.Send(EditMarketQuery{Value: value})
			}),
		}),
	}
	categories := marketCategories(state.Apps)
	if len(categories) > 0 {
		options := []vdom.VNode{
			h("option", a{"value": ""}, nil, t(m.L10N, "market.all_categories")),
		}
		for _, category := range categories {
			attrs := a{"value": category}
			if category == state.Category {
				attrs["selected"] = "selected"
			}
			options = append(options, h("option", attrs, nil, builder.T(category)))
		}
		onCategoryChange := func(ev vdom.Event) any {
			ms.Send(EditMarketCategory{
				Category: ev.Value.Get("target").Get("value").String(),
			})
			return nil
		}
		controls = append(controls,
			h("label", a{"for": "market-category"}, nil, t(m.L10N, "market.category")),
			h("select", a{
				"id":    "market-category",
				"class": "market-category",
				"name":  "market-category",
			}, e{"change": &onCategoryChange}, options...),
		)
	}
	// Only admins may install for everyone; the server re-checks the role.
	// Offline mode hides this URL-install control altogether (R6).
	if m.HasAdmin() && !m.IsOffline() {
		globalAttrs := a{"type": "checkbox", "name": "market-install-global"}
		if m.InstallGlobal {
			globalAttrs["checked"] = ""
		}
		onGlobalChange := func(ev vdom.Event) any {
			ms.Send(EditInstallGlobal{
				Global: ev.Value.Get("target").Get("checked").Bool(),
			})
			return nil
		}
		controls = append(controls,
			h("label", a{"for": "market-install-global"}, nil, t(m.L10N, "apps.install_global")),
			h("input", globalAttrs, e{"change": &onGlobalChange}),
		)
	}
	nodes = append(nodes, h("div", a{"class": "market-controls"}, nil, controls...))

	if !state.Loaded {
		if state.Error == "" {
			nodes = append(nodes, t(m.L10N, "common.loading"))
		}
		return h("div", a{"class": "market"}, nil, nodes...)
	}

	entries := filterMarketEntries(state.Apps, state.Query, state.Category)
	if len(entries) == 0 {
		nodes = append(nodes, h("p", a{"class": "market-empty"}, nil,
			t(m.L10N, "market.no_match")))
		return h("div", a{"class": "market"}, nil, nodes...)
	}
	var cards []vdom.VNode
	for _, entry := range entries {
		cards = append(cards, m.viewMarketEntry(ms, entry))
	}
	nodes = append(nodes, h("ul", a{"class": "app-list market-list"}, nil, cards...))
	return h("div", a{"class": "market"}, nil, nodes...)
}

func (m Model) viewMarketEntry(ms tea.MessageSender[Model], entry MarketEntry) vdom.VNode {
	title := entry.Name
	if title == "" {
		title = entry.AppID
	}

	heading := []vdom.VNode{h("span", a{"class": "app-icon app-icon--missing"}, nil)}
	if entry.IconURL != "" {
		heading[0] = h("img", a{
			"class":   "app-icon",
			"src":     entry.IconURL,
			"alt":     "",
			"onerror": "this.classList.add('app-icon--missing');this.removeAttribute('src')",
		}, nil)
	}
	heading = append(heading,
		h("h3", a{"class": "app-card__title"}, nil, builder.T(title)))
	if entry.LatestVersion != "" {
		heading = append(heading,
			h("span", a{"class": "app-card__marketing-version"}, nil,
				builder.T(entry.LatestVersion)))
	}

	card := []vdom.VNode{
		h("div", a{"class": "app-card__heading"}, nil, heading...),
	}
	if entry.Tagline != "" {
		card = append(card, h("p", a{"class": "app-card__tagline"}, nil,
			builder.T(entry.Tagline)))
	}
	if entry.Description != "" {
		card = append(card, h("p", a{"class": "app-card__description"}, nil,
			builder.T(entry.Description)))
	}
	if len(entry.Categories) > 0 {
		card = append(card, h("div", a{"class": "app-card__categories"}, nil,
			builder.T(strings.Join(entry.Categories, ", "))))
	}
	if entry.InstalledVersion != "" {
		card = append(card, h("div", a{"class": "app-card__installed"}, nil,
			t(m.L10N, "market.installed_version", entry.InstalledVersion)))
	}

	// Offline mode leaves uploaded .spk files as the only install path (R6),
	// so no URL-install control is rendered at all.
	if !m.IsOffline() && entry.PackageURL != "" {
		action := m.viewMarketInstallButton(ms, entry)
		card = append(card, h("div", a{"class": "app-card__actions"}, nil, action))
	}
	return h("li", a{"class": "app-card market-card"}, nil, card...)
}

// marketInstallAction decides what the Market card's action renders for an
// entry: the Installing... state wins while a request is in flight, then an
// up-to-date entry shows a disabled status instead of an Update button, and
// otherwise installed entries offer Update and missing ones Install.
type marketAction int

const (
	marketActionInstalling marketAction = iota
	marketActionUpToDate
	marketActionUpdate
	marketActionInstall
)

func marketInstallAction(entry MarketEntry, installing bool) marketAction {
	if installing {
		return marketActionInstalling
	}
	if entry.UpToDate {
		return marketActionUpToDate
	}
	if entry.InstalledVersion != "" {
		return marketActionUpdate
	}
	return marketActionInstall
}

func (m Model) viewMarketInstallButton(ms tea.MessageSender[Model], entry MarketEntry) vdom.VNode {
	switch marketInstallAction(entry, m.Market.Installing[entry.AppID]) {
	case marketActionInstalling:
		return h("button", a{
			"type":     "button",
			"class":    "market-install",
			"disabled": "disabled",
		}, nil, t(m.L10N, "market.installing"))
	case marketActionUpToDate:
		// The server marked this entry current from the index metadata or
		// the installed package ID. Offer an explicit Reinstall (force)
		// beside the status; a normal Update stays hidden.
		appID := entry.AppID
		pkgURL := entry.PackageURL
		global := m.InstallGlobal && m.IsAdmin()
		onReinstall := func(vdom.Event) any {
			ms.Send(MarketInstall{AppID: appID, URL: pkgURL, Global: global, Force: true})
			return nil
		}
		return h("span", a{"class": "market-up-to-date-actions"}, nil,
			h("span", a{"class": "market-up-to-date"}, nil, t(m.L10N, "market.up_to_date")),
			h("button", a{"type": "button", "class": "market-install market-reinstall"},
				e{"click": &onReinstall},
				t(m.L10N, "market.reinstall")),
		)
	}
	appID := entry.AppID
	pkgURL := entry.PackageURL
	global := m.InstallGlobal && m.IsAdmin()
	onInstall := func(vdom.Event) any {
		ms.Send(MarketInstall{AppID: appID, URL: pkgURL, Global: global})
		return nil
	}
	label := t(m.L10N, "market.install")
	if marketInstallAction(entry, false) == marketActionUpdate {
		label = t(m.L10N, "market.update")
	}
	return h("button", a{"type": "button", "class": "market-install"},
		e{"click": &onInstall},
		label,
	)
}
