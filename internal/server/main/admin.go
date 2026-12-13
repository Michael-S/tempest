package servermain

import (
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

const (
	// adminUsersPageSize is how many accounts one /admin/users page shows.
	adminUsersPageSize = 25

	// adminAuditDefaultLimit and adminAuditMaxLimit bound GET /admin/audit.
	adminAuditDefaultLimit = 100
	adminAuditMaxLimit     = 1000
)

// writeAudit appends an audit row inside the caller's transaction, so the
// mutation and its audit trail commit (or roll back) together. Every
// state-changing admin endpoint goes through it; M3-07c's settings/app pages
// use the same helper.
func (s *server) writeAudit(tx database.Tx, actor types.AccountID, action, target, detail string) error {
	return tx.WriteAudit(database.AuditEntry{
		At:     time.Now(),
		Actor:  actor,
		Action: action,
		Target: target,
		Detail: detail,
	})
}

// Audit action names. The values are stored in auditLog.action and are what
// operators filter on, so keep them stable.
const (
	auditActionRole    = "user.role"
	auditActionDisable = "user.disable"
	auditActionEnable  = "user.enable"
	auditActionDelete  = "user.delete"
	auditActionInvites = "invite.create"
	auditActionRevoke  = "invite.revoke"

	// M3-07c surfaces.
	auditActionAppUninstall = "app.uninstall"
	auditActionSetting      = "setting.update"
	auditActionSMTPTest     = "smtp.test"
)

type adminUserRow struct {
	ID          string
	DisplayName string
	Handle      string
	Email       string
	Role        string
	Disabled    bool
	IsSelf      bool
}

func adminRow(a database.AccountSummary, actor types.AccountID) adminUserRow {
	email := a.Email
	if email == "" {
		email = "—"
	}
	handle := a.Handle
	if handle == "" {
		handle = "—"
	}
	return adminUserRow{
		ID:          string(a.ID),
		DisplayName: a.DisplayName,
		Handle:      handle,
		Email:       email,
		Role:        string(a.Role),
		Disabled:    a.Disabled,
		IsSelf:      a.ID == actor,
	}
}

// handleAdminHome implements GET /admin: the dashboard that links the admin
// surfaces. It is deliberately plain HTML; the admin pages must work without
// the wasm shell bundle.
func (s *server) handleAdminHome(w http.ResponseWriter, req *http.Request) {
	_, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	accounts, total, err := s.listAccounts("", 0, 0)
	if err != nil {
		s.log.Error("admin home: listing accounts", "error", err)
		http.Error(w, "could not load the admin page", http.StatusInternalServerError)
		return
	}
	admins, disabled := 0, 0
	for _, a := range accounts {
		if a.Role.Encompasses(types.RoleAdmin) {
			admins++
		}
		if a.Disabled {
			disabled++
		}
	}
	renderHTML(w, http.StatusOK, adminHomeTmpl, adminHomeData{
		Accounts: total,
		Admins:   admins,
		Disabled: disabled,
	})
}

type adminHomeData struct {
	Accounts int
	Admins   int
	Disabled int
}

// listAccounts wraps database.ListAccounts in its own short-lived transaction.
// It returns before the caller renders, so no read transaction is open while a
// page handler asks for a CSRF token (which may write).
func (s *server) listAccounts(query string, limit, offset int) ([]database.AccountSummary, int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	return tx.ListAccounts(query, limit, offset)
}

// handleAdminUsers implements GET /admin/users?q=&page=.
func (s *server) handleAdminUsers(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	query := strings.TrimSpace(req.URL.Query().Get("q"))
	page := 1
	if raw := req.URL.Query().Get("page"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			http.Error(w, "page must be a positive integer", http.StatusBadRequest)
			return
		}
		page = n
	}

	accounts, total, err := s.listAccounts(query, adminUsersPageSize, (page-1)*adminUsersPageSize)
	if err != nil {
		s.log.Error("admin users: listing accounts", "error", err)
		http.Error(w, "could not list users", http.StatusInternalServerError)
		return
	}
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin users: reading CSRF token", "error", err)
		http.Error(w, "could not load the user page", http.StatusInternalServerError)
		return
	}
	pages := (total + adminUsersPageSize - 1) / adminUsersPageSize
	if pages < 1 {
		pages = 1
	}
	data := adminUsersData{
		CSRFToken: csrfToken,
		Query:     query,
		Page:      page,
		Pages:     pages,
		Total:     total,
		HasPrev:   page > 1,
		HasNext:   page < pages,
		PrevPage:  page - 1,
		NextPage:  page + 1,
	}
	data.Users = make([]adminUserRow, 0, len(accounts))
	for _, a := range accounts {
		data.Users = append(data.Users, adminRow(a, actor))
	}
	renderHTML(w, http.StatusOK, adminUsersTmpl, data)
}

type adminUsersData struct {
	CSRFToken string
	Query     string
	Page      int
	Pages     int
	PrevPage  int
	NextPage  int
	HasPrev   bool
	HasNext   bool
	Total     int
	Users     []adminUserRow
}

// adminTarget resolves the path's user id and reports it unless it is the
// caller. Acting on one's own account is refused everywhere: a self-demotion
// or self-delete locks the last admin out of the server.
func (s *server) adminTarget(w http.ResponseWriter, req *http.Request, actor types.AccountID) (types.AccountID, bool) {
	target := types.AccountID(mux.Vars(req)["id"])
	if target == actor {
		http.Error(w, "an admin cannot change or delete their own account",
			http.StatusBadRequest)
		return "", false
	}
	if target == "" {
		http.Error(w, "missing user id", http.StatusBadRequest)
		return "", false
	}
	return target, true
}

// handleAdminSetRole implements POST /admin/users/{id}/role.
func (s *server) handleAdminSetRole(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	target, ok := s.adminTarget(w, req, actor)
	if !ok {
		return
	}
	role := types.Role(strings.TrimSpace(req.FormValue("role")))
	if !role.IsValid() {
		http.Error(w, "invalid role", http.StatusBadRequest)
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin role: beginning transaction", "error", err)
		http.Error(w, "could not change the role", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	oldRole, err := tx.AccountRole(target)
	if errors.Is(err, database.ErrNoSuchAccount) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("admin role: reading current role", "error", err)
		http.Error(w, "could not change the role", http.StatusInternalServerError)
		return
	}
	if oldRole != role {
		if err := tx.SetAccountRole(target, role); err != nil {
			s.log.Error("admin role: setting", "error", err)
			http.Error(w, "could not change the role", http.StatusInternalServerError)
			return
		}
		if err := s.writeAudit(tx, actor, auditActionRole, string(target),
			"from="+string(oldRole)+" to="+string(role)); err != nil {
			s.log.Error("admin role: audit", "error", err)
			http.Error(w, "could not change the role", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin role: commit", "error", err)
		http.Error(w, "could not change the role", http.StatusInternalServerError)
		return
	}
	s.redirectAdminUsers(w, req)
}

// handleAdminDisable implements POST /admin/users/{id}/disable. It revokes
// every session of the account in the same transaction, and marks them in the
// in-process validator after commit.
func (s *server) handleAdminDisable(w http.ResponseWriter, req *http.Request) {
	s.setAdminDisabled(w, req, true)
}

// handleAdminEnable implements POST /admin/users/{id}/enable: it clears
// accounts.disabledAt, so the user can log in again.
func (s *server) handleAdminEnable(w http.ResponseWriter, req *http.Request) {
	s.setAdminDisabled(w, req, false)
}

func (s *server) setAdminDisabled(w http.ResponseWriter, req *http.Request, disabled bool) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	target, ok := s.adminTarget(w, req, actor)
	if !ok {
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin disable: beginning transaction", "error", err)
		http.Error(w, "could not update the account", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.AccountRole(target); errors.Is(err, database.ErrNoSuchAccount) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	} else if err != nil {
		s.log.Error("admin disable: reading account", "error", err)
		http.Error(w, "could not update the account", http.StatusInternalServerError)
		return
	}
	sessionIDs, err := tx.AccountSessionIDs(target)
	if err != nil {
		s.log.Error("admin disable: listing sessions", "error", err)
		http.Error(w, "could not update the account", http.StatusInternalServerError)
		return
	}
	now := time.Now()
	if err := tx.SetAccountDisabled(target, disabled, now); err != nil {
		s.log.Error("admin disable: writing state", "error", err)
		http.Error(w, "could not update the account", http.StatusInternalServerError)
		return
	}
	action := auditActionDisable
	if !disabled {
		action = auditActionEnable
	}
	if disabled {
		// R3: a disabled user's sessions stop working immediately.
		if _, err := tx.RevokeAllSessions(target, "", now); err != nil {
			s.log.Error("admin disable: revoking sessions", "error", err)
			http.Error(w, "could not update the account", http.StatusInternalServerError)
			return
		}
	}
	if err := s.writeAudit(tx, actor, action, string(target), ""); err != nil {
		s.log.Error("admin disable: audit", "error", err)
		http.Error(w, "could not update the account", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin disable: commit", "error", err)
		http.Error(w, "could not update the account", http.StatusInternalServerError)
		return
	}
	if disabled {
		for _, id := range sessionIDs {
			s.sessionValidator.MarkRevoked(id)
		}
	}
	s.redirectAdminUsers(w, req)
}

// handleAdminDeleteForm implements GET /admin/users/{id}/delete: the
// confirmation page that offers "delete grains" vs "transfer to me".
func (s *server) handleAdminDeleteForm(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	target, ok := s.adminTarget(w, req, actor)
	if !ok {
		return
	}
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin delete form: reading CSRF token", "error", err)
		http.Error(w, "could not load the delete form", http.StatusInternalServerError)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin delete form: beginning transaction", "error", err)
		http.Error(w, "could not load the user", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	account, err := tx.AccountByID(target)
	if errors.Is(err, database.ErrNoSuchAccount) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("admin delete form: reading account", "error", err)
		http.Error(w, "could not load the user", http.StatusInternalServerError)
		return
	}
	grains, err := tx.GrainsOwnedBy(target)
	if err != nil {
		s.log.Error("admin delete form: listing grains", "error", err)
		http.Error(w, "could not load the user", http.StatusInternalServerError)
		return
	}
	s.renderAdminDelete(w, http.StatusOK, csrfToken, account, actor, len(grains))
}

// renderAdminDelete writes the confirmation page for deleting account. status
// is 200 for the GET form and 409 when a POST arrived without the required
// choice for a user that owns grains.
func (s *server) renderAdminDelete(
	w http.ResponseWriter,
	status int,
	csrfToken string,
	account database.AccountSummary,
	actor types.AccountID,
	grains int,
) {
	renderHTML(w, status, adminDeleteTmpl, adminDeleteData{
		CSRFToken: csrfToken,
		Target:    adminRow(account, actor),
		Grains:    grains,
	})
}

type adminDeleteData struct {
	CSRFToken string
	Target    adminUserRow
	Grains    int
}

// handleAdminDelete implements both DELETE /admin/users/{id} and
// POST /admin/users/{id}/delete. mode is "transfer" (grains go to the acting
// admin), "delete" (grains are purged with their data), or empty (only allowed
// when the user owns no grains; equivalent to "delete").
//
// Purges run before the account transaction: purgeGrain stops the container,
// waits for it, removes the directory and deletes the rows, each in its own
// transaction, so it cannot be part of the account transaction.
func (s *server) handleAdminDelete(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	target, ok := s.adminTarget(w, req, actor)
	if !ok {
		return
	}
	mode := strings.TrimSpace(req.FormValue("mode"))
	if mode != "" && mode != "delete" && mode != "transfer" {
		http.Error(w, "mode must be \"delete\" or \"transfer\"", http.StatusBadRequest)
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin delete: beginning transaction", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	account, err := tx.AccountByID(target)
	if errors.Is(err, database.ErrNoSuchAccount) {
		tx.Rollback()
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		tx.Rollback()
		s.log.Error("admin delete: reading account", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	grainIDs, err := tx.GrainsOwnedBy(target)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin delete: listing grains", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	sessionIDs, err := tx.AccountSessionIDs(target)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin delete: listing sessions", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	// Release the read transaction before purging or writing: SQLite (and
	// the purge's own transactions) cannot write behind an open reader.
	tx.Rollback()

	if len(grainIDs) > 0 && mode == "" {
		csrfToken, err := s.csrfToken(sess)
		if err != nil {
			s.log.Error("admin delete: reading CSRF token", "error", err)
			http.Error(w, "could not load the delete form", http.StatusInternalServerError)
			return
		}
		s.renderAdminDelete(w, http.StatusConflict, csrfToken, account, actor, len(grainIDs))
		return
	}
	if mode == "" {
		mode = "delete"
	}

	if mode == "delete" {
		for _, grainID := range grainIDs {
			if err := s.purgeGrain(grainID); err != nil {
				s.log.Error("admin delete: purging grain", "grain", grainID, "error", err)
				http.Error(w, "could not delete one of the user's grains; nothing else was deleted",
					http.StatusInternalServerError)
				return
			}
		}
	}

	tx, err = s.db.Begin()
	if err != nil {
		s.log.Error("admin delete: beginning transaction", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if mode == "transfer" {
		if _, err := tx.TransferGrains(target, actor); err != nil {
			s.log.Error("admin delete: transferring grains", "error", err)
			http.Error(w, "could not transfer the grains", http.StatusInternalServerError)
			return
		}
		// Ownership resolves permissions, but the shell lists what the
		// keyring holds; give the new owner an entry per grain.
		for _, grainID := range grainIDs {
			if err := tx.AccountKeyring(actor).AttachGrain(grainID, nil); err != nil {
				s.log.Error("admin delete: attaching grain to the new owner",
					"grain", grainID, "error", err)
				http.Error(w, "could not transfer the grains", http.StatusInternalServerError)
				return
			}
		}
	}
	if err := tx.DeleteAccount(target); err != nil {
		s.log.Error("admin delete: deleting account", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	detail := "mode=" + mode + " grains=" + strconv.Itoa(len(grainIDs))
	if err := s.writeAudit(tx, actor, auditActionDelete, string(target), detail); err != nil {
		s.log.Error("admin delete: audit", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin delete: commit", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	// The rows are gone; the validator may still hold a cached positive for
	// up to 30 s, so make the revocation authoritative in-process.
	for _, id := range sessionIDs {
		s.sessionValidator.MarkRevoked(id)
	}
	s.redirectAdminUsers(w, req)
}

// handleAdminAudit implements GET /admin/audit?limit=100.
func (s *server) handleAdminAudit(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	limit := adminAuditDefaultLimit
	if raw := req.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > adminAuditMaxLimit {
			http.Error(w, "limit must be between 1 and 1000", http.StatusBadRequest)
			return
		}
		limit = n
	}
	// Resolve the CSRF token first: it may write (a legacy session), and an
	// in-memory SQLite database gives every connection its own tables, so a
	// second transaction must not start while the read transaction below is
	// open.
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin audit: reading CSRF token", "error", err)
		http.Error(w, "could not load the audit log", http.StatusInternalServerError)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("admin audit: beginning transaction", "error", err)
		http.Error(w, "could not load the audit log", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	entries, err := tx.ListAudit(limit)
	if err != nil {
		s.log.Error("admin audit: listing", "error", err)
		http.Error(w, "could not load the audit log", http.StatusInternalServerError)
		return
	}
	rows := make([]adminAuditRow, 0, len(entries))
	for _, e := range entries {
		actor := string(e.Actor)
		if actor == "" {
			actor = "—"
		}
		rows = append(rows, adminAuditRow{
			At:     e.At.UTC().Format(time.RFC3339),
			Actor:  actor,
			Action: e.Action,
			Target: e.Target,
			Detail: e.Detail,
		})
	}
	renderHTML(w, http.StatusOK, adminAuditTmpl, adminAuditData{
		CSRFToken: csrfToken,
		Limit:     limit,
		Rows:      rows,
	})
}

type adminAuditData struct {
	CSRFToken string
	Limit     int
	Rows      []adminAuditRow
}

type adminAuditRow struct {
	At     string
	Actor  string
	Action string
	Target string
	Detail string
}

// redirectAdminUsers sends the browser back to the listing after a form POST.
// Hidden form fields could carry the previous query/page, but every action is
// looked up by id, so returning to the unfiltered list is never ambiguous.
func (s *server) redirectAdminUsers(w http.ResponseWriter, req *http.Request) {
	http.Redirect(w, req, "/admin/users", http.StatusSeeOther)
}

var adminHomeTmpl = template.Must(template.New("admin-home").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Administration</title>
</head>
<body>
<h1>Administration</h1>
<p>{{.Accounts}} account(s): {{.Admins}} admin(s), {{.Disabled}} disabled.</p>
<ul>
  <li><a href="/admin/users">Users</a> — list, search, change roles, disable, delete.</li>
  <li><a href="/admin/invites">Invites</a> — create and revoke signup links.</li>
  <li><a href="/admin/apps">Apps</a> — installed packages, grains and uninstall.</li>
  <li><a href="/admin/orgs">Organizations</a> — domains, branding and outside-collaboration policy.</li>
  <li><a href="/admin/settings">Settings</a> — effective configuration, live edits, SMTP test.</li>
  <li><a href="/admin/audit">Audit log</a> — every administrative change.</li>
</ul>
<p><a href="/">Back to Tempest</a></p>
</body>
</html>
`))

var adminUsersTmpl = template.Must(template.New("admin-users").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Users</title>
</head>
<body>
<h1>Users</h1>
<p><a href="/admin">Administration</a></p>
<form action="/admin/users" method="get">
  <p>
    <label for="q">Search</label>
    <input id="q" name="q" value="{{.Query}}" />
    <button type="submit">Search</button>
  </p>
</form>
<p>{{.Total}} account(s); page {{.Page}} of {{.Pages}}.
{{if .HasPrev}}<a href="/admin/users?q={{.Query}}&amp;page={{.PrevPage}}">Previous</a>{{end}}
{{if .HasNext}}<a href="/admin/users?q={{.Query}}&amp;page={{.NextPage}}">Next</a>{{end}}
</p>
<table>
<thead><tr>
  <th>ID</th><th>Name</th><th>Handle</th><th>Email</th><th>Role</th>
  <th>Status</th><th>Actions</th>
</tr></thead>
<tbody>
{{range .Users}}
<tr>
  <td><code>{{.ID}}</code></td>
  <td>{{.DisplayName}}</td>
  <td>{{.Handle}}</td>
  <td>{{.Email}}</td>
  <td>{{.Role}}</td>
  <td>{{if .Disabled}}disabled{{else}}active{{end}}{{if .IsSelf}} (you){{end}}</td>
  <td>
    <form action="/admin/users/{{.ID}}/role" method="post">
      <input type="hidden" name="csrf" value="{{$.CSRFToken}}" />
      <select name="role">
        <option value="visitor" {{if eq .Role "visitor"}}selected{{end}}>visitor</option>
        <option value="user" {{if eq .Role "user"}}selected{{end}}>user</option>
        <option value="admin" {{if eq .Role "admin"}}selected{{end}}>admin</option>
      </select>
      <button type="submit">Set role</button>
    </form>
    {{if .Disabled}}
    <form action="/admin/users/{{.ID}}/enable" method="post">
      <input type="hidden" name="csrf" value="{{$.CSRFToken}}" />
      <button type="submit">Enable</button>
    </form>
    {{else}}
    <form action="/admin/users/{{.ID}}/disable" method="post">
      <input type="hidden" name="csrf" value="{{$.CSRFToken}}" />
      <button type="submit">Disable</button>
    </form>
    {{end}}
    <a href="/admin/users/{{.ID}}/delete">Delete…</a>
  </td>
</tr>
{{else}}
<tr><td colspan="7">No accounts match.</td></tr>
{{end}}
</tbody>
</table>
</body>
</html>
`))

var adminDeleteTmpl = template.Must(template.New("admin-delete").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Delete user</title>
</head>
<body>
<h1>Delete {{.Target.DisplayName}}</h1>
<p>Account <code>{{.Target.ID}}</code> owns {{.Grains}} grain(s).</p>
<p>Deleting the account also removes its credentials, sessions and keyring
entries. Grains must be transferred or deleted first.</p>
<form action="/admin/users/{{.Target.ID}}/delete" method="post">
  <input type="hidden" name="csrf" value="{{.CSRFToken}}" />
  {{if .Grains}}
  <p>
    <button type="submit" name="mode" value="transfer">Transfer grains to me, then delete the account</button>
  </p>
  <p>
    <button type="submit" name="mode" value="delete">Delete the grains too, then delete the account</button>
  </p>
  {{else}}
  <p>
    <button type="submit" name="mode" value="delete">Delete the account</button>
  </p>
  {{end}}
</form>
<p><a href="/admin/users">Cancel</a></p>
</body>
</html>
`))

var adminAuditTmpl = template.Must(template.New("admin-audit").Parse(`<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Audit log</title>
</head>
<body>
<h1>Audit log</h1>
<p><a href="/admin">Administration</a> — newest {{.Limit}} entries.</p>
<table>
<thead><tr><th>Time</th><th>Actor</th><th>Action</th><th>Target</th><th>Detail</th></tr></thead>
<tbody>
{{range .Rows}}
<tr>
  <td>{{.At}}</td>
  <td><code>{{.Actor}}</code></td>
  <td>{{.Action}}</td>
  <td><code>{{.Target}}</code></td>
  <td>{{.Detail}}</td>
</tr>
{{else}}
<tr><td colspan="5">No entries yet.</td></tr>
{{end}}
</tbody>
</table>
</body>
</html>
`))
