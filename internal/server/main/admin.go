package servermain

import (
	"errors"
	"net/http"
	"sort"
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
	// auditActionAppInstall records an admin install-by-URL (M6-01b). Its
	// target is the installed package id.
	auditActionAppInstall = "app.install"
	auditActionSetting    = "setting.update"
	auditActionSMTPTest   = "smtp.test"
	// auditActionIndexKey records a change to APP_INDEX_PUBLIC_KEY, the app
	// index trust root (M6-01a R6). The row carries old/new fingerprints,
	// never the key setting's full value.
	auditActionIndexKey = "index.key"
	// auditActionCapabilityRevoke records a grain owner revoking a saved
	// capability from the grain settings page (M8-02). Its target is the
	// grain id; the detail carries the hash prefix and folded label, never a
	// token.
	auditActionCapabilityRevoke = "capability.revoke"
	// auditActionCapabilityShare records SandstormApi.shareCap (M17-14). The
	// actor is the grain owner (the API has no user session); the target is
	// the grain id and the detail is the folded display title, never a
	// capability or token.
	auditActionCapabilityShare = "capability.share"

	// M6-03a: API token management. The target is the token's full hash hex
	// (never the plaintext token); the detail carries the label, delivery,
	// scope and expiry, never the token or its hash.
	auditActionAPITokenCreate = "apitoken.create"
	auditActionAPITokenRevoke = "apitoken.revoke"
	// auditActionAPITokenUse is M6-03b's sampled serving audit (every 100th
	// request per token, R6). The target is the token's full hash hex and the
	// detail is the request method and path, never the token or a header.
	auditActionAPITokenUse = "apitoken.use"
	// auditActionAPITokenDenied is M17-19's audit for a refused token request
	// (unknown/revoked/expired/out-of-scope token, disabled account, malformed
	// or disabled legacy form). Target is the token's full hash hex when the
	// presented token resolves and empty otherwise; detail is the folded
	// reason, method and path, never the token or a header.
	auditActionAPITokenDenied = "apitoken.denied"

	// M17-02: LDAP group-to-role mappings and directory-driven role changes.
	// The mapping actions carry the group in the target and the role in the
	// detail; ldap.role carries the account id in the target.
	auditActionLDAPMappingAdd     = "ldap.mapping.add"
	auditActionLDAPMappingRemove  = "ldap.mapping.remove"
	auditActionLDAPMappingConfirm = "ldap.mapping.confirm"
	auditActionLDAPRole           = "ldap.role"
	// SAML uses the same groupRoleMap mechanism as LDAP but records its own
	// role-change and configuration-failure actions (M17-03 R5).
	auditActionSAMLRole   = "saml.role"
	auditActionSAMLConfig = "saml.config"

	// M17-06: inbound-mail policy changes from /admin/mail. The target is the
	// setting name and the detail carries old/new values (never secrets, and
	// never message bodies or sender addresses).
	auditActionMailPolicy = "mail.policy"

	// M17-08: server-to-server grain transfers. Targets are transfer ids
	// (never tokens) or grain ids; details carry counts and host names only.
	auditActionTransferOutgoingCreate = "transfer.outgoing.create"
	auditActionTransferIncomingCreate = "transfer.incoming.create"
	auditActionTransferComplete       = "transfer.complete"
	auditActionTransferCancel         = "transfer.cancel"
	auditActionTransferBackup         = "transfer.backup"
	// auditActionTransferRetry records retrying failed grains of an incoming
	// transfer (M17-09); auditActionTransferPolicy records each changed
	// TRANSFERS_* setting on /admin/transfers.
	auditActionTransferRetry  = "transfer.retry"
	auditActionTransferPolicy = "transfer.policy"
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
	s.renderHTML(req, w, http.StatusOK, adminHomeTmpl, adminHomeData{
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
	s.renderHTML(req, w, http.StatusOK, adminUsersTmpl, data)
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

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin role: beginning transaction", "error", err)
		http.Error(w, "could not change the role", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	err = adminChangeRole(s, tx, actor, target, role)
	switch {
	case errors.Is(err, database.ErrNoSuchAccount):
		http.Error(w, "no such user", http.StatusNotFound)
		return
	case errors.Is(err, ErrInvalidRole):
		http.Error(w, "invalid role", http.StatusBadRequest)
		return
	case err != nil:
		s.log.Error("admin role: setting", "error", err)
		http.Error(w, "could not change the role", http.StatusInternalServerError)
		return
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

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin disable: beginning transaction", "error", err)
		http.Error(w, "could not update the account", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	sessionIDs, err := adminChangeDisabled(s, tx, actor, target, disabled, time.Now())
	if errors.Is(err, database.ErrNoSuchAccount) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("admin disable: updating account", "error", err)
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
		s.revokeCapabilities(capFilter{accountID: target})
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
	tx, err := s.db.BeginTx(req.Context())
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
	s.renderAdminDelete(req, w, http.StatusOK, csrfToken, account, actor, len(grains))
}

// renderAdminDelete writes the confirmation page for deleting account. status
// is 200 for the GET form and 409 when a POST arrived without the required
// choice for a user that owns grains.
func (s *server) renderAdminDelete(
	req *http.Request,
	w http.ResponseWriter,
	status int,
	csrfToken string,
	account database.AccountSummary,
	actor types.AccountID,
	grains int,
) {
	s.renderHTML(req, w, status, adminDeleteTmpl, adminDeleteData{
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

	// Read the account and its grains to decide whether the request needs
	// an explicit choice. The snapshot releases its transaction before any
	// purge or write; adminDeleteUser re-reads under its own transaction.
	grainIDs, _, err := s.adminDeleteSnapshot(target)
	if errors.Is(err, database.ErrNoSuchAccount) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("admin delete: reading account", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}

	if len(grainIDs) > 0 && mode == "" {
		// Resolve the CSRF token first: it may write (a legacy session), and
		// an in-memory SQLite database gives every connection its own
		// tables, so it must not run while the read transaction below is
		// open (same rule as handleAdminAudit).
		csrfToken, err := s.csrfToken(sess)
		if err != nil {
			s.log.Error("admin delete: reading CSRF token", "error", err)
			http.Error(w, "could not load the delete form", http.StatusInternalServerError)
			return
		}
		tx, err := s.db.BeginTx(req.Context())
		if err != nil {
			s.log.Error("admin delete: beginning transaction", "error", err)
			http.Error(w, "could not load the delete form", http.StatusInternalServerError)
			return
		}
		defer tx.Rollback()
		account, err := tx.AccountByID(target)
		if err != nil {
			s.log.Error("admin delete: reading account", "error", err)
			http.Error(w, "could not load the delete form", http.StatusInternalServerError)
			return
		}
		s.renderAdminDelete(req, w, http.StatusConflict, csrfToken, account, actor, len(grainIDs))
		return
	}

	_, _, err = s.adminDeleteUser(actor, target, mode != "transfer")
	if errors.Is(err, database.ErrNoSuchAccount) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("admin delete: deleting user", "error", err)
		http.Error(w, "could not delete the user", http.StatusInternalServerError)
		return
	}
	s.redirectAdminUsers(w, req)
}

// handleAdminAudit implements GET /admin/audit?limit=100. A server admin sees
// every row; an org admin sees only rows scoped to one of their organizations
// (M17-25 R2), so entries outside their org scope never appear.
func (s *server) handleAdminAudit(w http.ResponseWriter, req *http.Request) {
	sess, _, scope, ok := s.requireOrgAdmin(w, req)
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
	var orgIDs []string
	for id := range scope.orgIDs {
		orgIDs = append(orgIDs, id)
	}
	sort.Strings(orgIDs)
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin audit: beginning transaction", "error", err)
		http.Error(w, "could not load the audit log", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	var entries []database.AuditEntry
	if scope.isServerAdmin {
		entries, err = tx.ListAudit(limit)
	} else {
		entries, err = tx.ListAuditForOrgs(orgIDs, limit)
	}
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
	s.renderHTML(req, w, http.StatusOK, adminAuditTmpl, adminAuditData{
		CSRFToken:     csrfToken,
		Limit:         limit,
		Rows:          rows,
		IsServerAdmin: scope.isServerAdmin,
	})
}

type adminAuditData struct {
	CSRFToken     string
	Limit         int
	Rows          []adminAuditRow
	IsServerAdmin bool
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

var adminHomeTmpl = parsePage("admin-home", templateSource("admin-home"))

var adminLDAPTmpl = parsePage("admin-ldap", templateSource("admin-ldap"))

var adminUsersTmpl = parsePage("admin-users", templateSource("admin-users"))

var adminDeleteTmpl = parsePage("admin-delete", templateSource("admin-delete"))

var adminAuditTmpl = parsePage("admin-audit", templateSource("admin-audit"))
