package browsermain

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"syscall/js"

	"zenhack.net/go/tea"
	"zenhack.net/go/tea/events"
	"zenhack.net/go/tea/vdom"
	"zenhack.net/go/tea/vdom/builder"
)

// AccountProfile is a plain-Go copy of GET /account/profile. It is the model
// side of the profile page; the server remains the authority.
type AccountProfile struct {
	DisplayName string
	Handle      string
	Pronouns    string
	AvatarURL   string
	// EmailNotifications is the email digest opt-out (M4-06b). The server
	// enforces it; the page only shows the current value.
	EmailNotifications bool
}

// accountProfilePayload mirrors the server's JSON body.
type accountProfilePayload struct {
	DisplayName        string `json:"displayName"`
	Handle             string `json:"handle"`
	Pronouns           string `json:"pronouns"`
	AvatarURL          string `json:"avatarUrl"`
	EmailNotifications bool   `json:"emailNotifications"`
}

// LoadAccountProfile fetches GET /account/profile when the page opens.
type LoadAccountProfile struct{}

// AccountProfileResult fills the profile page.
type AccountProfileResult struct {
	Profile AccountProfile
}

// EditAccountProfileField records one unsaved form edit. Field is
// "displayName", "handle" or "pronouns".
type EditAccountProfileField struct {
	Field string
	Value string
}

// SaveAccountProfile posts the form to POST /account/profile.
type SaveAccountProfile struct{}

// AccountProfileSaved records a successful save.
type AccountProfileSaved struct {
	Profile AccountProfile
}

// AccountProfileFailed shows a validation or transport error inline; the
// server's message is specific ("handle must not start with a digit").
type AccountProfileFailed struct {
	Reason string
}

// UploadAvatar sends the selected file to POST /account/avatar. The server
// crops and scales it, so the shell sends the original bytes.
type UploadAvatar struct {
	File js.Value
}

// AvatarUploaded refreshes the profile so the new image URL is picked up.
type AvatarUploaded struct{}

// fetchJSONEndpoint runs a fetch against a same-origin JSON endpoint and
// hands the body to onBody on 2xx or a user-facing reason to onErr otherwise.
// body may be js.Undefined() for a request without one. It is shared by the
// profile endpoints and the Market endpoints (M6-01b).
func fetchJSONEndpoint(
	method, path, contentType string,
	body js.Value,
	onBody func([]byte),
	onErr func(string),
) {
	init := js.Global().Get("Object").New()
	init.Set("method", method)
	init.Set("credentials", "same-origin")
	if contentType != "" {
		headers := js.Global().Get("Object").New()
		headers.Set("Content-Type", contentType)
		init.Set("headers", headers)
	}
	if body.Truthy() {
		init.Set("body", body)
	}

	ok := false
	reasonFromBody := func(raw []byte) string {
		var payload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &payload) == nil && payload.Error != "" {
			return payload.Error
		}
		if text := strings.TrimSpace(string(raw)); text != "" && len(text) < 300 {
			return text
		}
		return "request failed"
	}

	var onFail, onOK, onText js.Func
	onFail = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onFail.Release()
		reason := "request failed"
		if len(args) > 0 {
			if msg := args[0].Get("message"); msg.Type() == js.TypeString && msg.String() != "" {
				reason = msg.String()
			}
		}
		onErr(reason)
		return nil
	})
	onText = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onText.Release()
		raw := []byte(args[0].String())
		if !ok {
			onErr(reasonFromBody(raw))
			return nil
		}
		onBody(raw)
		return nil
	})
	onOK = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onOK.Release()
		resp := args[0]
		ok = resp.Get("ok").Bool()
		resp.Call("text").Call("then", onText)
		return nil
	})
	js.Global().Call("fetch", path, init).Call("then", onOK, onFail)
}

// accountProfileFromPayload converts the wire shape to the model shape.
func accountProfileFromPayload(p accountProfilePayload) AccountProfile {
	return AccountProfile{
		DisplayName:        p.DisplayName,
		Handle:             p.Handle,
		Pronouns:           p.Pronouns,
		AvatarURL:          p.AvatarURL,
		EmailNotifications: p.EmailNotifications,
	}
}

func (msg LoadAccountProfile) Update(m *Model) Cmd {
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint("GET", "/account/profile", "", js.Undefined(),
			func(body []byte) {
				var payload accountProfilePayload
				if err := json.Unmarshal(body, &payload); err != nil {
					sendMsg(NewError{Err: errors.New("could not read your profile")})
					return
				}
				sendMsg(AccountProfileResult{Profile: accountProfileFromPayload(payload)})
			},
			func(reason string) {
				sendMsg(NewError{Err: errors.New(reason)})
			})
	}
}

func (msg AccountProfileResult) Update(m *Model) Cmd {
	m.AccountProfile = msg.Profile
	m.AccountProfileLoaded = true
	return nil
}

func (msg EditAccountProfileField) Update(m *Model) Cmd {
	switch msg.Field {
	case "displayName":
		m.AccountProfile.DisplayName = msg.Value
	case "handle":
		m.AccountProfile.Handle = msg.Value
	case "pronouns":
		m.AccountProfile.Pronouns = msg.Value
	case "emailNotifications":
		m.AccountProfile.EmailNotifications = msg.Value == "true"
	}
	m.AccountProfileSaved = false
	m.AccountProfileError = ""
	return nil
}

func (msg SaveAccountProfile) Update(m *Model) Cmd {
	if !m.AccountProfileLoaded {
		return nil
	}
	body, err := json.Marshal(map[string]any{
		"displayName":        m.AccountProfile.DisplayName,
		"handle":             m.AccountProfile.Handle,
		"pronouns":           m.AccountProfile.Pronouns,
		"emailNotifications": m.AccountProfile.EmailNotifications,
	})
	if err != nil {
		m.AccountProfileError = "could not save your profile"
		return nil
	}
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchJSONEndpoint("POST", "/account/profile", "application/json",
			js.ValueOf(string(body)),
			func(raw []byte) {
				var payload accountProfilePayload
				if err := json.Unmarshal(raw, &payload); err != nil {
					sendMsg(AccountProfileFailed{Reason: "could not save your profile"})
					return
				}
				sendMsg(AccountProfileSaved{Profile: accountProfileFromPayload(payload)})
			},
			func(reason string) {
				sendMsg(AccountProfileFailed{Reason: reason})
			})
	}
}

func (msg AccountProfileSaved) Update(m *Model) Cmd {
	m.AccountProfile = msg.Profile
	m.AccountProfileSaved = true
	m.AccountProfileError = ""
	return nil
}

func (msg AccountProfileFailed) Update(m *Model) Cmd {
	m.AccountProfileError = msg.Reason
	m.AccountProfileSaved = false
	return nil
}

func (msg UploadAvatar) Update(m *Model) Cmd {
	form := js.Global().Get("FormData").New()
	form.Call("append", "image", msg.File)
	return func(ctx context.Context, sendMsg func(Msg)) {
		// No Content-Type: the browser must add the multipart boundary.
		fetchJSONEndpoint("POST", "/account/avatar", "", form,
			func(body []byte) {
				sendMsg(AvatarUploaded{})
			},
			func(reason string) {
				sendMsg(AccountProfileFailed{Reason: reason})
			})
	}
}

func (msg AvatarUploaded) Update(m *Model) Cmd {
	// The URL is stable, so the cache-busting version is what makes the
	// browser fetch the new bytes (the server sends max-age=3600).
	m.AvatarVersion++
	return LoadAccountProfile{}.Update(m)
}

// viewAccountProfile renders the profile page: editable name, handle and
// pronouns, the current avatar, and an upload control. The shell posts JSON;
// the server validates and returns a specific error for each bad field.
func (m Model) viewAccountProfile(ms tea.MessageSender[Model]) vdom.VNode {
	header := h("h2", nil, nil, t(m.L10N, "Account profile"))
	if !m.AccountProfileLoaded {
		return h("div", a{"class": "account-profile"}, nil,
			header, t(m.L10N, "Loading..."))
	}

	nodes := []vdom.VNode{header}
	if m.AccountProfileError != "" {
		nodes = append(nodes,
			h("div", a{"class": "error-notice account-profile__error"}, nil,
				builder.T(m.AccountProfileError)))
	}
	if m.AccountProfileSaved {
		nodes = append(nodes,
			h("div", a{"class": "account-profile__saved"}, nil,
				t(m.L10N, "Saved.")))
	}

	avatarURL := m.AccountProfile.AvatarURL
	if avatarURL != "" && m.AvatarVersion > 0 {
		avatarURL += "?v=" + strconv.Itoa(m.AvatarVersion)
	}
	if avatarURL != "" {
		nodes = append(nodes,
			h("img", a{
				"class":  "account-profile__avatar",
				"src":    avatarURL,
				"alt":    m.AccountProfile.DisplayName,
				"width":  "64",
				"height": "64",
			}, nil))
	}

	onPronouns := func(e vdom.Event) any {
		ms.Send(EditAccountProfileField{Field: "pronouns", Value: e.Value.Get("target").Get("value").String()})
		return nil
	}
	nodes = append(nodes,
		h("div", a{"class": "account-profile__field"}, nil,
			h("label", a{"for": "profile-display-name"}, nil,
				t(m.L10N, "Display name")),
			h("input", a{
				"id":        "profile-display-name",
				"name":      "displayName",
				"maxlength": "64",
				"value":     m.AccountProfile.DisplayName,
			}, e{"input": events.OnInput(func(v string) {
				ms.Send(EditAccountProfileField{Field: "displayName", Value: v})
			})}),
		),
		h("div", a{"class": "account-profile__field"}, nil,
			h("label", a{"for": "profile-handle"}, nil,
				t(m.L10N, "Handle")),
			h("input", a{
				"id":        "profile-handle",
				"name":      "handle",
				"maxlength": "32",
				"value":     m.AccountProfile.Handle,
			}, e{"input": events.OnInput(func(v string) {
				ms.Send(EditAccountProfileField{Field: "handle", Value: v})
			})}),
			h("p", a{"class": "account-profile__help"}, nil,
				t(m.L10N, "3-32 lowercase letters, digits or underscores; not starting with a digit.")),
		),
		h("div", a{"class": "account-profile__field"}, nil,
			h("label", a{"for": "profile-pronouns"}, nil,
				t(m.L10N, "Pronouns")),
			h("select", a{"id": "profile-pronouns", "name": "pronouns"},
				e{"change": &onPronouns},
				pronounOption("neutral", m.AccountProfile.Pronouns),
				pronounOption("male", m.AccountProfile.Pronouns),
				pronounOption("female", m.AccountProfile.Pronouns),
				pronounOption("robot", m.AccountProfile.Pronouns),
			),
		),
	)

	onEmailChange := func(e vdom.Event) any {
		checked := e.Value.Get("target").Get("checked").Bool()
		value := "false"
		if checked {
			value = "true"
		}
		ms.Send(EditAccountProfileField{Field: "emailNotifications", Value: value})
		return nil
	}
	emailAttrs := a{"id": "profile-email-notifications", "name": "emailNotifications", "type": "checkbox"}
	if m.AccountProfile.EmailNotifications {
		emailAttrs["checked"] = ""
	}
	nodes = append(nodes,
		h("div", a{"class": "account-profile__field"}, nil,
			h("label", a{"for": "profile-email-notifications"}, nil,
				t(m.L10N, "Email me when someone mentions me")),
			h("input", emailAttrs, e{"change": &onEmailChange}),
			h("p", a{"class": "account-profile__help"}, nil,
				t(m.L10N, "At most one digest per hour; only to a verified email address.")),
		),
	)

	onAvatar := func(e vdom.Event) any {
		files := e.Value.Get("target").Get("files")
		if files.Truthy() && files.Length() > 0 {
			ms.Send(UploadAvatar{File: files.Index(0)})
		}
		return nil
	}
	nodes = append(nodes,
		h("div", a{"class": "account-profile__field"}, nil,
			h("label", a{"for": "profile-avatar"}, nil,
				t(m.L10N, "Profile picture")),
			h("input", a{"id": "profile-avatar", "type": "file", "accept": "image/png,image/jpeg,image/webp"},
				e{"change": &onAvatar}),
			h("p", a{"class": "account-profile__help"}, nil,
				t(m.L10N, "PNG, JPEG or WebP, up to 1 MiB. The image is cropped to a square.")),
		),
	)

	onSave := func(vdom.Event) any {
		ms.Send(SaveAccountProfile{})
		return nil
	}
	nodes = append(nodes,
		h("button", a{"type": "button", "class": "account-profile__save"},
			e{"click": &onSave},
			t(m.L10N, "Save")),
	)

	return h("div", a{"class": "account-profile"}, nil, nodes...)
}

// pronounOption renders one <option> of the pronouns select.
func pronounOption(value, selected string) vdom.VNode {
	attrs := a{"value": value}
	if value == selected {
		attrs["selected"] = ""
	}
	return h("option", attrs, nil, builder.T(strings.ToUpper(value[:1])+value[1:]))
}
