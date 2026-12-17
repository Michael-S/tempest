package browsermain

// This file contains message types and Update handlers for messages_sharing.go.
// A Msg type and its Update method live together in one domain file; message.go keeps the core wiring.

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
)

// EditSharePermission toggles one permission in the share dialog. Index is a
// position in the grain's ViewInfo.permissions; permission ids are indexes, so
// this is also the bit that the token will carry.
type EditSharePermission struct {
	Index   int
	Checked bool
}

// EditShareRole selects a role in the share dialog, replacing the permission
// checkboxes with that role's set. Role is ShareRoleFullAccess or an index
// into Grain.ViewInfo.Roles.
type EditShareRole struct {
	Role int
}

// EditShareNote updates the note that will be stored with the link.
type EditShareNote struct {
	Note string
}

// EditShareExpiry sets the link lifetime in seconds; 0 means never.
type EditShareExpiry struct {
	Seconds uint32
}

// ConfirmShare asks the grain controller to mint a link for the dialog's
// current permission set, note and expiry. The server clamps the set to what
// the caller holds.
type ConfirmShare struct {
	ID types.GrainID
}

// ShareLinkCreated stores the finished URL in the dialog. The token string is
// shown once; the link list only ever has its hash (M2-02).
type ShareLinkCreated struct {
	ID    types.GrainID
	Token string
}

// LoadGrants asks the grain controller for its named grants (M2-04). It is
// sent when the share dialog opens and after every add/remove.
type LoadGrants struct {
	ID types.GrainID
}

// GrantsResult fills the dialog's People section.
type GrantsResult struct {
	ID     types.GrainID
	Grants []GrainGrant
}

// EditGrantQuery updates the add-by-email/handle field and triggers the
// UserSession.findAccounts autocomplete.
type EditGrantQuery struct {
	Query string
}

// GrantMatchesResult carries the autocomplete hits for one query. The query is
// echoed so a late reply for stale text is ignored.
type GrantMatchesResult struct {
	Query   string
	Matches []AccountMatch
}

// AddGrant asks the grain controller to share with AccountID using the
// dialog's current permission set and note.
type AddGrant struct {
	ID        types.GrainID
	AccountID string
}

// GrantAdded is sent after a successful addGrant; it clears the picker and
// reloads the list.
type GrantAdded struct {
	ID types.GrainID
}

// RemoveGrant asks the controller to revoke the caller's grant to AccountID.
type RemoveGrant struct {
	ID        types.GrainID
	AccountID string
}

// GrantRemoved triggers a list refresh after removeGrant succeeds.
type GrantRemoved struct {
	ID        types.GrainID
	AccountID string
}

// ListSharingTokens asks the grain controller for the outstanding sharing
// links. M2-02 renders the result; the messages exist here so the browser
// model already models the state.
type ListSharingTokens struct {
	ID types.GrainID
}

type SharingTokensResult struct {
	ID     types.GrainID
	Tokens []SharingToken
}

type RevokeSharingToken struct {
	ID      types.GrainID
	TokenID []byte
}

type SharingTokenRevoked struct {
	ID      types.GrainID
	TokenID []byte
}

// LoadSharingLinks asks the user session for every owned grain's live links
// (the cross-grain "Shared links" page). It is sent when the page opens and
// after a revoke.
type LoadSharingLinks struct{}

// SharingLinksResult fills the shared-links page. Grains with no live links
// are absent; within a group the server returns newest first.
type SharingLinksResult struct {
	Grains []GrainSharingLinks
}

func (msg EditSharePermission) Update(m *Model) Cmd {
	if msg.Index < 0 || msg.Index >= len(m.Share.Checked) {
		return nil
	}
	m.Share.Checked[msg.Index] = msg.Checked
	// The checkboxes no longer match any role the app offers.
	m.Share.Role = ShareRoleCustom
	return nil
}

func (msg EditShareRole) Update(m *Model) Cmd {
	grain, ok := m.Grains[m.Share.GrainID]
	if !ok || !grain.ViewInfoKnown {
		return nil
	}
	n := len(grain.ViewInfo.Permissions)
	switch {
	case msg.Role == ShareRoleFullAccess:
		m.Share.Role = ShareRoleFullAccess
		m.Share.Checked = allPermissions(n)
	case msg.Role >= 0 && msg.Role < len(grain.ViewInfo.Roles):
		m.Share.Role = msg.Role
		m.Share.Checked = rolePermissions(grain.ViewInfo.Roles[msg.Role], n)
	}
	return nil
}

func (msg EditShareNote) Update(m *Model) Cmd {
	m.Share.Note = msg.Note
	return nil
}

func (msg EditShareExpiry) Update(m *Model) Cmd {
	m.Share.Expiry = msg.Seconds
	return nil
}

// maxShareNoteLen bounds the note stored with a share link. The input has a
// matching maxlength; this clamp covers a value that slipped past it.
const maxShareNoteLen = 255

func (msg ConfirmShare) Update(m *Model) Cmd {
	l10n := m.L10N
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.grain_not_loaded_share"))})
		}
	}
	if msg.ID != m.Share.GrainID || m.Share.Link != "" {
		// The dialog moved on (or the link was already created); a second
		// click must not mint another token.
		return nil
	}
	ctrl := grain.Controller.AddRef()
	// Snapshot the dialog: the user may keep editing (or the dialog may be
	// reset) while the RPC is in flight.
	checked := append([]bool(nil), m.Share.Checked...)
	note := truncateRunes(m.Share.Note, maxShareNoteLen)
	expiry := m.Share.Expiry
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.MakeSharingToken(
			ctx,
			func(p external.UiView_Controller_makeSharingToken_Params) error {
				perms, err := p.NewPermissions(int32(len(checked)))
				if err != nil {
					return err
				}
				for i, granted := range checked {
					perms.Set(i, granted)
				}
				if err := p.SetNote(note); err != nil {
					return err
				}
				p.SetExpiresInSeconds(expiry)
				return nil
			},
		)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		token, err := res.Token()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(ShareLinkCreated{ID: msg.ID, Token: token})
		// R6: refresh the grain's link list so the new entry appears.
		// M2-02 is what renders it; the model field exists already.
		sendMsg(ListSharingTokens(msg))
	}
}

// truncateRunes cuts s to at most n runes, so a multi-byte character is never
// split in half.
func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func (msg ListSharingTokens) Update(m *Model) Cmd {
	grain := m.Grains[msg.ID]
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.ListSharingTokens(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		infos, err := res.Tokens()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		tokens := make([]SharingToken, 0, infos.Len())
		for i := 0; i < infos.Len(); i++ {
			token, err := sharingTokenFromInfo(infos.At(i))
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			tokens = append(tokens, token)
		}
		sendMsg(SharingTokensResult{ID: id, Tokens: tokens})
	}
}

// sharingTokenFromInfo copies one listed token out of its message. The result
// must not keep pointing into the RPC response, which is released with the
// call.
func sharingTokenFromInfo(info external.SharingTokenInfo) (SharingToken, error) {
	var token SharingToken
	id, err := info.Id()
	if err != nil {
		return token, err
	}
	token.ID = append([]byte(nil), id...)
	token.Note, err = info.Note()
	if err != nil {
		return token, err
	}
	permList, err := info.Permissions()
	if err != nil {
		return token, err
	}
	token.Permissions = make([]bool, permList.Len())
	for j := range token.Permissions {
		token.Permissions[j] = permList.At(j)
	}
	// 0 means the row predates the createdAt column (or was imported); the
	// page renders "unknown" rather than the Unix epoch.
	if created := info.Created(); created != 0 {
		token.Created = time.Unix(int64(created), 0)
	}
	return token, nil
}

func (msg SharingTokensResult) Update(m *Model) Cmd {
	grain := m.OpenGrains[msg.ID]
	grain.SharingTokens = msg.Tokens
	m.OpenGrains[msg.ID] = grain
	return nil
}

// LoadSharingLinks calls UserSession.listSharingTokens. A visitor has no user
// session capability, so the shell never reaches this page for one; guard
// anyway rather than calling a null client.
func (msg LoadSharingLinks) Update(m *Model) Cmd {
	l10n := m.L10N
	res, ok := m.LoginSessions.Get()
	if !ok {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(m.L10N.T("errors.no_login_shared_links"))})
		}
	}
	sessions, err := res.Get()
	if err != nil {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: err})
		}
	}
	if !sessions.HasUser() {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.visitor_role"))})
		}
	}
	user := sessions.User.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.ListSharingTokens(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		groups, err := res.Grains()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		out := make([]GrainSharingLinks, groups.Len())
		for i := range out {
			group := groups.At(i)
			grainID, err := group.GrainId()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			title, err := group.GrainTitle()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			infos, err := group.Tokens()
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			tokens := make([]SharingToken, infos.Len())
			for j := range tokens {
				token, err := sharingTokenFromInfo(infos.At(j))
				if err != nil {
					sendMsg(NewError{Err: err})
					return
				}
				tokens[j] = token
			}
			out[i] = GrainSharingLinks{
				GrainID:    types.GrainID(grainID),
				GrainTitle: title,
				Tokens:     tokens,
			}
		}
		sendMsg(SharingLinksResult{Grains: out})
	}
}

func (msg SharingLinksResult) Update(m *Model) Cmd {
	m.SharingLinks = msg.Grains
	m.SharingLinksLoaded = true
	return nil
}

func (msg RevokeSharingToken) Update(m *Model) Cmd {
	grain := m.Grains[msg.ID]
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	tokenID := append([]byte(nil), msg.TokenID...)
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.RevokeSharingToken(
			ctx,
			func(p external.UiView_Controller_revokeSharingToken_Params) error {
				return p.SetId(tokenID)
			},
		)
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(SharingTokenRevoked{ID: id, TokenID: tokenID})
	}
}

func (msg SharingTokenRevoked) Update(m *Model) Cmd {
	grain := m.OpenGrains[msg.ID]
	remaining := grain.SharingTokens[:0]
	for _, token := range grain.SharingTokens {
		if !bytes.Equal(token.ID, msg.TokenID) {
			remaining = append(remaining, token)
		}
	}
	grain.SharingTokens = remaining
	m.OpenGrains[msg.ID] = grain

	// The shared-links page is fetched as one grouped snapshot, so drop the
	// row there too. A grain whose last link was revoked disappears from
	// the page, matching the server's "only grains with live links" rule.
	groups := m.SharingLinks[:0]
	for _, group := range m.SharingLinks {
		if group.GrainID != msg.ID {
			groups = append(groups, group)
			continue
		}
		tokens := group.Tokens[:0]
		for _, token := range group.Tokens {
			if !bytes.Equal(token.ID, msg.TokenID) {
				tokens = append(tokens, token)
			}
		}
		if len(tokens) == 0 {
			continue
		}
		group.Tokens = tokens
		groups = append(groups, group)
	}
	m.SharingLinks = groups
	return nil
}

func (msg ShareLinkCreated) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		// The dialog was closed or reset while the RPC was in flight.
		return nil
	}
	// The share URL is rooted at the server the shell itself was loaded
	// from, not the request host; that keeps it correct behind a proxy.
	root := m.ServerAddr.Root()
	m.Share.Link = root.String() + "/#/shared/" + msg.Token
	return nil
}

// grantFromInfo copies one listed grant out of its capnp message, which is
// released when the RPC ends.
func grantFromInfo(info external.GrantInfo) (GrainGrant, error) {
	var g GrainGrant
	id, err := info.AccountId()
	if err != nil {
		return g, err
	}
	g.AccountID = id
	if g.DisplayName, err = info.DisplayName(); err != nil {
		return g, err
	}
	if g.Handle, err = info.Handle(); err != nil {
		return g, err
	}
	permList, err := info.Permissions()
	if err != nil {
		return g, err
	}
	g.Permissions = make([]bool, permList.Len())
	for i := range g.Permissions {
		g.Permissions[i] = permList.At(i)
	}
	if g.Note, err = info.Note(); err != nil {
		return g, err
	}
	if created := info.Created(); created != 0 {
		g.Created = time.Unix(int64(created), 0)
	}
	if g.GrantorID, err = info.GrantorId(); err != nil {
		return g, err
	}
	return g, nil
}

// LoadGrants fetches the grain's named grants. A grain whose controller has
// not been handed to the shell yet is skipped; UpsertGrain retries once it is.
func (msg LoadGrants) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok || !grain.Controller.IsValid() {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.ListGrants(ctx, nil)
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		infos, err := res.Grants()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		grants := make([]GrainGrant, 0, infos.Len())
		for i := 0; i < infos.Len(); i++ {
			g, err := grantFromInfo(infos.At(i))
			if err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			grants = append(grants, g)
		}
		sendMsg(GrantsResult{ID: id, Grants: grants})
	}
}

func (msg GrantsResult) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		return nil
	}
	m.Share.Grants = msg.Grants
	m.Share.GrantsLoaded = true
	return nil
}

// EditGrantQuery runs UserSession.findAccounts for the add field. The lookup
// never creates accounts, so an unknown address simply yields no match.
func (msg EditGrantQuery) Update(m *Model) Cmd {
	m.Share.AddQuery = msg.Query
	query := strings.TrimSpace(msg.Query)
	if query == "" {
		m.Share.AddMatches = nil
		return nil
	}
	res, ok := m.LoginSessions.Get()
	if !ok {
		return nil
	}
	sessions, err := res.Get()
	if err != nil || !sessions.HasUser() {
		return nil
	}
	user := sessions.User.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer user.Release()
		fut, rel := user.FindAccounts(ctx, func(p external.UserSession_findAccounts_Params) error {
			return p.SetQuery(query)
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		accounts, err := res.Accounts()
		if err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		matches := make([]AccountMatch, 0, accounts.Len())
		for i := 0; i < accounts.Len(); i++ {
			account := accounts.At(i)
			var match AccountMatch
			if match.ID, err = account.Id(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			if match.DisplayName, err = account.DisplayName(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			if match.Handle, err = account.Handle(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			if match.Email, err = account.Email(); err != nil {
				sendMsg(NewError{Err: err})
				return
			}
			matches = append(matches, match)
		}
		sendMsg(GrantMatchesResult{Query: query, Matches: matches})
	}
}

func (msg GrantMatchesResult) Update(m *Model) Cmd {
	// Ignore a reply for text the user has already changed.
	if msg.Query != strings.TrimSpace(m.Share.AddQuery) {
		return nil
	}
	m.Share.AddMatches = msg.Matches
	return nil
}

// AddGrant shares with one account using the dialog's current permission set
// and note, then reloads the People list.
func (msg AddGrant) Update(m *Model) Cmd {
	l10n := m.L10N
	grain, ok := m.Grains[msg.ID]
	if !ok {
		return func(_ context.Context, sendMsg func(Msg)) {
			sendMsg(NewError{Err: errors.New(l10n.T("errors.grain_not_loaded_share"))})
		}
	}
	if msg.ID != m.Share.GrainID {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	grantee := msg.AccountID
	checked := append([]bool(nil), m.Share.Checked...)
	note := truncateRunes(m.Share.Note, maxShareNoteLen)
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.AddGrant(ctx, func(p external.UiView_Controller_addGrant_Params) error {
			if err := p.SetGrantee(grantee); err != nil {
				return err
			}
			perms, err := p.NewPermissions(int32(len(checked)))
			if err != nil {
				return err
			}
			for i, granted := range checked {
				perms.Set(i, granted)
			}
			return p.SetNote(note)
		})
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrantAdded{ID: msg.ID})
	}
}

func (msg GrantAdded) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		return nil
	}
	m.Share.AddQuery = ""
	m.Share.AddMatches = nil
	return LoadGrants(msg).Update(m)
}

// RemoveGrant revokes the caller's grant to one account, then reloads the
// People list.
func (msg RemoveGrant) Update(m *Model) Cmd {
	grain, ok := m.Grains[msg.ID]
	if !ok || !grain.Controller.IsValid() {
		return nil
	}
	ctrl := grain.Controller.AddRef()
	grantee := msg.AccountID
	id := msg.ID
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer ctrl.Release()
		fut, rel := ctrl.RemoveGrant(ctx, func(p external.UiView_Controller_removeGrant_Params) error {
			return p.SetGrantee(grantee)
		})
		defer rel()
		if _, err := fut.Struct(); err != nil {
			sendMsg(NewError{Err: err})
			return
		}
		sendMsg(GrantRemoved{ID: id, AccountID: grantee})
	}
}

func (msg GrantRemoved) Update(m *Model) Cmd {
	if msg.ID != m.Share.GrainID {
		return nil
	}
	return LoadGrants{ID: msg.ID}.Update(m)
}
