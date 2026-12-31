package servermain

import (
	"net/http"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// adminLDAPData is the /admin/ldap page: the configured LDAP status and every
// group-to-role mapping (M17-02 R5). A mapping to admin is shown as pending
// until an admin confirms it.
type adminLDAPData struct {
	CSRFToken          string
	Enabled            bool
	ProviderRegistered bool
	TLSMode            string
	Insecure           bool
	Mappings           []adminLDAPMappingRow
	Roles              []string
}

type adminLDAPMappingRow struct {
	Group       string
	Role        string
	Confirmed   bool
	Pending     bool
	ConfirmedAt string
}

// handleAdminLDAP implements GET /admin/ldap: the mapping editor.
func (s *server) handleAdminLDAP(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin ldap: reading CSRF token", "error", err)
		http.Error(w, "could not load the LDAP page", http.StatusInternalServerError)
		return
	}
	mappings, err := s.listGroupRoleMappings()
	if err != nil {
		s.log.Error("admin ldap: listing mappings", "error", err)
		http.Error(w, "could not load the LDAP page", http.StatusInternalServerError)
		return
	}
	rows := make([]adminLDAPMappingRow, 0, len(mappings))
	for _, m := range mappings {
		row := adminLDAPMappingRow{
			Group: m.Group,
			Role:  string(m.Role),
		}
		if m.Role == types.RoleAdmin {
			if m.ConfirmedAt != nil {
				row.Confirmed = true
				row.ConfirmedAt = m.ConfirmedAt.UTC().Format(time.RFC3339)
			} else {
				row.Pending = true
			}
		} else {
			row.Confirmed = true
		}
		rows = append(rows, row)
	}
	enabled := s.settings.GetBool("LDAP_ENABLED")
	tlsMode, insecure := s.ldapTLSMode()
	_, registered := s.authRegistry.Get(string(types.LDAPCredential))
	s.renderHTML(req, w, http.StatusOK, adminLDAPTmpl, adminLDAPData{
		CSRFToken:          csrfToken,
		Enabled:            enabled,
		ProviderRegistered: registered,
		TLSMode:            tlsMode,
		Insecure:           insecure,
		Mappings:           rows,
		Roles:              []string{string(types.RoleVisitor), string(types.RoleUser), string(types.RoleAdmin)},
	})
}

// ldapTLSMode describes the transport the settings select, for the admin
// page. It never exposes the bind password or any URL credential.
func (s *server) ldapTLSMode() (mode string, insecure bool) {
	raw := strings.TrimSpace(s.settings.GetString("LDAP_URL"))
	if raw == "" {
		return "not configured", false
	}
	switch {
	case strings.HasPrefix(strings.ToLower(raw), "ldaps://"):
		return "ldaps (TLS)", false
	case s.settings.GetBool("LDAP_STARTTLS"):
		return "StartTLS", false
	case s.settings.GetBool("LDAP_ALLOW_INSECURE"):
		return "plaintext (LDAP_ALLOW_INSECURE=true)", true
	default:
		return "plaintext (refused at startup)", false
	}
}

func (s *server) listGroupRoleMappings() ([]database.GroupRoleMapping, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return tx.GroupRoleMappings()
}

// handleAdminLDAPAdd implements POST /admin/ldap/mappings.
func (s *server) handleAdminLDAPAdd(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	group, role, ok := parseLDAPMappingForm(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin ldap: beginning transaction", "error", err)
		http.Error(w, "could not add the mapping", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	added, err := tx.AddGroupRoleMapping(group, role)
	if err != nil {
		s.log.Error("admin ldap: adding mapping", "error", err)
		http.Error(w, "could not add the mapping", http.StatusInternalServerError)
		return
	}
	if added {
		if err := s.writeAudit(tx, actor, auditActionLDAPMappingAdd, group,
			"role="+string(role)); err != nil {
			s.log.Error("admin ldap: audit", "error", err)
			http.Error(w, "could not add the mapping", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin ldap: commit", "error", err)
		http.Error(w, "could not add the mapping", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/ldap", http.StatusSeeOther)
}

// handleAdminLDAPDelete implements POST /admin/ldap/mappings/delete.
func (s *server) handleAdminLDAPDelete(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	group, role, ok := parseLDAPMappingForm(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin ldap: beginning transaction", "error", err)
		http.Error(w, "could not remove the mapping", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	removed, err := tx.DeleteGroupRoleMapping(group, role)
	if err != nil {
		s.log.Error("admin ldap: removing mapping", "error", err)
		http.Error(w, "could not remove the mapping", http.StatusInternalServerError)
		return
	}
	if removed {
		if err := s.writeAudit(tx, actor, auditActionLDAPMappingRemove, group,
			"role="+string(role)); err != nil {
			s.log.Error("admin ldap: audit", "error", err)
			http.Error(w, "could not remove the mapping", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin ldap: commit", "error", err)
		http.Error(w, "could not remove the mapping", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/ldap", http.StatusSeeOther)
}

// handleAdminLDAPConfirm implements POST /admin/ldap/mappings/confirm. It
// confirms one pending (group, admin) mapping; the confirmation and its audit
// row commit together.
func (s *server) handleAdminLDAPConfirm(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	group, role, ok := parseLDAPMappingForm(w, req)
	if !ok {
		return
	}
	if role != types.RoleAdmin {
		http.Error(w, "only admin mappings require confirmation", http.StatusBadRequest)
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin ldap: beginning transaction", "error", err)
		http.Error(w, "could not confirm the mapping", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	confirmed, err := tx.ConfirmGroupRoleMapping(group, role, actor, time.Now())
	if err != nil {
		s.log.Error("admin ldap: confirming mapping", "error", err)
		http.Error(w, "could not confirm the mapping", http.StatusInternalServerError)
		return
	}
	if !confirmed {
		http.Error(w, "no pending mapping to confirm", http.StatusConflict)
		return
	}
	if err := s.writeAudit(tx, actor, auditActionLDAPMappingConfirm, group,
		"role="+string(role)); err != nil {
		s.log.Error("admin ldap: audit", "error", err)
		http.Error(w, "could not confirm the mapping", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin ldap: commit", "error", err)
		http.Error(w, "could not confirm the mapping", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/ldap", http.StatusSeeOther)
}

// parseLDAPMappingForm reads and validates the group and role form fields.
// The group is a directory value (often a DN); it is stored and matched
// exactly, so only surrounding whitespace is trimmed and control characters
// are refused.
func parseLDAPMappingForm(w http.ResponseWriter, req *http.Request) (string, types.Role, bool) {
	group := strings.TrimSpace(req.FormValue("group"))
	role := types.Role(strings.TrimSpace(req.FormValue("role")))
	if group == "" || len(group) > 1024 {
		http.Error(w, "a group name is required (at most 1024 characters)", http.StatusBadRequest)
		return "", "", false
	}
	for _, r := range group {
		if r < 0x20 || r == 0x7f {
			http.Error(w, "the group name contains a control character", http.StatusBadRequest)
			return "", "", false
		}
	}
	if !role.IsValid() {
		http.Error(w, "invalid role", http.StatusBadRequest)
		return "", "", false
	}
	return group, role, true
}
