package servermain

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg" // registers the JPEG decoder for image.Decode
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/mux"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder for image.Decode

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

const (
	// orgLogoMaxBytes and orgSplashMaxBytes bound the uploaded originals.
	orgLogoMaxBytes   = 1 << 20
	orgSplashMaxBytes = 4 << 20

	// orgMaxPixels rejects decompression bombs; the same idea as avatars.
	orgMaxPixels = 40_000_000

	// Uploaded images are downscaled to fit these boxes and re-encoded as
	// PNG, so the served type is always image/png and SVG (an XSS vector on a
	// same-origin page) can never be stored.
	orgLogoMaxW, orgLogoMaxH     = 512, 512
	orgSplashMaxW, orgSplashMaxH = 1600, 800

	orgMaxNameLen   = 128
	orgMaxDomainLen = 253
)

// orgsDir is a variable so tests can point it at a temporary directory.
var orgsDir = config.OrgsDir

// Audit actions for organization administration. Like the other action names
// these values are stored in auditLog and must stay stable.
const (
	auditActionOrgCreate       = "org.create"
	auditActionOrgUpdate       = "org.update"
	auditActionOrgDelete       = "org.delete"
	auditActionOrgMemberRemove = "org.member.remove"
	auditActionOrgMemberReadd  = "org.member.readd"
	auditActionOrgBranding     = "org.branding"
	// M17-25: server-admin designation and removal of organization admins.
	auditActionOrgAdminAdd    = "org.admin.add"
	auditActionOrgAdminRemove = "org.admin.remove"
)

// writeOrgAudit appends an organization-scoped audit row inside the caller's
// transaction. The organization id goes in auditLog.orgId as well as the
// detail, so an org admin's audit view can be filtered to their orgs and the
// row still records the scope in its actor/org/action triple.
func (s *server) writeOrgAudit(tx database.Tx, actor types.AccountID, orgID, action, target, detail string) error {
	return tx.WriteAudit(database.AuditEntry{
		At:     time.Now(),
		Actor:  actor,
		OrgID:  orgID,
		Action: action,
		Target: target,
		Detail: detail,
	})
}

// canAdminOrg reports whether accountID may administer orgID: either a server
// admin or a designated organization admin of that organization (M17-25). It
// is the shared predicate every org route uses; it reads both facts from the
// database on the caller's transaction, never from a client flag.
func canAdminOrg(tx database.Tx, accountID types.AccountID, orgID string) (bool, error) {
	err := authorizeAdmin(tx, accountID)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, ErrAdminRequired) {
		return false, err
	}
	return tx.IsOrgAdmin(orgID, accountID)
}

// callerIsServerAdmin reports whether accountID currently has the server-admin
// role, without failing for ordinary users.
func callerIsServerAdmin(tx database.Tx, accountID types.AccountID) (bool, error) {
	err := authorizeAdmin(tx, accountID)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrAdminRequired) {
		return false, nil
	}
	return false, err
}

// orgAdminScope is the resolved organization-administration scope of a
// request: a server admin sees every org, an org admin sees only the orgs they
// administer.
type orgAdminScope struct {
	isServerAdmin bool
	orgIDs        map[string]bool
	orgs          []database.Org
}

// requireOrgAdmin resolves the caller's session and allows either a server
// admin or an org admin of at least one organization (M17-25). Server-admin
// pages keep using requireAdmin; this guard is only for organization-scoped
// routes and the audit view.
func (s *server) requireOrgAdmin(w http.ResponseWriter, req *http.Request) (session.UserSession, types.AccountID, orgAdminScope, bool) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return sess, "", orgAdminScope{}, false
	}
	var scope orgAdminScope
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("org admin check: beginning transaction", "error", err)
		http.Error(w, "could not verify organization admin access", http.StatusInternalServerError)
		return sess, "", orgAdminScope{}, false
	}
	defer tx.Rollback()
	isServerAdmin, err := callerIsServerAdmin(tx, accountID)
	if err != nil {
		s.log.Error("org admin check: reading role", "error", err)
		http.Error(w, "could not verify organization admin access", http.StatusInternalServerError)
		return sess, "", orgAdminScope{}, false
	}
	if isServerAdmin {
		scope.isServerAdmin = true
		return sess, accountID, scope, true
	}
	orgs, err := tx.OrgsAdministeredBy(accountID)
	if err != nil {
		s.log.Error("org admin check: listing organizations", "error", err)
		http.Error(w, "could not verify organization admin access", http.StatusInternalServerError)
		return sess, "", orgAdminScope{}, false
	}
	if len(orgs) == 0 {
		http.Error(w, "admin or organization admin access required", http.StatusForbidden)
		return sess, "", orgAdminScope{}, false
	}
	scope.orgs = orgs
	scope.orgIDs = make(map[string]bool, len(orgs))
	for _, o := range orgs {
		scope.orgIDs[o.ID] = true
	}
	return sess, accountID, scope, true
}

// authorizeOrgRoute checks that actor may administer orgID inside the given
// transaction and writes 403 when not. Handlers call it after resolving the
// org row, so every mutation re-checks the scope at write time.
func authorizeOrgRoute(tx database.Tx, actor types.AccountID, orgID string, w http.ResponseWriter) bool {
	allowed, err := canAdminOrg(tx, actor, orgID)
	if err != nil {
		http.Error(w, "could not verify organization admin access", http.StatusInternalServerError)
		return false
	}
	if !allowed {
		http.Error(w, "not an administrator of this organization", http.StatusForbidden)
		return false
	}
	return true
}

// validOrgID reports whether id is safe to use as one path component. Org ids
// are generated base64url, but the check keeps a crafted id from turning an
// image path into a traversal.
func validOrgID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// orgBrandingFile returns the absolute path of one branding image. The stored
// orgs.logoPath/splashPath is relative to orgsDir; the resolved path is
// re-validated so a corrupted row cannot escape the directory.
func orgBrandingFileAt(root, rel string) (string, bool) {
	rel = filepath.Clean(rel)
	if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(rel, "..") {
		return "", false
	}
	abs := filepath.Join(root, rel)
	if !strings.HasPrefix(abs, filepath.Clean(root)+string(os.PathSeparator)) {
		return "", false
	}
	return abs, true
}

func (s *server) orgBrandingFile(rel string) (string, bool) {
	return orgBrandingFileAt(s.orgsDir(), rel)
}

// normalizeOrgDomain trims and lower-cases an admin-entered domain and
// validates its shape. Sandstorm-style organizations are keyed on an exact
// domain (no wildcards, no subdomain suffixes), so this refuses anything that
// is not a bare DNS name.
func normalizeOrgDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	if domain == "" || len(domain) > orgMaxDomainLen {
		return "", fmt.Errorf("domain must be 1-%d characters", orgMaxDomainLen)
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") ||
		strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return "", errors.New("domain must be a dotted name such as example.com")
	}
	labels := strings.Split(domain, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 ||
			strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errors.New("domain has an invalid label")
		}
		for _, c := range label {
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return "", errors.New("domain may contain only letters, digits, dots and hyphens")
		}
	}
	return domain, nil
}

// validOrgURL accepts an empty string or an absolute http(s) URL. The terms
// and privacy links are rendered as anchors, so javascript: and data: must
// never pass.
func validOrgURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("URL must start with http:// or https://")
	}
	if len(raw) > 1024 {
		return "", errors.New("URL is too long")
	}
	return raw, nil
}

// orgBranding is the view of an organization used by public pages: the
// display data plus absolute URLs for the images, which are served by the
// /org/logo and /org/splash routes.
type orgBranding struct {
	Name       string
	LogoURL    string
	SplashURL  string
	TOSURL     string
	PrivacyURL string
}

func (s *server) brandingForOrg(org database.Org) *orgBranding {
	b := &orgBranding{
		Name:       org.Name,
		TOSURL:     org.TOSURL,
		PrivacyURL: org.PrivacyURL,
	}
	base := s.cfg.HTTP.BaseURL()
	if org.LogoPath != "" {
		b.LogoURL = base + "/org/logo?org=" + url.QueryEscape(org.ID)
	}
	if org.SplashPath != "" {
		b.SplashURL = base + "/org/splash?org=" + url.QueryEscape(org.ID)
	}
	return b
}

// resolveOrgInTx resolves an `org` hint (organization id or email domain)
// using an existing transaction. Reading through the caller's transaction
// matters: the signup handler already holds one, and the in-memory test
// database gives a second connection its own empty tables.
func resolveOrgInTx(tx database.Tx, hint string) (database.Org, bool) {
	hint = strings.TrimSpace(hint)
	if hint == "" {
		return database.Org{}, false
	}
	org, err := tx.OrgByID(hint)
	if errors.Is(err, database.ErrNoSuchOrg) {
		org, err = tx.OrgByDomain(hint)
	}
	if err != nil {
		return database.Org{}, false
	}
	return org, true
}

// resolveOrgHint is resolveOrgInTx in its own read transaction, for handlers
// that do not already hold one.
func (s *server) resolveOrgHint(hint string) (database.Org, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("org hint: beginning transaction", "error", err)
		return database.Org{}, false
	}
	defer tx.Rollback()
	return resolveOrgInTx(tx, hint)
}

// resolveOrg resolves the `org` query parameter of the public branding routes
// to an organization row.
func (s *server) resolveOrg(w http.ResponseWriter, req *http.Request) (database.Org, bool) {
	org, ok := s.resolveOrgHint(req.URL.Query().Get("org"))
	if !ok {
		http.NotFound(w, req)
	}
	return org, ok
}

// handleOrgLogo implements GET /org/logo?org=<id|domain>.
func (s *server) handleOrgLogo(w http.ResponseWriter, req *http.Request) {
	s.serveOrgBranding(w, req, "logo", func(o database.Org) string { return o.LogoPath })
}

// handleOrgSplash implements GET /org/splash?org=<id|domain>.
func (s *server) handleOrgSplash(w http.ResponseWriter, req *http.Request) {
	s.serveOrgBranding(w, req, "splash", func(o database.Org) string { return o.SplashPath })
}

// serveOrgBranding writes one stored image. The route is public on purpose:
// the signup and login pages are unauthenticated, and they are the surfaces
// that show branding.
func (s *server) serveOrgBranding(
	w http.ResponseWriter,
	req *http.Request,
	kind string,
	pathOf func(database.Org) string,
) {
	org, ok := s.resolveOrg(w, req)
	if !ok {
		return
	}
	rel := pathOf(org)
	if rel == "" {
		http.NotFound(w, req)
		return
	}
	abs, ok := s.orgBrandingFile(rel)
	if !ok {
		s.log.Error("org branding: refusing an invalid stored path",
			"org", org.ID, "kind", kind)
		http.NotFound(w, req)
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(data); err != nil {
		s.log.Debug("org branding: writing response body", "error", err)
	}
}

// Admin: list and create -----------------------------------------------------

type adminOrgRow struct {
	ID      string
	Name    string
	Domain  string
	Members int
	Policy  bool
	Logo    string
}

type adminOrgsData struct {
	CSRFToken string
	CanCreate bool
	Scoped    bool
	Orgs      []adminOrgRow
}

// handleAdminOrgs implements GET /admin/orgs. A server admin sees every
// organization and can create or delete them; an org admin sees only the
// organizations they administer (M17-25 R3).
func (s *server) handleAdminOrgs(w http.ResponseWriter, req *http.Request) {
	sess, _, scope, ok := s.requireOrgAdmin(w, req)
	if !ok {
		return
	}
	// Resolve the CSRF token first: it may write (a legacy session), and the
	// in-memory test database gives each connection its own tables.
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin orgs: reading CSRF token", "error", err)
		http.Error(w, "could not load the organizations page", http.StatusInternalServerError)
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin orgs: beginning transaction", "error", err)
		http.Error(w, "could not load the organizations page", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	var orgs []database.Org
	if scope.isServerAdmin {
		orgs, err = tx.Orgs()
	} else {
		orgs = scope.orgs
	}
	if err != nil {
		s.log.Error("admin orgs: listing", "error", err)
		http.Error(w, "could not load the organizations page", http.StatusInternalServerError)
		return
	}
	data := adminOrgsData{
		CSRFToken: csrfToken,
		CanCreate: scope.isServerAdmin,
		Scoped:    !scope.isServerAdmin,
	}
	for _, org := range orgs {
		members, err := tx.OrgMembers(org.ID)
		if err != nil {
			s.log.Error("admin orgs: listing members", "error", err, "org", org.ID)
			http.Error(w, "could not load the organizations page", http.StatusInternalServerError)
			return
		}
		live := 0
		for _, m := range members {
			if !m.Removed {
				live++
			}
		}
		logo := ""
		if org.LogoPath != "" {
			logo = s.cfg.HTTP.BaseURL() + "/org/logo?org=" + url.QueryEscape(org.ID)
		}
		data.Orgs = append(data.Orgs, adminOrgRow{
			ID:      org.ID,
			Name:    org.Name,
			Domain:  org.Domain,
			Members: live,
			Policy:  org.DisallowOutsideCollaboration,
			Logo:    logo,
		})
	}
	s.renderHTML(req, w, http.StatusOK, adminOrgsTmpl, data)
}

// handleAdminCreateOrg implements POST /admin/orgs.
func (s *server) handleAdminCreateOrg(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	name := strings.TrimSpace(req.FormValue("name"))
	if name == "" || len(name) > orgMaxNameLen {
		http.Error(w, "organization name is required and must be at most 128 characters",
			http.StatusBadRequest)
		return
	}
	domain, err := normalizeOrgDomain(req.FormValue("domain"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	org := database.Org{
		ID:        tokenutil.Gen128Base64(),
		Name:      name,
		Domain:    domain,
		CreatedAt: time.Now(),
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("create org: beginning transaction", "error", err)
		http.Error(w, "could not create the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if err := tx.CreateOrg(org); errors.Is(err, database.ErrOrgDomainTaken) {
		http.Error(w, "an organization with this domain already exists", http.StatusConflict)
		return
	} else if err != nil {
		s.log.Error("create org: inserting", "error", err)
		http.Error(w, "could not create the organization", http.StatusInternalServerError)
		return
	}
	if err := s.writeOrgAudit(tx, actor, org.ID, auditActionOrgCreate, org.ID,
		"org="+org.ID+" domain="+domain); err != nil {
		s.log.Error("create org: audit", "error", err)
		http.Error(w, "could not create the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("create org: commit", "error", err)
		http.Error(w, "could not create the organization", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/orgs/"+url.PathEscape(org.ID), http.StatusSeeOther)
}

// Admin: detail, update, membership, branding, delete ------------------------

type adminOrgMemberRow struct {
	ID          string
	DisplayName string
	Handle      string
	Email       string
	JoinedAt    string
	Removed     bool
}

type adminOrgAdminRow struct {
	ID          string
	DisplayName string
	Handle      string
	Email       string
}

type adminOrgData struct {
	CSRFToken       string
	Org             database.Org
	LogoURL         string
	SplashURL       string
	Members         []adminOrgMemberRow
	OrgAdmins       []adminOrgAdminRow
	PolicyOn        bool
	MemberCount     int
	CanEditIdentity bool
	IsServerAdmin   bool
}

// handleAdminOrg implements GET /admin/orgs/{id}. Server admins and org admins
// of this organization may load it; an org admin gets no identity/delete or
// org-admin-designation controls (M17-25 R2/R3).
func (s *server) handleAdminOrg(w http.ResponseWriter, req *http.Request) {
	sess, actor, _, ok := s.requireOrgAdmin(w, req)
	if !ok {
		return
	}
	id := mux.Vars(req)["id"]
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin org: reading CSRF token", "error", err)
		http.Error(w, "could not load the organization", http.StatusInternalServerError)
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin org: beginning transaction", "error", err)
		http.Error(w, "could not load the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	org, err := tx.OrgByID(id)
	if errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("admin org: reading", "error", err)
		http.Error(w, "could not load the organization", http.StatusInternalServerError)
		return
	}
	if !authorizeOrgRoute(tx, actor, org.ID, w) {
		return
	}
	isServerAdmin, err := callerIsServerAdmin(tx, actor)
	if err != nil {
		s.log.Error("admin org: reading role", "error", err)
		http.Error(w, "could not load the organization", http.StatusInternalServerError)
		return
	}
	members, err := tx.OrgMembers(org.ID)
	if err != nil {
		s.log.Error("admin org: listing members", "error", err)
		http.Error(w, "could not load the organization", http.StatusInternalServerError)
		return
	}
	data := adminOrgData{
		CSRFToken:       csrfToken,
		Org:             org,
		PolicyOn:        org.DisallowOutsideCollaboration,
		CanEditIdentity: isServerAdmin,
		IsServerAdmin:   isServerAdmin,
	}
	if org.LogoPath != "" {
		data.LogoURL = s.cfg.HTTP.BaseURL() + "/org/logo?org=" + url.QueryEscape(org.ID)
	}
	if org.SplashPath != "" {
		data.SplashURL = s.cfg.HTTP.BaseURL() + "/org/splash?org=" + url.QueryEscape(org.ID)
	}
	for _, m := range members {
		if !m.Removed {
			data.MemberCount++
		}
		handle := m.Account.Handle
		if handle == "" {
			handle = "—"
		}
		email := m.Account.Email
		if email == "" {
			email = "—"
		}
		data.Members = append(data.Members, adminOrgMemberRow{
			ID:          string(m.Account.ID),
			DisplayName: m.Account.DisplayName,
			Handle:      handle,
			Email:       email,
			JoinedAt:    m.JoinedAt.UTC().Format(time.RFC3339),
			Removed:     m.Removed,
		})
	}
	if isServerAdmin {
		admins, err := tx.OrgAdmins(org.ID)
		if err != nil {
			s.log.Error("admin org: listing admins", "error", err)
			http.Error(w, "could not load the organization", http.StatusInternalServerError)
			return
		}
		for _, a := range admins {
			handle := a.Account.Handle
			if handle == "" {
				handle = "—"
			}
			email := a.Account.Email
			if email == "" {
				email = "—"
			}
			data.OrgAdmins = append(data.OrgAdmins, adminOrgAdminRow{
				ID:          string(a.Account.ID),
				DisplayName: a.Account.DisplayName,
				Handle:      handle,
				Email:       email,
			})
		}
	}
	s.renderHTML(req, w, http.StatusOK, adminOrgTmpl, data)
}

// handleAdminUpdateOrg implements POST /admin/orgs/{id}. An org admin may edit
// the organization's terms/privacy links and outside-collaboration policy;
// name and domain changes remain server-admin only (M17-25 R2/R3).
func (s *server) handleAdminUpdateOrg(w http.ResponseWriter, req *http.Request) {
	sess, actor, _, ok := s.requireOrgAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	id := mux.Vars(req)["id"]
	tosURL, err := validOrgURL(req.FormValue("tosUrl"))
	if err != nil {
		http.Error(w, "terms of service: "+err.Error(), http.StatusBadRequest)
		return
	}
	privacyURL, err := validOrgURL(req.FormValue("privacyUrl"))
	if err != nil {
		http.Error(w, "privacy policy: "+err.Error(), http.StatusBadRequest)
		return
	}
	policy := req.FormValue("disallowOutsideCollaboration") == "on"

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("update org: beginning transaction", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	existing, err := tx.OrgByID(id)
	if errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.Error("update org: reading", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if !authorizeOrgRoute(tx, actor, existing.ID, w) {
		return
	}
	isServerAdmin, err := callerIsServerAdmin(tx, actor)
	if err != nil {
		s.log.Error("update org: reading role", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	name, domain := existing.Name, existing.Domain
	if isServerAdmin {
		name = strings.TrimSpace(req.FormValue("name"))
		if name == "" || len(name) > orgMaxNameLen {
			http.Error(w, "organization name is required and must be at most 128 characters",
				http.StatusBadRequest)
			return
		}
		domain, err = normalizeOrgDomain(req.FormValue("domain"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if err := tx.UpdateOrg(database.Org{
		ID:                           id,
		Name:                         name,
		Domain:                       domain,
		TOSURL:                       tosURL,
		PrivacyURL:                   privacyURL,
		DisallowOutsideCollaboration: policy,
	}); errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	} else if errors.Is(err, database.ErrOrgDomainTaken) {
		http.Error(w, "an organization with this domain already exists", http.StatusConflict)
		return
	} else if err != nil {
		s.log.Error("update org: writing", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	detail := fmt.Sprintf("org=%s domain=%s policy=%t", id, domain, policy)
	if err := s.writeOrgAudit(tx, actor, id, auditActionOrgUpdate, id, detail); err != nil {
		s.log.Error("update org: audit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("update org: commit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/orgs/"+url.PathEscape(id), http.StatusSeeOther)
}

// handleAdminOrgBranding implements POST /admin/orgs/{id}/logo and
// POST /admin/orgs/{id}/splash. The body is a multipart form with one `image`
// field; the image is re-encoded as PNG and stored under orgsDir.
func (s *server) handleAdminOrgBranding(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		sess, actor, _, ok := s.requireOrgAdmin(w, req)
		if !ok {
			return
		}
		if !s.checkCSRF(w, req, sess) {
			return
		}
		id := mux.Vars(req)["id"]
		maxBytes := orgLogoMaxBytes
		maxW, maxH := orgLogoMaxW, orgLogoMaxH
		if kind == "splash" {
			maxBytes = orgSplashMaxBytes
			maxW, maxH = orgSplashMaxW, orgSplashMaxH
		}
		req.Body = http.MaxBytesReader(w, req.Body, int64(maxBytes)+(256<<10))
		if err := req.ParseMultipartForm(int64(maxBytes)); err != nil { //nolint:gosec // body is bounded by MaxBytesReader above
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "image is too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "could not read the image upload", http.StatusBadRequest)
			return
		}
		file, _, err := req.FormFile("image")
		if err != nil {
			http.Error(w, "an image file is required", http.StatusBadRequest)
			return
		}
		defer func() { _ = file.Close() }()
		data, err := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
		if err != nil {
			http.Error(w, "could not read the image upload", http.StatusBadRequest)
			return
		}
		if len(data) > maxBytes {
			http.Error(w, "image is too large", http.StatusRequestEntityTooLarge)
			return
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 ||
			cfg.Width*cfg.Height > orgMaxPixels {
			http.Error(w, "unsupported or oversized image; use PNG, JPEG or WebP",
				http.StatusBadRequest)
			return
		}
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			http.Error(w, "could not decode the image; use PNG, JPEG or WebP",
				http.StatusBadRequest)
			return
		}

		tx, err := s.db.BeginWriteTx(req.Context())
		if err != nil {
			s.log.Error("org branding: beginning transaction", "error", err)
			http.Error(w, "could not save the image", http.StatusInternalServerError)
			return
		}
		defer tx.Rollback()
		if _, err := tx.OrgByID(id); errors.Is(err, database.ErrNoSuchOrg) {
			http.Error(w, "no such organization", http.StatusNotFound)
			return
		} else if err != nil {
			s.log.Error("org branding: reading org", "error", err)
			http.Error(w, "could not save the image", http.StatusInternalServerError)
			return
		}
		if !authorizeOrgRoute(tx, actor, id, w) {
			return
		}

		rel := filepath.Join(id, kind+".png")
		if err := s.writeOrgImage(rel, fitImage(img, maxW, maxH)); err != nil {
			s.log.Error("org branding: writing image", "error", err, "kind", kind)
			http.Error(w, "could not save the image", http.StatusInternalServerError)
			return
		}
		if kind == "logo" {
			err = tx.SetOrgLogo(id, rel)
		} else {
			err = tx.SetOrgSplash(id, rel)
		}
		if err != nil {
			s.log.Error("org branding: recording path", "error", err, "kind", kind)
			http.Error(w, "could not save the image", http.StatusInternalServerError)
			return
		}
		if err := s.writeOrgAudit(tx, actor, id, auditActionOrgBranding, id, "org="+id+" kind="+kind); err != nil {
			s.log.Error("org branding: audit", "error", err)
			http.Error(w, "could not save the image", http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(); err != nil {
			s.log.Error("org branding: commit", "error", err)
			http.Error(w, "could not save the image", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, req, "/admin/orgs/"+url.PathEscape(id), http.StatusSeeOther)
	}
}

// handleAdminRemoveOrgMember implements
// POST /admin/orgs/{id}/members/{accountId}/remove.
func (s *server) handleAdminRemoveOrgMember(w http.ResponseWriter, req *http.Request) {
	sess, actor, _, ok := s.requireOrgAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	orgID := mux.Vars(req)["id"]
	accountID := types.AccountID(mux.Vars(req)["accountId"])
	if accountID == "" {
		http.Error(w, "missing account id", http.StatusBadRequest)
		return
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("remove org member: beginning transaction", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.OrgByID(orgID); errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	} else if err != nil {
		s.log.Error("remove org member: reading org", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if !authorizeOrgRoute(tx, actor, orgID, w) {
		return
	}
	removed, err := tx.RemoveOrgMember(orgID, accountID, time.Now())
	if err != nil {
		s.log.Error("remove org member: writing", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if !removed {
		http.Error(w, "not a current member of this organization", http.StatusNotFound)
		return
	}
	if err := s.writeOrgAudit(tx, actor, orgID, auditActionOrgMemberRemove,
		string(accountID), "org="+orgID); err != nil {
		s.log.Error("remove org member: audit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("remove org member: commit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/orgs/"+url.PathEscape(orgID), http.StatusSeeOther)
}

// handleAdminReaddOrgMember implements
// POST /admin/orgs/{id}/members/{accountId}/readd (M17-25 R3/R4). It clears
// the removed marker only while the account still has a verified login email
// at the organization's domain, so membership stays derived from verified
// email and an org admin cannot manually add an unverified address.
func (s *server) handleAdminReaddOrgMember(w http.ResponseWriter, req *http.Request) {
	sess, actor, _, ok := s.requireOrgAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	orgID := mux.Vars(req)["id"]
	accountID := types.AccountID(mux.Vars(req)["accountId"])
	if accountID == "" {
		http.Error(w, "missing account id", http.StatusBadRequest)
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("readd org member: beginning transaction", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.OrgByID(orgID); errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	} else if err != nil {
		s.log.Error("readd org member: reading org", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if !authorizeOrgRoute(tx, actor, orgID, w) {
		return
	}
	readded, err := tx.ReaddOrgMember(orgID, accountID)
	if errors.Is(err, database.ErrOrgMemberNotVerified) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		s.log.Error("readd org member: writing", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if !readded {
		http.Error(w, "not a removed member of this organization", http.StatusNotFound)
		return
	}
	if err := s.writeOrgAudit(tx, actor, orgID, auditActionOrgMemberReadd,
		string(accountID), "org="+orgID); err != nil {
		s.log.Error("readd org member: audit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("readd org member: commit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/orgs/"+url.PathEscape(orgID), http.StatusSeeOther)
}

// handleAdminAddOrgAdmin implements POST /admin/orgs/{id}/admins. Only a
// server admin may designate an organization admin (M17-25 R3).
func (s *server) handleAdminAddOrgAdmin(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	orgID := mux.Vars(req)["id"]
	accountID := types.AccountID(strings.TrimSpace(req.FormValue("accountId")))
	if accountID == "" {
		http.Error(w, "account id is required", http.StatusBadRequest)
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("add org admin: beginning transaction", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.OrgByID(orgID); errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	} else if err != nil {
		s.log.Error("add org admin: reading org", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if _, err := tx.AccountByID(accountID); errors.Is(err, database.ErrNoSuchAccount) {
		http.Error(w, "no such account", http.StatusNotFound)
		return
	} else if err != nil {
		s.log.Error("add org admin: reading account", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.AddOrgAdmin(orgID, accountID, time.Now()); err != nil {
		s.log.Error("add org admin: writing", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if err := s.writeOrgAudit(tx, actor, orgID, auditActionOrgAdminAdd,
		string(accountID), "org="+orgID); err != nil {
		s.log.Error("add org admin: audit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("add org admin: commit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/orgs/"+url.PathEscape(orgID), http.StatusSeeOther)
}

// handleAdminRemoveOrgAdmin implements
// POST /admin/orgs/{id}/admins/{accountId}/remove. It removes only the
// designation; the account and its grains are untouched (M17-25 R4).
func (s *server) handleAdminRemoveOrgAdmin(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	orgID := mux.Vars(req)["id"]
	accountID := types.AccountID(mux.Vars(req)["accountId"])
	if accountID == "" {
		http.Error(w, "missing account id", http.StatusBadRequest)
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("remove org admin: beginning transaction", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.OrgByID(orgID); errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	} else if err != nil {
		s.log.Error("remove org admin: reading org", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	removed, err := tx.RemoveOrgAdmin(orgID, accountID)
	if err != nil {
		s.log.Error("remove org admin: writing", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if !removed {
		http.Error(w, "not an organization admin of this organization", http.StatusNotFound)
		return
	}
	if err := s.writeOrgAudit(tx, actor, orgID, auditActionOrgAdminRemove,
		string(accountID), "org="+orgID); err != nil {
		s.log.Error("remove org admin: audit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("remove org admin: commit", "error", err)
		http.Error(w, "could not update the organization", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/orgs/"+url.PathEscape(orgID), http.StatusSeeOther)
}

// handleAdminDeleteOrg implements POST /admin/orgs/{id}/delete. Grains and
// grants are untouched: membership only constrains sharing.
func (s *server) handleAdminDeleteOrg(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	id := mux.Vars(req)["id"]
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("delete org: beginning transaction", "error", err)
		http.Error(w, "could not delete the organization", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.OrgByID(id); errors.Is(err, database.ErrNoSuchOrg) {
		http.Error(w, "no such organization", http.StatusNotFound)
		return
	} else if err != nil {
		s.log.Error("delete org: reading org", "error", err)
		http.Error(w, "could not delete the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.DeleteOrg(id); err != nil {
		s.log.Error("delete org: deleting", "error", err)
		http.Error(w, "could not delete the organization", http.StatusInternalServerError)
		return
	}
	if err := s.writeOrgAudit(tx, actor, id, auditActionOrgDelete, id, "org="+id); err != nil {
		s.log.Error("delete org: audit", "error", err)
		http.Error(w, "could not delete the organization", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("delete org: commit", "error", err)
		http.Error(w, "could not delete the organization", http.StatusInternalServerError)
		return
	}
	// The row is gone; removing the files is best effort (a stale directory
	// is harmless and easier to recover than a half-deleted org).
	if validOrgID(id) {
		if err := os.RemoveAll(filepath.Join(s.orgsDir(), id)); err != nil {
			s.log.Warn("delete org: removing branding files", "error", err, "org", id)
		}
	}
	http.Redirect(w, req, "/admin/orgs", http.StatusSeeOther)
}

// fitImage scales img down to fit maxW x maxH, preserving aspect ratio. It
// never enlarges: a small logo is served as uploaded.
func fitImage(img image.Image, maxW, maxH int) *image.RGBA {
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	scale := math.Min(float64(maxW)/float64(w), float64(maxH)/float64(h))
	if scale > 1 {
		scale = 1
	}
	tw := int(math.Round(float64(w) * scale))
	th := int(math.Round(float64(h) * scale))
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), img, bounds, draw.Over, nil)
	return dst
}

// writeOrgImage encodes img as PNG and writes it atomically beside the
// destination, so a concurrent GET sees either the old image or the new one.
func writeOrgImage(rel string, img image.Image) error {
	return writeOrgImageAt(orgsDir, rel, img)
}

func (s *server) writeOrgImage(rel string, img image.Image) error {
	return writeOrgImageAt(s.orgsDir(), rel, img)
}

func writeOrgImageAt(root, rel string, img image.Image) error {
	path, ok := orgBrandingFileAt(root, rel)
	if !ok {
		return fmt.Errorf("invalid branding path %q", rel)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".branding-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// backfillOrgMembership runs the startup membership pass (M3-08 R2). It is
// best effort: a failure is reported by the caller and retried on the next
// start; a user's next login also syncs their membership.
func backfillOrgMembership(db database.DB) (int, error) {
	tx, err := db.BeginWrite()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	added, err := tx.BackfillOrgMembership(time.Now())
	if err != nil {
		return added, err
	}
	if err := tx.Commit(); err != nil {
		return added, err
	}
	return added, nil
}

// signupBranding resolves the organization to show on the signup page: the
// invite's emailed domain first (a strong hint), then an explicit `org` query
// hint. It returns nil when neither identifies an organization. It reads
// through the caller's transaction.
func (s *server) signupBranding(tx database.Tx, req *http.Request, inviteEmail string) *orgBranding {
	if inviteEmail != "" {
		if org, err := tx.OrgByEmail(inviteEmail); err == nil {
			return s.brandingForOrg(org)
		}
	}
	if org, ok := resolveOrgInTx(tx, req.URL.Query().Get("org")); ok {
		return s.brandingForOrg(org)
	}
	return nil
}

type loginDevData struct {
	Branding   *orgBranding
	DemoBanner string
	DemoNotice string
}

var loginDevTmpl = parsePage("login-dev", templateSource("login-dev"))

// Templates -----------------------------------------------------------------

var adminOrgsTmpl = parsePage("admin-orgs", templateSource("admin-orgs"))

var adminOrgTmpl = parsePage("admin-org", templateSource("admin-org"))
