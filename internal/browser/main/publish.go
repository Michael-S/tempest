package browsermain

import (
	"context"
	"encoding/json"
	"errors"
	"syscall/js"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
)

// PublishedSite is one site row from GET /account/published-sites (M6-02).
type PublishedSite struct {
	PublicID     string
	GrainID      string
	GrainTitle   string
	URL          string
	Published    bool
	AllowScripts bool
}

// PublishedGrain is an owned grain shown on the publishing page, whether or
// not it has a site row yet.
type PublishedGrain struct {
	ID    string
	Title string
}

type publishedSitesPayload struct {
	Sites  []publishedSitePayload  `json:"sites"`
	Grains []publishedGrainPayload `json:"grains"`
}

type publishedSitePayload struct {
	PublicID     string `json:"publicId"`
	GrainID      string `json:"grainId"`
	GrainTitle   string `json:"grainTitle"`
	URL          string `json:"url"`
	Published    bool   `json:"published"`
	AllowScripts bool   `json:"allowScripts"`
}

type publishedGrainPayload struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// LoadPublishedSites fetches GET /account/published-sites when the page opens
// or after a publish/unpublish.
type LoadPublishedSites struct{}

// PublishedSitesResult fills the page.
type PublishedSitesResult struct {
	Sites  []PublishedSite
	Grains []PublishedGrain
}

// TogglePublishScripts flips the per-grain "Allow scripts" checkbox.
type TogglePublishScripts struct {
	GrainID string
}

// PublishSite posts POST /account/published-sites/publish for one grain.
type PublishSite struct {
	GrainID      string
	AllowScripts bool
}

// UnpublishSite posts POST /account/published-sites/{publicId}/unpublish.
type UnpublishSite struct {
	PublicID string
}

func (msg LoadPublishedSites) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint(l10n, "GET", "/account/published-sites", "", js.Undefined(),
			func(body []byte) {
				var payload publishedSitesPayload
				if err := json.Unmarshal(body, &payload); err != nil {
					sendMsg(NewError{Err: errors.New(l10n.T("errors.published_read"))})
					return
				}
				sites := make([]PublishedSite, len(payload.Sites))
				for i, p := range payload.Sites {
					sites[i] = PublishedSite{
						PublicID:     p.PublicID,
						GrainID:      p.GrainID,
						GrainTitle:   p.GrainTitle,
						URL:          p.URL,
						Published:    p.Published,
						AllowScripts: p.AllowScripts,
					}
				}
				grains := make([]PublishedGrain, len(payload.Grains))
				for i, p := range payload.Grains {
					grains[i] = PublishedGrain{ID: p.ID, Title: p.Title}
				}
				sendMsg(PublishedSitesResult{Sites: sites, Grains: grains})
			},
			func(reason string) {
				sendMsg(NewError{Err: errors.New(reason)})
			})
	}
}

func (msg PublishedSitesResult) Update(m *Model) Cmd {
	m.PublishedSites = msg.Sites
	m.PublishedOwnedGrains = msg.Grains
	m.PublishedSitesLoaded = true
	return nil
}

func (msg TogglePublishScripts) Update(m *Model) Cmd {
	if m.PublishedAllowScripts == nil {
		m.PublishedAllowScripts = make(map[string]bool)
	}
	m.PublishedAllowScripts[msg.GrainID] = !m.PublishedAllowScripts[msg.GrainID]
	return nil
}

func (msg PublishSite) Update(m *Model) Cmd {
	l10n := m.L10N
	body, err := json.Marshal(map[string]any{
		"grainId":      msg.GrainID,
		"allowScripts": msg.AllowScripts,
	})
	if err != nil {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.published_publish"))})
		}
	}
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint(l10n, "POST", "/account/published-sites/publish", "application/json",
			js.ValueOf(string(body)),
			func([]byte) {
				sendMsg(LoadPublishedSites{})
			},
			func(reason string) {
				sendMsg(NewError{Err: errors.New(reason)})
			})
	}
}

func (msg UnpublishSite) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		path := "/account/published-sites/" + msg.PublicID + "/unpublish"
		fetchJSONEndpoint(l10n, "POST", path, "", js.Undefined(),
			func([]byte) {
				sendMsg(LoadPublishedSites{})
			},
			func(reason string) {
				sendMsg(NewError{Err: errors.New(reason)})
			})
	}
}

// viewPublishedSites renders the Published sites page (M6-02): one row per
// owned grain, with the public URL when it has an id, a Publish/Unpublish
// control, and the explicit warning that a published site is world-readable.
func (m Model) viewPublishedSites(ms tea.MessageSender[Model]) vdom.VNode {
	header := h("h2", nil, nil, t(m.L10N, "nav.published_sites"))
	if !m.HasUser() {
		return h("div", a{"class": "published-sites"}, nil,
			header,
			t(m.L10N, "publish.visitor_notice"),
		)
	}
	warning := h("p", a{"class": "published-sites__warning"}, nil,
		t(m.L10N, "publish.warning"))
	if !m.PublishedSitesLoaded {
		return h("div", a{"class": "published-sites"}, nil,
			header, warning, t(m.L10N, "common.loading"))
	}
	if len(m.PublishedOwnedGrains) == 0 {
		return h("div", a{"class": "published-sites"}, nil,
			header, warning, t(m.L10N, "publish.no_grains"))
	}

	sitesByGrain := make(map[string]PublishedSite, len(m.PublishedSites))
	for _, site := range m.PublishedSites {
		sitesByGrain[site.GrainID] = site
	}
	var rows []vdom.VNode
	for _, grain := range m.PublishedOwnedGrains {
		site, hasSite := sitesByGrain[grain.ID]
		rows = append(rows, m.viewPublishedGrainRow(ms, grain, site, hasSite))
	}
	return h("div", a{"class": "published-sites"}, nil,
		header, warning,
		h("ul", a{"class": "published-sites__list"}, nil, rows...),
	)
}

func (m Model) viewPublishedGrainRow(
	ms tea.MessageSender[Model],
	grain PublishedGrain,
	site PublishedSite,
	hasSite bool,
) vdom.VNode {
	title := grain.Title
	if title == "" {
		title = grain.ID
	}
	kids := []vdom.VNode{h("h3", nil, nil, builder.T(title))}
	if hasSite {
		kids = append(kids, h("p", a{"class": "published-sites__url"}, nil,
			h("a", a{"href": site.URL, "rel": "noopener noreferrer"}, nil,
				builder.T(site.URL))))
		if site.Published {
			onUnpublish := func(vdom.Event) any {
				ms.Send(UnpublishSite{PublicID: site.PublicID})
				return nil
			}
			status := m.L10N.T("publish.published")
			if site.AllowScripts {
				status = m.L10N.T("publish.published_scripts")
			}
			kids = append(kids,
				h("p", a{"class": "published-sites__status"}, nil, builder.T(status)),
				h("button", a{"type": "button", "class": "published-sites__unpublish"},
					e{"click": &onUnpublish},
					t(m.L10N, "publish.unpublish")),
			)
			return h("li", a{"class": "published-sites__grain"}, nil, kids...)
		}
	}
	// Not published (or no site row yet): offer Publish, with the per-grain
	// allow-scripts choice.
	grainID := grain.ID
	attrs := a{"type": "checkbox", "class": "published-sites__allow-scripts"}
	if m.PublishedAllowScripts[grainID] {
		attrs["checked"] = ""
	}
	onToggle := func(vdom.Event) any {
		ms.Send(TogglePublishScripts{GrainID: grainID})
		return nil
	}
	allowScripts := m.PublishedAllowScripts[grainID]
	onPublish := func(vdom.Event) any {
		ms.Send(PublishSite{GrainID: grainID, AllowScripts: allowScripts})
		return nil
	}
	kids = append(kids,
		h("p", a{"class": "published-sites__status"}, nil, builder.T(m.L10N.T("publish.not_published"))),
		h("label", nil, nil,
			h("input", attrs, e{"change": &onToggle}),
			t(m.L10N, "publish.allow_scripts")),
		h("button", a{"type": "button", "class": "published-sites__publish"},
			e{"click": &onPublish},
			t(m.L10N, "publish.publish")),
	)
	return h("li", a{"class": "published-sites__grain"}, nil, kids...)
}
