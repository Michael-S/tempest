package browsermain

// This file contains message types and Update handlers for messages_account.go.
// A Msg type and its Update method live together in one domain file; message.go keeps the core wiring.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"syscall/js"
	"time"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/browser/intl"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/maybe"
	"zenhack.net/go/util/orerr"
)

// LoadAccountSessions asks the server for the caller's live logins
// (GET /account/sessions). It is sent when the page opens and after a revoke.
type LoadAccountSessions struct{}

// AccountSessionsResult fills the "Active sessions" page. The current session
// is first and flagged.
type AccountSessionsResult struct {
	Sessions []AccountSession
}

// RevokeAccountSession asks the server to revoke one of the caller's sessions
// (POST /account/sessions/{id}/revoke).
type RevokeAccountSession struct {
	ID string
}

// RevokeAllAccountSessions keeps the current session and revokes the rest
// (POST /account/sessions/revoke-all).
type RevokeAllAccountSessions struct{}

// AccountSessionRevoked is the shell's local update after a successful revoke:
// the row is removed immediately, before the refreshed list arrives.
type AccountSessionRevoked struct {
	ID      string
	Current bool
}

// LoadActivity asks for the caller's feed and unread count (M4-06a). Since is
// the cursor from the previous result, or 0 to load the newest page. The
// poll chain sends it every activityPollInterval.
type LoadActivity struct {
	Since uint64
}

// ActivityResult delivers one poll's worth of events, newest first. Since echoes
// the request cursor so the model knows whether to replace the feed (0) or
// merge only the new events.
type ActivityResult struct {
	Since  uint64
	Events []ActivityEntry
	Next   uint64
	Unread int
	// Notifications is the ongoing-notification strip's contents (M4-06b),
	// fetched by the same poll so one tick refreshes both surfaces.
	// NotificationsFetched is false when the call failed: the strip then keeps
	// what it had instead of claiming every notification ended.
	Notifications        []OngoingNotification
	NotificationsFetched bool
}

// DismissNotification asks the server to dismiss an ongoing notification
// (M4-06b R5). The reply removes it from the strip; a failure leaves it, so a
// dead server never hides a notification the user still has.
type DismissNotification struct {
	ID string
}

// NotificationDismissed records a successful dismissal.
type NotificationDismissed struct {
	ID string
}

// MarkActivityRead is sent when the user opens a feed item. The server owns
// the read state; the shell updates its copy when the reply arrives.
type MarkActivityRead struct {
	ID uint64
}

// ActivityRead carries the server's remaining unread count after marking an
// event read, so the badge matches without a second call.
type ActivityRead struct {
	ID     uint64
	Unread int
}

type EditEmailLogin struct {
	NewValue string
}

type EditEmailToken struct {
	NewValue string
}

type SubmitEmailLogin struct {
}

type SubmitEmailToken struct {
}

type LoginSessionResult struct {
	Result orerr.OrErr[Sessions]
}

func (msg LoginSessionResult) Update(m *Model) Cmd {
	m.LoginSessions = maybe.New(msg.Result)
	sess, err := msg.Result.Get()
	if err != nil {
		return nil
	}
	m.DemoBannerText = sess.DemoBannerText
	m.DemoResetInterval = sess.DemoResetInterval
	if sess.Locale != "" {
		m.L10N = intl.ForLocale(sess.Locale)
	}
	if !sess.HasUser() {
		// A visitor has no user session capability; there are no packages
		// to list and calling ListPackages would hit a null client. The
		// Apps page explains how to get the role.
		return nil
	}
	// M4-06a: the same session also starts the activity poll chain. The
	// first ActivityResult schedules the next poll, so there is exactly one
	// chain per page load.
	loadActivity := LoadActivity{}.Update(m)
	pkgs := listPackagesCommand(m)
	return func(ctx context.Context, sendMsg func(Msg)) {
		// TODO: there's no actual reason to wait for the result before doing all this:
		if loadActivity != nil {
			go loadActivity(ctx, sendMsg)
		}
		if pkgs != nil {
			pkgs(ctx, sendMsg)
		}
	}
}

func (msg EditEmailLogin) Update(m *Model) Cmd {
	m.LoginForm.EmailInput = msg.NewValue
	return nil
}

func (msg EditEmailToken) Update(m *Model) Cmd {
	m.LoginForm.TokenInput = msg.NewValue
	return nil
}

func (msg SubmitEmailLogin) Update(m *Model) Cmd {
	api := m.API
	address := m.LoginForm.EmailInput
	m.LoginForm.TokenSent = true
	m.LoginForm.EmailInput = ""
	return func(ctx context.Context, sendMsg func(Msg)) {
		authFut, relAuth := api.Authenticator(ctx, nil)
		defer relAuth()
		sendFut, relSend := authFut.Authenticator().
			SendEmailAuthToken(ctx, func(p external.Authenticator_sendEmailAuthToken_Params) error {
				return p.SetAddress(address)
			})
		defer relSend()
		if _, err := sendFut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
		}
	}
}

func (msg SubmitEmailToken) Update(m *Model) Cmd {
	return func(context.Context, func(Msg)) {
		js.Global().Get("location").Set("href", "/login/email/"+strings.TrimSpace(m.LoginForm.TokenInput))
	}
}

// accountSessionsPayload mirrors the server's GET /account/sessions body.
type accountSessionsPayload struct {
	Sessions []struct {
		ID         string `json:"id"`
		IDPrefix   string `json:"idPrefix"`
		Current    bool   `json:"current"`
		CreatedAt  string `json:"createdAt"`
		LastSeenAt string `json:"lastSeenAt"`
		UserAgent  string `json:"userAgent"`
		RemoteAddr string `json:"remoteAddr"`
	} `json:"sessions"`
}

// fetchSessionJSON posts (or gets) a JSON session endpoint and hands the
// response body to onBody when the status is 2xx. On a non-2xx status it sends
// the server's error text as a NewError instead.
func fetchSessionJSON(
	l10n intl.L10N,
	method, path string,
	sendMsg func(Msg),
	onBody func([]byte),
) {
	init := js.Global().Get("Object").New()
	init.Set("method", method)
	// Same-origin is fetch's default, but be explicit: the whole
	// authentication story is the cookie.
	init.Set("credentials", "same-origin")

	var onFail, onOK, onText js.Func
	ok := false
	onFail = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onFail.Release()
		reason := l10n.T("errors.request_failed")
		if len(args) > 0 {
			if msg := args[0].Get("message"); msg.Type() == js.TypeString && msg.String() != "" {
				reason = msg.String()
			}
		}
		sendMsg(NewError{Err: errors.New(reason)})
		return nil
	})
	onText = js.FuncOf(func(this js.Value, args []js.Value) any {
		defer onText.Release()
		body := []byte(args[0].String())
		if !ok {
			var payload struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &payload) == nil && payload.Error != "" {
				sendMsg(NewError{Err: errors.New(payload.Error)})
			} else {
				sendMsg(NewError{Err: errors.New(l10n.T("errors.request_failed"))})
			}
			return nil
		}
		onBody(body)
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

func (msg LoadAccountSessions) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchSessionJSON(l10n, "GET", "/account/sessions", sendMsg, func(body []byte) {
			var payload accountSessionsPayload
			if err := json.Unmarshal(body, &payload); err != nil {
				sendMsg(NewError{Err: errors.New(l10n.T("errors.session_list_read"))})
				return
			}
			sessions := make([]AccountSession, len(payload.Sessions))
			for i, s := range payload.Sessions {
				var created, lastSeen time.Time
				if t, err := time.Parse(time.RFC3339, s.CreatedAt); err == nil {
					created = t
				}
				if t, err := time.Parse(time.RFC3339, s.LastSeenAt); err == nil {
					lastSeen = t
				}
				sessions[i] = AccountSession{
					ID:         s.ID,
					IDPrefix:   s.IDPrefix,
					Current:    s.Current,
					CreatedAt:  created,
					LastSeenAt: lastSeen,
					UserAgent:  s.UserAgent,
					RemoteAddr: s.RemoteAddr,
				}
			}
			sendMsg(AccountSessionsResult{Sessions: sessions})
		})
	}
}

func (msg AccountSessionsResult) Update(m *Model) Cmd {
	m.AccountSessions = msg.Sessions
	m.AccountSessionsLoaded = true
	return nil
}

func (msg RevokeAccountSession) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		path := "/account/sessions/" + msg.ID + "/revoke"
		fetchSessionJSON(l10n, "POST", path, sendMsg, func(body []byte) {
			var payload struct {
				Current bool `json:"current"`
			}
			// A missing body is not an error: the revoke succeeded.
			_ = json.Unmarshal(body, &payload)
			sendMsg(AccountSessionRevoked{ID: msg.ID, Current: payload.Current})
		})
	}
}

func (msg RevokeAllAccountSessions) Update(m *Model) Cmd {
	l10n := m.L10N
	return func(ctx context.Context, sendMsg func(Msg)) {
		fetchSessionJSON(l10n, "POST", "/account/sessions/revoke-all", sendMsg, func([]byte) {
			sendMsg(LoadAccountSessions{})
		})
	}
}

func (msg AccountSessionRevoked) Update(m *Model) Cmd {
	if msg.Current {
		// The server expired the cookie in the same response. Reload so
		// the shell comes back with no session and shows the login form.
		js.Global().Get("location").Call("reload")
		return nil
	}
	remaining := m.AccountSessions[:0]
	for _, s := range m.AccountSessions {
		if s.ID != msg.ID {
			remaining = append(remaining, s)
		}
	}
	m.AccountSessions = remaining
	return LoadAccountSessions{}.Update(m)
}

// activityPollInterval is how often the shell refreshes the feed and the
// unread badge (M4-06a R5). Polling is the accepted trade-off; websockets
// would need a server push protocol the schema does not have.
const activityPollInterval = 30 * time.Second

// activityFeedCap bounds the client-side feed. The server page is 200; this
// only matters after a long session where every poll prepends new events.
const activityFeedCap = 200

// LoadActivity fetches one page of the feed plus the unread count. A missing
// user session (a guest identity, or sessions not yet loaded) is a no-op: the
// poll chain starts from LoginSessionResult, which only exists for the user
// role.
func (msg LoadActivity) Update(m *Model) Cmd {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	sessions, err := res.Get()
	if err != nil || !sessions.HasUser() {
		return nil
	}
	user := sessions.User.AddRef()
	since := msg.Since
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.Activity(ctx, func(p external.UserSession_activity_Params) error {
			p.SetSince(since)
			return nil
		})
		defer rel()
		result, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		list, err := result.Events()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		events := make([]ActivityEntry, list.Len())
		for i := range events {
			entry, err := activityEntryFrom(list.At(i))
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			events[i] = entry
		}

		// The count is a separate call so the feed page and the badge share
		// one poll. A failed count leaves the previous badge rather than
		// showing zero unread.
		unread := -1
		countFut, countRel := user.UnreadCount(ctx, nil)
		countRes, err := countFut.Struct()
		if err == nil {
			unread = int(countRes.Count())
		}
		countRel()

		// The ongoing-notification strip (M4-06b) rides the same poll: one
		// tick refreshes both, and a failed call leaves the previous strip
		// rather than claiming the notifications ended.
		var notifications []OngoingNotification
		fetched := false
		notifFut, notifRel := user.OngoingNotifications(ctx, nil)
		notifRes, err := notifFut.Struct()
		if err == nil {
			list, err := notifRes.Notifications()
			if err == nil {
				fetched = true
				notifications = make([]OngoingNotification, 0, list.Len())
				for i := 0; i < list.Len(); i++ {
					item, err := ongoingNotificationFrom(list.At(i))
					if err != nil {
						notifRel()
						sendMsg(NewError{Err: err})
						return
					}
					notifications = append(notifications, item)
				}
			}
		}
		notifRel()

		sendMsg(ActivityResult{
			Since:                since,
			Events:               events,
			Next:                 result.Next(),
			Unread:               unread,
			Notifications:        notifications,
			NotificationsFetched: fetched,
		})
	}
}

// ongoingNotificationFrom copies one external.OngoingNotificationInfo out of
// its message; the model never keeps the capnp struct.
func ongoingNotificationFrom(info external.OngoingNotificationInfo) (OngoingNotification, error) {
	var n OngoingNotification
	var err error
	if n.ID, err = info.Id(); err != nil {
		return OngoingNotification{}, err
	}
	grainID, err := info.GrainId()
	if err != nil {
		return OngoingNotification{}, err
	}
	n.GrainID = types.GrainID(grainID)
	if n.GrainTitle, err = info.GrainTitle(); err != nil {
		return OngoingNotification{}, err
	}
	if n.Caption, err = info.Caption(); err != nil {
		return OngoingNotification{}, err
	}
	if created := info.Created(); created != 0 {
		n.Created = time.Unix(int64(created), 0)
	}
	return n, nil
}

// DismissNotification calls ExternalApi.dismissNotification (M4-06b R5). The
// server deletes the row and releases the grain's stay-awake handle; the
// shell only drops the strip entry once that returned.
func (msg DismissNotification) Update(m *Model) Cmd {
	api := m.API
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		fut, rel := api.DismissNotification(ctx, func(p external.ExternalApi_dismissNotification_Params) error {
			return p.SetId(id)
		})
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(NotificationDismissed{ID: id})
	}
}

// NotificationDismissed removes one notification from the strip.
func (msg NotificationDismissed) Update(m *Model) Cmd {
	kept := m.OngoingNotifications[:0]
	for _, n := range m.OngoingNotifications {
		if n.ID != msg.ID {
			kept = append(kept, n)
		}
	}
	m.OngoingNotifications = kept
	return nil
}

// activityEntryFrom copies one external.ActivityInfo out of its message.
func activityEntryFrom(info external.ActivityInfo) (ActivityEntry, error) {
	var entry ActivityEntry
	entry.ID = info.Id()
	grainID, err := info.GrainId()
	if err != nil {
		return ActivityEntry{}, err
	}
	entry.GrainID = types.GrainID(grainID)
	if entry.GrainTitle, err = info.GrainTitle(); err != nil {
		return ActivityEntry{}, err
	}
	if entry.Path, err = info.Path(); err != nil {
		return ActivityEntry{}, err
	}
	if entry.ThreadPath, err = info.ThreadPath(); err != nil {
		return ActivityEntry{}, err
	}
	entry.TypeID = info.TypeId()
	if entry.Title, err = info.Title(); err != nil {
		return ActivityEntry{}, err
	}
	if entry.Body, err = info.Body(); err != nil {
		return ActivityEntry{}, err
	}
	entry.Created = time.Unix(int64(info.Created()), 0)
	entry.Read = info.Read()
	return entry, nil
}

// ActivityResult replaces or merges the feed, updates the badge, and schedules
// the next poll. The merge de-dupes by id so an event delivered by both the
// initial page and a poll (a race across a load) appears once.
func (msg ActivityResult) Update(m *Model) Cmd {
	if msg.Since == 0 {
		m.ActivityFeed = msg.Events
	} else {
		seen := make(map[uint64]bool, len(msg.Events)+len(m.ActivityFeed))
		merged := make([]ActivityEntry, 0, len(msg.Events)+len(m.ActivityFeed))
		for _, entry := range msg.Events {
			if seen[entry.ID] {
				continue
			}
			seen[entry.ID] = true
			merged = append(merged, entry)
		}
		for _, entry := range m.ActivityFeed {
			if seen[entry.ID] {
				continue
			}
			seen[entry.ID] = true
			merged = append(merged, entry)
		}
		if len(merged) > activityFeedCap {
			merged = merged[:activityFeedCap]
		}
		m.ActivityFeed = merged
	}
	m.ActivityLoaded = true
	m.ActivityNext = msg.Next
	if msg.Unread >= 0 {
		m.UnreadActivity = msg.Unread
	}
	if msg.NotificationsFetched {
		m.OngoingNotifications = msg.Notifications
	}

	next := m.ActivityNext
	return func(ctx context.Context, sendMsg func(Msg)) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(activityPollInterval):
			sendMsg(LoadActivity{Since: next})
		}
	}
}

// MarkActivityRead marks one item read on the server. It is a no-op without a
// user session; the feed and the click-through only exist for the user role.
func (msg MarkActivityRead) Update(m *Model) Cmd {
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	sessions, err := res.Get()
	if err != nil || !sessions.HasUser() {
		return nil
	}
	user := sessions.User.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.MarkActivityRead(ctx, func(p external.UserSession_markActivityRead_Params) error {
			ids, err := p.NewIds(1)
			if err != nil {
				return err
			}
			ids.Set(0, id)
			return nil
		})
		defer rel()
		result, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(ActivityRead{ID: id, Unread: int(result.Unread())})
	}
}

// ActivityRead reflects the server's answer: the item is read and the badge is
// the count the server just computed.
func (msg ActivityRead) Update(m *Model) Cmd {
	for i := range m.ActivityFeed {
		if m.ActivityFeed[i].ID == msg.ID {
			m.ActivityFeed[i].Read = true
			break
		}
	}
	m.UnreadActivity = msg.Unread
	return nil
}
