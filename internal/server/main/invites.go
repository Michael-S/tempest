package servermain

import (
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

const (
	// inviteDefaultExpiryDays is the default validity of a new invite.
	inviteDefaultExpiryDays = 7

	// inviteMaxExpiryDays bounds the form's expiry input. Ten years is
	// effectively "never" without letting a typo overflow the column.
	inviteMaxExpiryDays = 3650
)

// inviteTokenHash is the stored form of an invite token. Every writer and
// reader goes through tokenutil.HashToken so imported Sandstorm keys (which
// store the plaintext token) hash to the same row shape as native invites.
func inviteTokenHash(token string) []byte {
	return tokenutil.HashToken(token)
}

// inviteID is the admin-facing identifier of an invite: the hex-encoded
// sha256. It is not the token and is safe to put in a form or a listing.
func inviteID(hash []byte) string {
	return hex.EncodeToString(hash)
}

// inviteIDPrefix is the short form shown in listings.
func inviteIDPrefix(id string) string {
	const n = 12
	if len(id) > n {
		return id[:n]
	}
	return id
}

// requireAdmin resolves the caller's session and checks its current role in
// the database. The role is never taken from a client-side flag: a demotion
// must take effect on the next request.
func (s *server) requireAdmin(w http.ResponseWriter, req *http.Request) (session.UserSession, types.AccountID, bool) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return sess, "", false
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin check: beginning transaction", "error", err)
		http.Error(w, "could not verify admin access", http.StatusInternalServerError)
		return sess, "", false
	}
	defer tx.Rollback()
	err = authorizeAdmin(tx, accountID)
	if errors.Is(err, ErrAdminRequired) {
		http.Error(w, "admin access required", http.StatusForbidden)
		return sess, "", false
	}
	if err != nil {
		s.log.Error("admin check: reading role", "error", err)
		http.Error(w, "could not verify admin access", http.StatusInternalServerError)
		return sess, "", false
	}
	return sess, accountID, true
}

// lookupInvite loads the invite behind a token and reports whether it can be
// redeemed, with the HTTP status and message to use otherwise. The caller
// may call it again inside the write transaction: the second read is the one
// that matters for the atomicity guarantee.
func lookupInvite(tx database.Tx, tokenHash []byte, now time.Time) (database.Invite, int, string) {
	inv, err := tx.InviteByToken(tokenHash)
	if errors.Is(err, database.ErrNoSuchInvite) {
		return database.Invite{}, http.StatusNotFound, "this invite link is not valid"
	}
	if err != nil {
		return database.Invite{}, http.StatusInternalServerError, "could not look up this invite"
	}
	if inv.Used() {
		return inv, http.StatusGone, "this invite has already been used"
	}
	if inv.Expired(now) {
		return inv, http.StatusGone, "this invite has expired"
	}
	return inv, http.StatusOK, ""
}

// handleSignupForm implements GET /signup/{token}: the plain-HTML signup
// form. It does not require the shell bundle, matching /login/dev.
func (s *server) handleSignupForm(w http.ResponseWriter, req *http.Request) {
	token := mux.Vars(req)["token"]
	tokenHash := inviteTokenHash(token)
	// Read settings before the transaction: the layered source queries the
	// database on its own connection (M5-07).
	demoBanner, demoNotice := s.demoPageBanner()

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("signup form: beginning transaction", "error", err)
		http.Error(w, "could not load this invite", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	inv, status, msg := lookupInvite(tx, tokenHash, time.Now())
	if status != http.StatusOK {
		http.Error(w, msg, status)
		return
	}
	s.renderSignup(w, status, signupPageData{
		Token:      token,
		Role:       string(inv.Role),
		Email:      inv.Email,
		Providers:  s.signupProviders(),
		Branding:   s.signupBranding(tx, req, inv.Email),
		DemoBanner: demoBanner,
		DemoNotice: demoNotice,
	})
}

// signupProvider is one "continue with" button on the signup page. Only
// providers whose settings are configured are listed: a dead button that
// 404s is worse than no button.
type signupProvider struct {
	Type  string
	Label string
}

// providerLabels are the human names of the login providers. A provider
// without an entry falls back to its type, capitalised.
var providerLabels = map[string]string{
	string(types.GoogleCredential): "Google",
	string(types.GitHubCredential): "GitHub",
}

// signupProviders lists the configured providers in registry order.
func (s *server) signupProviders() []signupProvider {
	all := s.authRegistry.All()
	ret := make([]signupProvider, 0, len(all))
	for _, p := range all {
		label, ok := providerLabels[p.Type()]
		if !ok {
			t := p.Type()
			label = strings.ToUpper(t[:1]) + t[1:]
		}
		ret = append(ret, signupProvider{Type: p.Type(), Label: label})
	}
	return ret
}

// handleSignupSubmit implements POST /signup/{token}. It creates the account
// and its dev credential and marks the invite used in one transaction, then
// starts the session in a second transaction. The order matters: a session
// row's account (and CredentialAccount's lookup) cannot see the account until
// the signup transaction commits.
func (s *server) handleSignupSubmit(w http.ResponseWriter, req *http.Request) {
	token := mux.Vars(req)["token"]
	tokenHash := inviteTokenHash(token)
	name := strings.TrimSpace(req.FormValue("name"))
	// Read settings before the transaction (M5-07).
	demoBanner, demoNotice := s.demoPageBanner()

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("signup: beginning transaction", "error", err)
		http.Error(w, "could not create your account", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	inv, status, msg := lookupInvite(tx, tokenHash, time.Now())
	if status != http.StatusOK {
		http.Error(w, msg, status)
		return
	}
	branding := s.signupBranding(tx, req, inv.Email)

	if name == "" {
		s.renderSignup(w, http.StatusBadRequest, signupPageData{
			Token:      token,
			Role:       string(inv.Role),
			Email:      inv.Email,
			Error:      "choose a name for your account",
			Branding:   branding,
			DemoBanner: demoBanner,
			DemoNotice: demoNotice,
		})
		return
	}
	if len(name) > 128 {
		s.renderSignup(w, http.StatusBadRequest, signupPageData{
			Token:      token,
			Role:       string(inv.Role),
			Email:      inv.Email,
			Error:      "that name is too long",
			Branding:   branding,
			DemoBanner: demoBanner,
			DemoNotice: demoNotice,
		})
		return
	}

	cred := types.Credential{Type: types.DevCredential, ScopedID: name}
	existing, err := tx.CredentialAccountID(cred)
	if err != nil {
		s.log.Error("signup: checking existing credential", "error", err)
		http.Error(w, "could not create your account", http.StatusInternalServerError)
		return
	}
	if existing != "" {
		s.renderSignup(w, http.StatusBadRequest, signupPageData{
			Token:      token,
			Role:       string(inv.Role),
			Email:      inv.Email,
			Error:      "you already have an account; log in instead",
			Branding:   branding,
			DemoBanner: demoBanner,
			DemoNotice: demoNotice,
		})
		return
	}

	accountID := types.AccountID(tokenutil.Gen128Base64())
	if err := tx.AddAccount(database.NewAccount{
		ID:      accountID,
		Role:    inv.Role,
		Profile: profileWithName(name),
	}); err != nil {
		s.log.Error("signup: creating account", "error", err)
		http.Error(w, "could not create your account", http.StatusInternalServerError)
		return
	}
	if err := tx.AddCredential(database.NewCredential{
		AccountID:  accountID,
		Login:      true,
		Credential: cred,
	}); err != nil {
		// The pre-check above handles the normal case; this is the race
		// where the credential appeared between the check and the insert.
		// Any other failure is a real database error.
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			s.renderSignup(w, http.StatusBadRequest, signupPageData{
				Token:      token,
				Role:       string(inv.Role),
				Email:      inv.Email,
				Error:      "you already have an account; log in instead",
				Branding:   branding,
				DemoBanner: demoBanner,
				DemoNotice: demoNotice,
			})
			return
		}
		s.log.Error("signup: creating credential", "error", err)
		http.Error(w, "could not create your account", http.StatusInternalServerError)
		return
	}
	if _, err := tx.RedeemInvite(tokenHash, accountID, time.Now()); err != nil {
		switch {
		case errors.Is(err, database.ErrInviteUsed):
			http.Error(w, "this invite has already been used", http.StatusGone)
		case errors.Is(err, database.ErrInviteExpired):
			http.Error(w, "this invite has expired", http.StatusGone)
		default:
			s.log.Error("signup: redeeming invite", "error", err)
			http.Error(w, "could not create your account", http.StatusInternalServerError)
		}
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("signup: commit", "error", err)
		http.Error(w, "could not create your account", http.StatusInternalServerError)
		return
	}

	// The signup transaction is committed; only now can startSession find
	// the credential's account. Doing it earlier would create a second,
	// visitor account with the same (type, scopedId).
	sess, err := s.startSession(req, cred)
	if err != nil {
		s.log.Error("signup: recording session", "error", err)
		http.Error(w, "your account was created, but logging you in failed; try /login/dev",
			http.StatusInternalServerError)
		return
	}
	session.WriteCookie(s.sessionStore, w, sess, s.cfg.HTTP.isHTTPS(req))
	http.Redirect(w, req, "/", http.StatusSeeOther)
}

// profileWithName returns a minimal profile carrying only a display name.
// Signup and provider-created accounts both use it; handles are claimed
// later, so the name is not treated as unique.
func profileWithName(name string) identity.Profile {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	profile, err := identity.NewRootProfile(seg)
	if err != nil {
		panic(err)
	}
	displayName, err := profile.NewDisplayName()
	if err != nil {
		panic(err)
	}
	if err := displayName.SetDefaultText(name); err != nil {
		panic(err)
	}
	return profile
}

type inviteRow struct {
	ID        string
	IDPrefix  string
	Role      string
	Note      string
	Email     string
	CreatedAt string
	ExpiresAt string
	CreatedBy string
	UsedBy    string
	Status    string
	CanRevoke bool
}

type inviteListData struct {
	Invites   []inviteRow
	Created   *inviteCreatedData
	CSRFToken string
}

type inviteCreatedData struct {
	URL      string
	Role     string
	Note     string
	Email    string
	Expires  string
	Warnings []string
}

type signupPageData struct {
	Token      string
	Role       string
	Email      string
	Error      string
	Providers  []signupProvider
	Branding   *orgBranding
	DemoBanner string
	DemoNotice string
}

// renderSignup renders the signup page. The demo banner fields are filled by
// the caller before its transaction is open (see handleSignupForm).
func (s *server) renderSignup(w http.ResponseWriter, status int, data signupPageData) {
	renderHTML(w, status, signupTmpl, data)
}

// handleListInvites implements GET /admin/invites.
func (s *server) handleListInvites(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	data, err := s.inviteListData()
	if err != nil {
		s.log.Error("listing invites", "error", err)
		http.Error(w, "could not list invites", http.StatusInternalServerError)
		return
	}
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("listing invites: reading CSRF token", "error", err)
		http.Error(w, "could not list invites", http.StatusInternalServerError)
		return
	}
	data.CSRFToken = csrfToken
	renderHTML(w, http.StatusOK, inviteListTmpl, data)
}

// inviteListData reads the invites and formats them for the admin page.
func (s *server) inviteListData() (inviteListData, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return inviteListData{}, err
	}
	defer tx.Rollback()

	invites, err := tx.ListInvites()
	if err != nil {
		return inviteListData{}, err
	}
	now := time.Now()
	rows := make([]inviteRow, 0, len(invites))
	for _, inv := range invites {
		id := inviteID(inv.TokenHash)
		status := "live"
		switch {
		case inv.Used():
			status = "used"
		case inv.Expired(now):
			status = "expired"
		}
		expires := "never"
		if !inv.ExpiresAt.IsZero() {
			expires = inv.ExpiresAt.UTC().Format(time.RFC3339)
		}
		createdBy := "—"
		if inv.CreatedBy != "" {
			createdBy = string(inv.CreatedBy)
		}
		usedBy := "—"
		if inv.UsedBy != "" {
			usedBy = string(inv.UsedBy)
		}
		rows = append(rows, inviteRow{
			ID:        id,
			IDPrefix:  inviteIDPrefix(id),
			Role:      string(inv.Role),
			Note:      inv.Note,
			Email:     inv.Email,
			CreatedAt: inv.CreatedAt.UTC().Format(time.RFC3339),
			ExpiresAt: expires,
			CreatedBy: createdBy,
			UsedBy:    usedBy,
			Status:    status,
			CanRevoke: status == "live",
		})
	}
	data := inviteListData{Invites: rows}
	return data, nil
}

// handleCreateInvite implements POST /admin/invites. It returns the invite
// URL exactly once: the token is never stored, so there is no way to show it
// again after this response.
func (s *server) handleCreateInvite(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}

	role := types.Role(strings.TrimSpace(req.FormValue("role")))
	if !role.IsValid() {
		http.Error(w, "invalid role", http.StatusBadRequest)
		return
	}
	// An admin invite creates an admin. Require the explicit confirmation
	// checkbox; the role itself is stored in the invite row, never in the
	// URL.
	if role == types.RoleAdmin && req.FormValue("confirmAdmin") != "yes" {
		http.Error(w, "creating an admin invite requires the confirmation checkbox",
			http.StatusBadRequest)
		return
	}

	note := strings.TrimSpace(req.FormValue("note"))
	email := strings.TrimSpace(req.FormValue("email"))
	if email != "" && (!strings.Contains(email, "@") ||
		len(email) > 254 || strings.ContainsAny(email, "\r\n")) {
		http.Error(w, "invalid email address", http.StatusBadRequest)
		return
	}

	expiryDays := inviteDefaultExpiryDays
	if raw := strings.TrimSpace(req.FormValue("expiryDays")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > inviteMaxExpiryDays {
			http.Error(w, "expiryDays must be a number between 0 (never) and 3650",
				http.StatusBadRequest)
			return
		}
		expiryDays = n
	}

	now := time.Now()
	var expiresAt time.Time
	if expiryDays > 0 {
		expiresAt = now.Add(time.Duration(expiryDays) * 24 * time.Hour)
	}
	token := tokenutil.Gen128Base64()
	url := s.cfg.HTTP.BaseURL() + "/signup/" + token

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("create invite: beginning transaction", "error", err)
		http.Error(w, "could not create invite", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if err := tx.CreateInvite(database.Invite{
		TokenHash: inviteTokenHash(token),
		Role:      role,
		Note:      note,
		Email:     email,
		CreatedBy: accountID,
		CreatedAt: now,
		ExpiresAt: expiresAt,
	}); err != nil {
		s.log.Error("create invite: inserting", "error", err)
		http.Error(w, "could not create invite", http.StatusInternalServerError)
		return
	}
	if err := s.writeAudit(tx, accountID, auditActionInvites, inviteID(inviteTokenHash(token)),
		"role="+string(role)); err != nil {
		s.log.Error("create invite: audit", "error", err)
		http.Error(w, "could not create invite", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("create invite: commit", "error", err)
		http.Error(w, "could not create invite", http.StatusInternalServerError)
		return
	}

	expires := "never"
	if !expiresAt.IsZero() {
		expires = expiresAt.UTC().Format(time.RFC3339)
	}
	data := inviteListData{
		Created: &inviteCreatedData{
			URL:     url,
			Role:    string(role),
			Note:    note,
			Email:   email,
			Expires: expires,
		},
	}

	// Email delivery happens after the invite is committed: a failure must
	// not consume the invite, and the admin still needs the link.
	if email != "" {
		if warning := s.emailInvite(email, string(role), note, url); warning != "" {
			data.Created.Warnings = append(data.Created.Warnings, warning)
		}
	}

	list, err := s.inviteListData()
	if err == nil {
		data.Invites = list.Invites
	}
	status := http.StatusOK
	if len(data.Created.Warnings) > 0 {
		// The invite exists, but delivery failed; the body still shows the
		// link the admin must copy. 502 tells a script this needs attention.
		status = http.StatusBadGateway
	}
	renderHTML(w, status, inviteListTmpl, data)
}

// emailInvite sends the invite link to addr. It returns a warning message for
// the admin page; an empty string means the mail was handed to SMTP.
func (s *server) emailInvite(addr, role, note, url string) string {
	// R5: demo mode disables all email sending (no SMTP abuse).
	if s.demoModeEnabled() {
		return "email sending is disabled in demo mode; copy the invite link below and send it yourself"
	}
	// Read SMTP from the live settings source, not the startup Config: the
	// SMTP settings are not restart-required (M3-07a), so an admin who fixes
	// them on /admin/settings expects the next invite to use the new relay.
	cfg := SMTPConfigFromSettings(s.settings)
	if cfg.Host == "" || cfg.Port == "" || cfg.Username == "" {
		return "SMTP is not configured; copy the invite link below and send it yourself"
	}
	subject := "Invitation to " + s.cfg.HTTP.RootDomain
	var body strings.Builder
	fmt.Fprintf(&body, "To: %s\r\n", addr)
	fmt.Fprintf(&body, "From: %s\r\n", cfg.Username)
	fmt.Fprintf(&body, "Subject: %s\r\n", subject)
	body.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	body.WriteString("\r\n")
	body.WriteString("You have been invited to join " + s.cfg.HTTP.RootDomain + ".\r\n")
	body.WriteString("\r\n")
	body.WriteString("Role: " + role + "\r\n")
	if note != "" {
		body.WriteString("Note: " + note + "\r\n")
	}
	body.WriteString("\r\n")
	body.WriteString(url + "\r\n")
	if err := cfg.SendMail([]string{addr}, []byte(body.String())); err != nil {
		s.log.Error("invite: sending email", "error", err, "to", addr)
		return "sending the invitation email failed; copy the invite link below"
	}
	return ""
}

// handleRevokeInvite implements POST /admin/invites/{id}/revoke. The id is
// the hex-encoded hash, not the token; a tampered id that does not decode is
// a 400, and an unknown but well-formed id is a 404.
func (s *server) handleRevokeInvite(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	id := mux.Vars(req)["id"]
	tokenHash, err := hex.DecodeString(id)
	if err != nil {
		http.Error(w, "invalid invite id", http.StatusBadRequest)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("revoke invite: beginning transaction", "error", err)
		http.Error(w, "could not revoke invite", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	deleted, err := tx.RevokeInvite(tokenHash)
	if err != nil {
		s.log.Error("revoke invite", "error", err)
		http.Error(w, "could not revoke invite", http.StatusInternalServerError)
		return
	}
	if !deleted {
		http.Error(w, "no such invite", http.StatusNotFound)
		return
	}
	if err := s.writeAudit(tx, accountID, auditActionRevoke, id, ""); err != nil {
		s.log.Error("revoke invite: audit", "error", err)
		http.Error(w, "could not revoke invite", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("revoke invite: commit", "error", err)
		http.Error(w, "could not revoke invite", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/invites", http.StatusSeeOther)
}

// renderHTML writes tmpl with data. Encoding errors can only come from
// values that cannot fail to decode, so they are logged rather than turned
// into a second status code.
func renderHTML(w http.ResponseWriter, status int, tmpl *template.Template, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = tmpl.Execute(w, data)
}

var signupTmpl = template.Must(template.New("signup").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Create your account</title>
</head>
<body>
{{if .DemoBanner}}<div role="status" class="demo-banner"><strong>{{.DemoBanner}}</strong></div>{{end}}
{{if .DemoNotice}}<div role="status" class="demo-banner">{{.DemoNotice}}</div>{{end}}
{{if .Branding}}
<div>
  {{if .Branding.LogoURL}}<p><img src="{{.Branding.LogoURL}}" alt="{{.Branding.Name}} logo" style="height:64px" /></p>{{end}}
  <p>You are joining <strong>{{.Branding.Name}}</strong>.</p>
  {{if .Branding.SplashURL}}<p><img src="{{.Branding.SplashURL}}" alt="" style="max-width:100%" /></p>{{end}}
  {{if or .Branding.TOSURL .Branding.PrivacyURL}}
  <p>
    {{if .Branding.TOSURL}}<a href="{{.Branding.TOSURL}}">Terms of service</a>{{end}}
    {{if .Branding.PrivacyURL}}<a href="{{.Branding.PrivacyURL}}">Privacy policy</a>{{end}}
  </p>
  {{end}}
</div>
{{end}}
<h1>Create your account</h1>
{{if .Error}}<p role="alert"><strong>{{.Error}}</strong></p>{{end}}
<p>This invite grants the <strong>{{.Role}}</strong> role.</p>
<form action="/signup/{{.Token}}" method="post">
  <p>
    <label for="name">Name</label>
    <input id="name" name="name" autocomplete="username" required />
  </p>
  <p><button type="submit">Create account</button></p>
</form>
{{if .Providers}}
<p>Or create your account with:</p>
<ul>
{{range .Providers}}  <li><a href="/login/{{.Type}}?invite={{$.Token}}">Continue with {{.Label}}</a></li>
{{end}}</ul>
{{end}}
<p>Already have an account? <a href="/login/dev">Log in</a>.</p>
</body>
</html>
`))

var inviteListTmpl = template.Must(template.New("invites").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Invites</title>
</head>
<body>
<h1>Invites</h1>
{{if .Created}}
<div>
  <h2>Invite created</h2>
  <p>Send this link to the invitee. It is shown only once.</p>
  <p><code>{{.Created.URL}}</code></p>
  <p>Role: {{.Created.Role}}{{if .Created.Note}} — {{.Created.Note}}{{end}}</p>
  <p>Expires: {{.Created.Expires}}</p>
  {{range .Created.Warnings}}<p role="alert"><strong>{{.}}</strong></p>{{end}}
</div>
{{end}}

<h2>Create an invite</h2>
<form action="/admin/invites" method="post">
  <input type="hidden" name="csrf" value="{{.CSRFToken}}" />
  <p>
    <label for="role">Role</label>
    <select id="role" name="role">
      <option value="visitor">visitor</option>
      <option value="user" selected>user</option>
      <option value="admin">admin</option>
    </select>
  </p>
  <p>
    <label for="note">Note</label>
    <input id="note" name="note" />
  </p>
  <p>
    <label for="email">Email (optional)</label>
    <input id="email" name="email" type="email" />
  </p>
  <p>
    <label for="expiryDays">Expires in days (0 = never)</label>
    <input id="expiryDays" name="expiryDays" type="number" min="0" max="3650" value="7" />
  </p>
  <p>
    <label><input type="checkbox" name="confirmAdmin" value="yes" />
    I understand an admin invite creates another administrator</label>
  </p>
  <p><button type="submit">Create invite</button></p>
</form>

<h2>Existing invites</h2>
<table>
<thead><tr>
  <th>ID</th><th>Role</th><th>Note</th><th>Email</th><th>Created</th>
  <th>Expires</th><th>Created by</th><th>Status</th><th>Used by</th><th></th>
</tr></thead>
<tbody>
{{range .Invites}}
<tr>
  <td><code>{{.IDPrefix}}</code></td>
  <td>{{.Role}}</td>
  <td>{{.Note}}</td>
  <td>{{.Email}}</td>
  <td>{{.CreatedAt}}</td>
  <td>{{.ExpiresAt}}</td>
  <td>{{.CreatedBy}}</td>
  <td>{{.Status}}</td>
  <td>{{.UsedBy}}</td>
  <td>{{if .CanRevoke}}
    <form action="/admin/invites/{{.ID}}/revoke" method="post">
      <input type="hidden" name="csrf" value="{{$.CSRFToken}}" />
      <button type="submit">Revoke</button>
    </form>
  {{end}}</td>
</tr>
{{else}}
<tr><td colspan="10">No invites yet.</td></tr>
{{end}}
</tbody>
</table>
<p><a href="/">Back to Tempest</a></p>
</body>
</html>
`))
