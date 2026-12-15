package browsermain

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"syscall/js"
	"time"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/events"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
	"zenhack.net/go/tempest/internal/common/types"
)

// APIToken is one row from GET /account/api-tokens (M6-03a). The plaintext
// token is never part of this shape: the server returns it once, in the
// create response, and stores only the hash.
type APIToken struct {
	ID          string
	HashPrefix  string
	Label       string
	GrainID     string
	GrainTitle  string
	AccountWide bool
	Delivery    string
	Permissions []bool
	CreatedAt   string
	ExpiresAt   string
	LastUsedAt  string
}

type apiTokensPayload struct {
	Tokens []apiTokenPayload `json:"tokens"`
}

type apiTokenPayload struct {
	ID          string  `json:"id"`
	HashPrefix  string  `json:"hashPrefix"`
	Label       string  `json:"label"`
	GrainID     string  `json:"grainId"`
	GrainTitle  string  `json:"grainTitle"`
	AccountWide bool    `json:"accountWide"`
	Delivery    string  `json:"delivery"`
	Permissions []bool  `json:"permissions"`
	CreatedAt   string  `json:"createdAt"`
	ExpiresAt   *string `json:"expiresAt"`
	LastUsedAt  *string `json:"lastUsedAt"`
}

func apiTokenFromPayload(p apiTokenPayload) APIToken {
	tok := APIToken{
		ID:          p.ID,
		HashPrefix:  p.HashPrefix,
		Label:       p.Label,
		GrainID:     p.GrainID,
		GrainTitle:  p.GrainTitle,
		AccountWide: p.AccountWide,
		Delivery:    p.Delivery,
		Permissions: p.Permissions,
		CreatedAt:   p.CreatedAt,
	}
	if p.ExpiresAt != nil {
		tok.ExpiresAt = *p.ExpiresAt
	}
	if p.LastUsedAt != nil {
		tok.LastUsedAt = *p.LastUsedAt
	}
	return tok
}

// LoadAPITokens fetches GET /account/api-tokens when the page opens or
// after a create/revoke.
type LoadAPITokens struct{}

// APITokensResult fills the list.
type APITokensResult struct {
	Tokens []APIToken
}

// EditAPITokenLabel records the create form's label.
type EditAPITokenLabel struct{ Value string }

// EditAPITokenGrain selects the grain the token is scoped to; "" means
// account-wide. Selecting a grain initialises the permission checkboxes from
// its cached ViewInfo (all checked).
type EditAPITokenGrain struct{ GrainID string }

// EditAPITokenExpiry records the expiry input (days; blank or 0 = never).
type EditAPITokenExpiry struct{ Value string }

// EditAPITokenDelivery records the token's single delivery form: "host" or
// "bearer".
type EditAPITokenDelivery struct{ Value string }

// ToggleAPITokenPermission flips one permission checkbox for the selected
// grain. Index is a position in the app's ViewInfo.permissions.
type ToggleAPITokenPermission struct{ Index int }

// CreateAPIToken posts the form to POST /account/api-tokens.
type CreateAPIToken struct{}

// APITokenCreated records the one-time plaintext token and reloads the list.
type APITokenCreated struct{ Token string }

// APITokenFailed shows the server's validation message inline.
type APITokenFailed struct{ Reason string }

// DismissAPIToken clears the show-once token after the user copied it.
type DismissAPIToken struct{}

// RevokeAPIToken posts POST /account/api-tokens/{id}/revoke.
type RevokeAPIToken struct{ ID string }

func (msg LoadAPITokens) Update(m *Model) Cmd {
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint("GET", "/account/api-tokens", "", js.Undefined(),
			func(body []byte) {
				var payload apiTokensPayload
				if err := json.Unmarshal(body, &payload); err != nil {
					sendMsg(NewError{Err: errors.New("could not read API tokens")})
					return
				}
				tokens := make([]APIToken, len(payload.Tokens))
				for i, p := range payload.Tokens {
					tokens[i] = apiTokenFromPayload(p)
				}
				sendMsg(APITokensResult{Tokens: tokens})
			},
			func(reason string) {
				sendMsg(NewError{Err: errors.New(reason)})
			})
	}
}

func (msg APITokensResult) Update(m *Model) Cmd {
	m.APITokens = msg.Tokens
	m.APITokensLoaded = true
	return nil
}

func (msg EditAPITokenLabel) Update(m *Model) Cmd {
	m.APITokenLabel = msg.Value
	m.APITokenError = ""
	return nil
}

func (msg EditAPITokenGrain) Update(m *Model) Cmd {
	m.APITokenGrainID = msg.GrainID
	m.APITokenError = ""
	m.APITokenPermissions = nil
	if msg.GrainID != "" {
		grain, ok := m.Grains[types.GrainID(msg.GrainID)]
		if ok && grain.ViewInfoKnown {
			perms := make([]bool, len(grain.ViewInfo.Permissions))
			for i := range perms {
				perms[i] = true
			}
			m.APITokenPermissions = perms
		}
	}
	return nil
}

func (msg EditAPITokenExpiry) Update(m *Model) Cmd {
	m.APITokenExpiryDays = msg.Value
	m.APITokenError = ""
	return nil
}

func (msg EditAPITokenDelivery) Update(m *Model) Cmd {
	m.APITokenDelivery = msg.Value
	m.APITokenError = ""
	return nil
}

func (msg ToggleAPITokenPermission) Update(m *Model) Cmd {
	if msg.Index >= 0 && msg.Index < len(m.APITokenPermissions) {
		m.APITokenPermissions[msg.Index] = !m.APITokenPermissions[msg.Index]
	}
	m.APITokenError = ""
	return nil
}

func (msg CreateAPIToken) Update(m *Model) Cmd {
	body := map[string]any{
		"label": strings.TrimSpace(m.APITokenLabel),
	}
	if m.APITokenGrainID != "" {
		body["grainId"] = m.APITokenGrainID
		body["permissions"] = m.APITokenPermissions
	}
	delivery := m.APITokenDelivery
	if delivery == "" {
		delivery = "host"
	}
	body["delivery"] = delivery
	if daysText := strings.TrimSpace(m.APITokenExpiryDays); daysText != "" {
		days, err := strconv.Atoi(daysText)
		if err != nil || days < 0 {
			m.APITokenError = "Expiry must be a whole number of days (0 or blank means never)."
			return nil
		}
		if days > 0 {
			body["expiresInDays"] = days
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		m.APITokenError = "could not create this API token"
		return nil
	}
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint("POST", "/account/api-tokens", "application/json",
			js.ValueOf(string(raw)),
			func(resp []byte) {
				var payload struct {
					Token string `json:"token"`
				}
				if err := json.Unmarshal(resp, &payload); err != nil || payload.Token == "" {
					sendMsg(APITokenFailed{Reason: "could not read the new API token"})
					return
				}
				sendMsg(APITokenCreated{Token: payload.Token})
			},
			func(reason string) {
				sendMsg(APITokenFailed{Reason: reason})
			})
	}
}

func (msg APITokenCreated) Update(m *Model) Cmd {
	m.APITokenShown = msg.Token
	m.APITokenLabel = ""
	m.APITokenExpiryDays = ""
	m.APITokenError = ""
	return LoadAPITokens{}.Update(m)
}

func (msg APITokenFailed) Update(m *Model) Cmd {
	m.APITokenError = msg.Reason
	m.APITokenShown = ""
	return nil
}

func (msg DismissAPIToken) Update(m *Model) Cmd {
	m.APITokenShown = ""
	return nil
}

func (msg RevokeAPIToken) Update(m *Model) Cmd {
	return func(ctx context.Context, sendMsg func(Msg)) {
		path := "/account/api-tokens/" + msg.ID + "/revoke"
		fetchJSONEndpoint("POST", path, "", js.Undefined(),
			func([]byte) {
				sendMsg(LoadAPITokens{})
			},
			func(reason string) {
				sendMsg(NewError{Err: errors.New(reason)})
			})
	}
}

// apiTokenDisplayTime renders an RFC3339 timestamp from the server compactly,
// falling back to the raw value if it cannot be parsed.
func apiTokenDisplayTime(s string) string {
	if s == "" {
		return "never"
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format("2006-01-02 15:04 UTC")
	}
	return s
}

// viewAPITokens renders the API tokens page (M6-03a): the show-once token
// box after a create, the create form (label, grain or account-wide, expiry,
// delivery, permissions), and the caller's live tokens with a revoke control.
// The plaintext token is never rendered from the list.
func (m Model) viewAPITokens(ms tea.MessageSender[Model]) vdom.VNode {
	header := h("h2", nil, nil, t(m.L10N, "API tokens"))
	if !m.HasUser() {
		return h("div", a{"class": "api-tokens"}, nil,
			header,
			t(m.L10N, "Your account is a visitor; ask an admin to grant the user role before creating API tokens."),
		)
	}
	nodes := []vdom.VNode{
		header,
		h("p", a{"class": "api-tokens__help"}, nil,
			t(m.L10N, "API tokens let an external program reach one grain (or your whole account) over HTTP. The token is shown once; Tempest stores only its hash. A host-shaped token appears in DNS queries and TLS SNI, so prefer Authorization: Bearer over TLS for sensitive deployments."),
		),
	}
	if m.APITokenError != "" {
		nodes = append(nodes,
			h("div", a{"class": "error-notice api-tokens__error"}, nil,
				builder.T(m.APITokenError)))
	}
	if m.APITokenShown != "" {
		onDismiss := func(vdom.Event) any {
			ms.Send(DismissAPIToken{})
			return nil
		}
		nodes = append(nodes,
			h("div", a{"class": "api-tokens__shown"}, nil,
				h("p", nil, nil, t(m.L10N, "Copy this token now; it will not be shown again.")),
				h("code", a{"class": "api-tokens__token"}, nil, builder.T(m.APITokenShown)),
				h("button", a{"type": "button", "class": "api-tokens__dismiss"},
					e{"click": &onDismiss},
					t(m.L10N, "I have copied it")),
			),
		)
	}
	nodes = append(nodes, m.apiTokenCreateForm(ms))

	if !m.APITokensLoaded {
		nodes = append(nodes, t(m.L10N, "Loading..."))
	} else if len(m.APITokens) == 0 {
		nodes = append(nodes, h("p", a{"class": "api-tokens__empty"}, nil,
			t(m.L10N, "No API tokens yet.")))
	} else {
		var rows []vdom.VNode
		for _, tok := range m.APITokens {
			rows = append(rows, m.viewAPITokenRow(ms, tok))
		}
		nodes = append(nodes,
			h("ul", a{"class": "api-tokens__list"}, nil, rows...))
	}
	return h("div", a{"class": "api-tokens"}, nil, nodes...)
}

// apiTokenCreateForm renders the create controls. The permission checkboxes
// come from the selected grain's cached ViewInfo; a grain whose ViewInfo is
// not known yet is shown with a note, and the server refuses creation until
// the grain has been opened once.
func (m Model) apiTokenCreateForm(ms tea.MessageSender[Model]) vdom.VNode {
	onLabel := events.OnInput(func(v string) {
		ms.Send(EditAPITokenLabel{Value: v})
	})
	labelField := h("div", a{"class": "api-tokens__field"}, nil,
		h("label", a{"for": "api-token-label"}, nil, t(m.L10N, "Label")),
		h("input", a{
			"id":        "api-token-label",
			"name":      "label",
			"maxlength": "80",
			"value":     m.APITokenLabel,
		}, e{"input": onLabel}),
	)

	// Grain selector: account-wide plus every grain the caller can see,
	// sorted by title then id for a stable list.
	onGrain := func(ev vdom.Event) any {
		ms.Send(EditAPITokenGrain{GrainID: ev.Value.Get("target").Get("value").String()})
		return nil
	}
	wideAttrs := a{"value": ""}
	if m.APITokenGrainID == "" {
		wideAttrs["selected"] = ""
	}
	grainOptions := []vdom.VNode{
		h("option", wideAttrs, nil, t(m.L10N, "Account-wide")),
	}
	grainIDs := make([]types.GrainID, 0, len(m.Grains))
	for id := range m.Grains {
		grainIDs = append(grainIDs, id)
	}
	sort.Slice(grainIDs, func(i, j int) bool {
		ti, tj := m.Grains[grainIDs[i]].Title, m.Grains[grainIDs[j]].Title
		if ti != tj {
			return ti < tj
		}
		return grainIDs[i] < grainIDs[j]
	})
	for _, id := range grainIDs {
		title := m.Grains[id].Title
		if title == "" {
			title = string(id)
		}
		attrs := a{"value": string(id)}
		if m.APITokenGrainID == string(id) {
			attrs["selected"] = ""
		}
		grainOptions = append(grainOptions, h("option", attrs, nil, builder.T(title)))
	}
	grainField := h("div", a{"class": "api-tokens__field"}, nil,
		h("label", a{"for": "api-token-grain"}, nil, t(m.L10N, "Grain")),
		h("select", a{"id": "api-token-grain", "name": "grainId"},
			e{"change": &onGrain},
			grainOptions...),
	)

	scopeNodes := []vdom.VNode{}
	if m.APITokenGrainID == "" {
		scopeNodes = append(scopeNodes,
			h("p", a{"class": "api-tokens__help"}, nil,
				t(m.L10N, "An account-wide token uses your live permissions on whichever grain each request names.")))
	} else if grain, ok := m.Grains[types.GrainID(m.APITokenGrainID)]; ok && grain.ViewInfoKnown {
		scopeNodes = append(scopeNodes,
			h("p", a{"class": "api-tokens__help"}, nil,
				t(m.L10N, "Permissions (clamped to what you currently hold):")))
		for i, perm := range grain.ViewInfo.Permissions {
			index := i
			onToggle := func(vdom.Event) any {
				ms.Send(ToggleAPITokenPermission{Index: index})
				return nil
			}
			attrs := a{
				"type":  "checkbox",
				"class": "api-tokens__permission",
				"name":  "permissions",
			}
			if i < len(m.APITokenPermissions) && m.APITokenPermissions[i] {
				attrs["checked"] = ""
			}
			name := perm.Title
			if name == "" {
				name = perm.Name
			}
			if name == "" {
				name = "Permission " + strconv.Itoa(i)
			}
			scopeNodes = append(scopeNodes,
				h("label", nil, nil,
					h("input", attrs, e{"change": &onToggle}),
					builder.T(name)))
		}
	} else {
		scopeNodes = append(scopeNodes,
			h("p", a{"class": "api-tokens__help api-tokens__unknown-permissions"}, nil,
				t(m.L10N, "Tempest does not know this app's permissions yet. Open the grain once, then reload this page.")))
	}

	onExpiry := events.OnInput(func(v string) {
		ms.Send(EditAPITokenExpiry{Value: v})
	})
	expiryField := h("div", a{"class": "api-tokens__field"}, nil,
		h("label", a{"for": "api-token-expiry"}, nil, t(m.L10N, "Expires in days")),
		h("input", a{
			"id":          "api-token-expiry",
			"name":        "expiresInDays",
			"type":        "number",
			"min":         "0",
			"max":         "3650",
			"placeholder": "never",
			"value":       m.APITokenExpiryDays,
		}, e{"input": onExpiry}),
	)

	onDelivery := func(ev vdom.Event) any {
		ms.Send(EditAPITokenDelivery{Value: ev.Value.Get("target").Get("value").String()})
		return nil
	}
	delivery := m.APITokenDelivery
	if delivery == "" {
		delivery = "host"
	}
	deliveryOption := func(value, label string) vdom.VNode {
		attrs := a{"value": value}
		if value == delivery {
			attrs["selected"] = ""
		}
		return h("option", attrs, nil, builder.T(label))
	}
	deliveryField := h("div", a{"class": "api-tokens__field"}, nil,
		h("label", a{"for": "api-token-delivery"}, nil, t(m.L10N, "Delivery")),
		h("select", a{"id": "api-token-delivery", "name": "delivery"},
			e{"change": &onDelivery},
			deliveryOption("host", "Host name (<token>.<root>)"),
			deliveryOption("bearer", "Authorization: Bearer header"),
		),
	)

	onCreate := func(vdom.Event) any {
		ms.Send(CreateAPIToken{})
		return nil
	}
	createButton := h("button", a{"type": "button", "class": "api-tokens__create"},
		e{"click": &onCreate},
		t(m.L10N, "Create token"))

	kids := []vdom.VNode{
		h("h3", nil, nil, t(m.L10N, "Create a token")),
		labelField,
		grainField,
	}
	kids = append(kids, scopeNodes...)
	kids = append(kids, expiryField, deliveryField, createButton)
	return h("div", a{"class": "api-tokens__create-form"}, nil, kids...)
}

// viewAPITokenRow renders one live token: its hash prefix, label, scope,
// delivery, dates and a revoke button. Never the plaintext token.
func (m Model) viewAPITokenRow(ms tea.MessageSender[Model], tok APIToken) vdom.VNode {
	scope := "Account-wide"
	if !tok.AccountWide {
		scope = tok.GrainTitle
		if scope == "" {
			scope = tok.GrainID
		}
	}
	lastUsed := "never"
	if tok.LastUsedAt != "" {
		lastUsed = apiTokenDisplayTime(tok.LastUsedAt)
	}
	onRevoke := func(vdom.Event) any {
		ms.Send(RevokeAPIToken{ID: tok.ID})
		return nil
	}
	return h("li", a{"class": "api-tokens__item"}, nil,
		h("h3", nil, nil, builder.T(tok.Label)),
		h("p", a{"class": "api-tokens__meta"}, nil,
			builder.T("Hash: "+tok.HashPrefix+" | Scope: "+scope+" | Delivery: "+tok.Delivery+
				" | Created: "+apiTokenDisplayTime(tok.CreatedAt)+
				" | Expires: "+apiTokenDisplayTime(tok.ExpiresAt)+
				" | Last used: "+lastUsed)),
		h("button", a{"type": "button", "class": "api-tokens__revoke"},
			e{"click": &onRevoke},
			t(m.L10N, "Revoke")),
	)
}
