package servermain

// Admin grain-transfer policy and diagnostics page (M17-09 R1/R4).
//
// GET /admin/transfers shows the live TRANSFERS_* policy, the server-wide
// active transfer counts and the recent failures (the newest failed per-grain
// rows plus failed transfers). It never shows a token, token hash or a peer
// URL with credentials. POST /admin/transfers changes the five live-editable
// settings in one transaction with one transfer.policy audit row per changed
// setting; no restart is required for any of them.

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
)

const (
	// adminTransferRecentFailures bounds the recent-failures lists.
	adminTransferRecentFailures = 20
)

type adminTransferFailureRow struct {
	TransferID string
	Direction  string
	Host       string
	Title      string
	GrainID    string
	Reason     string
	CreatedAt  string
}

type adminTransferFailedTransferRow struct {
	ID        string
	Direction string
	Host      string
	Error     string
	CreatedAt string
}

type adminTransfersData struct {
	CSRFToken string

	// Live policy values (the form's current contents).
	PolicyEnabled      bool
	PolicyAllowPrivate bool
	AllowedHosts       string
	MaxBytes           string
	MaxActive          string
	DefaultMaxBytes    string
	DefaultMaxActive   string
	NoRestartRequired  bool

	// Diagnostics.
	Offline         bool
	ActiveOutgoing  int
	ActiveIncoming  int
	ActiveTotal     int
	Failures        []adminTransferFailureRow
	FailedTransfers []adminTransferFailedTransferRow
}

// transferPeerHost returns only the host of a stored peer URL, never userinfo
// or a path, for display on the admin page.
func transferPeerHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

func adminTransferDirectionLabel(direction string) string {
	if direction == "outgoing" {
		return "outgoing"
	}
	return "incoming"
}

// handleAdminTransfers implements GET /admin/transfers.
func (s *server) handleAdminTransfers(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	// Resolve the CSRF token before any read transaction: minting a missing
	// token writes the session row.
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin transfers: reading CSRF token", "error", err)
		http.Error(w, "could not load the grain transfers page", http.StatusInternalServerError)
		return
	}

	now := time.Now()
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin transfers: beginning transaction", "error", err)
		http.Error(w, "could not load the grain transfers page", http.StatusInternalServerError)
		return
	}
	outgoing, incoming, err := tx.TransferActiveCounts(now)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin transfers: active counts", "error", err)
		http.Error(w, "could not load the grain transfers page", http.StatusInternalServerError)
		return
	}
	failedGrains, err := tx.RecentFailedTransferGrains(adminTransferRecentFailures)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin transfers: recent failed grains", "error", err)
		http.Error(w, "could not load the grain transfers page", http.StatusInternalServerError)
		return
	}
	failedTransfers, err := tx.RecentFailedTransfers(adminTransferRecentFailures)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin transfers: recent failed transfers", "error", err)
		http.Error(w, "could not load the grain transfers page", http.StatusInternalServerError)
		return
	}
	tx.Rollback()

	failures := make([]adminTransferFailureRow, 0, len(failedGrains))
	for _, g := range failedGrains {
		failures = append(failures, adminTransferFailureRow{
			TransferID: g.TransferID,
			Direction:  adminTransferDirectionLabel(g.Direction),
			Host:       transferPeerHost(g.RemoteURL),
			Title:      g.Title,
			GrainID:    string(g.GrainID),
			Reason:     g.Reason,
			CreatedAt:  g.CreatedAt.UTC().Format("2006-01-02 15:04:05 UTC"),
		})
	}
	failedRows := make([]adminTransferFailedTransferRow, 0, len(failedTransfers))
	for _, tr := range failedTransfers {
		at := tr.CreatedAt
		if tr.CompletedAt != nil {
			at = *tr.CompletedAt
		}
		failedRows = append(failedRows, adminTransferFailedTransferRow{
			ID:        tr.ID,
			Direction: adminTransferDirectionLabel(tr.Direction),
			Host:      transferPeerHost(tr.RemoteURL),
			Error:     tr.Error,
			CreatedAt: at.UTC().Format("2006-01-02 15:04:05 UTC"),
		})
	}

	enabled := s.transfersEnabled()
	allowPrivate := false
	if s.settings != nil {
		allowPrivate = s.settings.GetBool(transferAllowPrivateSetting)
	}
	maxBytes := s.settings.DisplayString(transferMaxBytesSetting)
	if strings.TrimSpace(maxBytes) == "" {
		maxBytes = settings.Default(transferMaxBytesSetting)
	}
	maxActive := s.settings.DisplayString(transferMaxActiveSetting)
	if strings.TrimSpace(maxActive) == "" {
		maxActive = settings.Default(transferMaxActiveSetting)
	}
	allowedHosts := ""
	if s.settings != nil {
		allowedHosts = s.settings.DisplayString(transferAllowedHostsSetting)
	}

	noRestart := true
	for _, name := range []string{
		transferEnabledSetting, transferAllowPrivateSetting,
		transferMaxBytesSetting, transferMaxActiveSetting,
		transferAllowedHostsSetting,
	} {
		if settings.RestartRequired(name) {
			noRestart = false
		}
	}

	s.renderHTML(req, w, http.StatusOK, adminTransfersTmpl, adminTransfersData{
		CSRFToken:          csrfToken,
		PolicyEnabled:      enabled,
		PolicyAllowPrivate: allowPrivate,
		AllowedHosts:       allowedHosts,
		MaxBytes:           maxBytes,
		MaxActive:          maxActive,
		DefaultMaxBytes:    settings.Default(transferMaxBytesSetting),
		DefaultMaxActive:   settings.Default(transferMaxActiveSetting),
		NoRestartRequired:  noRestart,
		Offline:            s.offlineModeEnabled(),
		ActiveOutgoing:     outgoing,
		ActiveIncoming:     incoming,
		ActiveTotal:        outgoing + incoming,
		Failures:           failures,
		FailedTransfers:    failedRows,
	})
}

// parseTransferCap validates a positive integer transfer cap setting. A blank
// value restores the schema default so a blank form field cannot leave the
// setting unparseable for the live reader.
func parseTransferCap(name, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return settings.Default(name), nil
	}
	if err := settings.Validate(name, value); err != nil {
		if name == transferMaxBytesSetting {
			return "", fmt.Errorf("%s must be a positive byte count", name)
		}
		return "", fmt.Errorf("%s must be a positive integer", name)
	}
	switch name {
	case transferMaxBytesSetting:
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil || n == 0 {
			return "", fmt.Errorf("%s must be a positive byte count", name)
		}
		return strconv.FormatUint(n, 10), nil
	default:
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return "", fmt.Errorf("%s must be a positive integer", name)
		}
		return strconv.Itoa(n), nil
	}
}

// handleAdminTransfersSave implements POST /admin/transfers: it validates the
// five policy fields, writes only the changed settings and audits each one as
// transfer.policy.
func (s *server) handleAdminTransfersSave(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	if err := req.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return
	}

	boolValue := func(name string) string {
		v := strings.TrimSpace(req.PostFormValue(name))
		if v == "true" || v == "on" || v == "1" {
			return "true"
		}
		return "false"
	}
	enabledValue := boolValue("enabled")
	allowPrivateValue := boolValue("allow_private")
	maxBytes, err := parseTransferCap(transferMaxBytesSetting, req.PostFormValue("max_bytes"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	maxActive, err := parseTransferCap(transferMaxActiveSetting, req.PostFormValue("max_active"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	allowedHosts := strings.TrimSpace(req.PostFormValue("allowed_hosts"))
	if err := settings.Validate(transferAllowedHostsSetting, allowedHosts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	type change struct{ name, old, value string }
	var changes []change
	for _, candidate := range []struct{ name, value string }{
		{transferEnabledSetting, enabledValue},
		{transferAllowPrivateSetting, allowPrivateValue},
		{transferMaxBytesSetting, maxBytes},
		{transferMaxActiveSetting, maxActive},
		{transferAllowedHostsSetting, allowedHosts},
	} {
		if err := settings.Validate(candidate.name, candidate.value); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		old := s.settings.DisplayString(candidate.name)
		if candidate.name == transferEnabledSetting ||
			candidate.name == transferAllowPrivateSetting {
			// Bool settings display as "true"/"false" through DisplayString;
			// normalize an empty stored value to the schema default so an
			// untouched checkbox does not look like a change.
			if strings.TrimSpace(old) == "" {
				old = settings.Default(candidate.name)
			}
		}
		if old == candidate.value {
			continue
		}
		changes = append(changes, change{name: candidate.name, old: old, value: candidate.value})
	}
	if len(changes) == 0 {
		http.Redirect(w, req, "/admin/transfers", http.StatusSeeOther)
		return
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin transfers: beginning transaction", "error", err)
		http.Error(w, "could not save the transfer policy", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	now := time.Now()
	for _, c := range changes {
		if err := tx.SetSetting(database.Setting{
			Name:      c.name,
			Value:     c.value,
			UpdatedAt: now,
			UpdatedBy: actor,
		}); err != nil {
			s.log.Error("admin transfers: writing setting", "name", c.name, "error", err)
			http.Error(w, "could not save the transfer policy", http.StatusInternalServerError)
			return
		}
		detail := fmt.Sprintf("old=%s new=%s", c.old, c.value)
		if err := s.writeAudit(tx, actor, auditActionTransferPolicy, c.name, detail); err != nil {
			s.log.Error("admin transfers: audit", "name", c.name, "error", err)
			http.Error(w, "could not save the transfer policy", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin transfers: commit", "error", err)
		http.Error(w, "could not save the transfer policy", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/transfers", http.StatusSeeOther)
}

var adminTransfersTmpl = parsePage("admin-transfers", templateSource("admin-transfers"))
