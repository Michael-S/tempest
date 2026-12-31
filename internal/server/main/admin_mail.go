package servermain

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
)

// Admin inbound-mail status and policy page (M17-06 R4/R5).
//
// GET /admin/mail shows the effective configuration, listener state, stored
// mailbox/message counts and the last start/stop audit records. It never
// shows message bodies or sender addresses, and never renders a secret.
// POST /admin/mail changes the inbound policy (enabled flag and the per-grain
// message/byte caps) in one transaction with one audit row per changed name.

type adminMailData struct {
	CSRFToken string

	// Effective state.
	Active           bool
	Domain           string
	DomainConfigured bool
	DomainOrigin     string
	DomainRestart    bool
	ListenerAddress  string
	ListenerRunning  bool
	ListenerNonLocal bool
	TLSMode          string
	TLSError         string

	// Policy form (raw effective values).
	PolicyEnabled      bool
	MaxMessages        string
	MaxBytes           string
	DefaultMaxMessages string
	DefaultMaxBytes    string

	// Stored message counts.
	Mailboxes       int
	ActiveMailboxes int
	Messages        int
	Bytes           int64
	BytesDisplay    string

	// Live counters since the current listener started.
	Accepted int64
	Rejected int64

	// Last start/stop audit records.
	LastStartAt     string
	LastStartTarget string
	LastStartDetail string
	LastStopAt      string
	LastStopTarget  string
	LastStopDetail  string
}

// handleAdminMail implements GET /admin/mail.
func (s *server) handleAdminMail(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	// Resolve the CSRF token before any read transaction: minting a missing
	// token writes the session row.
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin mail: reading CSRF token", "error", err)
		http.Error(w, "could not load the inbound mail page", http.StatusInternalServerError)
		return
	}

	cfg := s.inboundMailConfig()
	domain := strings.TrimSpace(s.settings.GetString("INBOUND_MAIL_DOMAIN"))
	listen := strings.TrimSpace(s.settings.GetString("INBOUND_SMTP_LISTEN"))
	if listen == "" {
		listen = inboundSMTPDefaultListen
	}
	addr, tlsOn, running, accepted, rejected := s.inboundSMTPStats()
	tlsConfig, tlsErr := s.inboundTLSConfig()
	tlsMode := "plaintext"
	switch {
	case tlsOn:
		tlsMode = "STARTTLS"
	case tlsConfig != nil:
		tlsMode = "STARTTLS (configured; listener not running)"
	}
	tlsError := ""
	if tlsErr != nil {
		tlsError = tlsErr.Error()
	}

	// Read database counts and the last listener audit records before
	// rendering; close the transaction before any further settings reads.
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin mail: beginning transaction", "error", err)
		http.Error(w, "could not load the inbound mail page", http.StatusInternalServerError)
		return
	}
	stats, err := tx.MailStats()
	if err != nil {
		tx.Rollback()
		s.log.Error("admin mail: mail stats", "error", err)
		http.Error(w, "could not load the inbound mail page", http.StatusInternalServerError)
		return
	}
	lastStart, hasStart, err := tx.LatestAuditForAction(auditActionInboundSMTPStart)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin mail: last start audit", "error", err)
		http.Error(w, "could not load the inbound mail page", http.StatusInternalServerError)
		return
	}
	lastStop, hasStop, err := tx.LatestAuditForAction(auditActionInboundSMTPStop)
	if err != nil {
		tx.Rollback()
		s.log.Error("admin mail: last stop audit", "error", err)
		http.Error(w, "could not load the inbound mail page", http.StatusInternalServerError)
		return
	}
	tx.Rollback()

	data := adminMailData{
		CSRFToken:          csrfToken,
		Active:             cfg.Active(),
		Domain:             domain,
		DomainConfigured:   domain != "",
		DomainOrigin:       s.settings.Origin("INBOUND_MAIL_DOMAIN"),
		DomainRestart:      settings.RestartRequired("INBOUND_MAIL_DOMAIN"),
		ListenerAddress:    listen,
		ListenerRunning:    running,
		ListenerNonLocal:   !isLoopbackListen(listen),
		TLSMode:            tlsMode,
		TLSError:           tlsError,
		PolicyEnabled:      s.inboundEmailEnabledFlag(domain),
		MaxMessages:        s.settings.DisplayString("INBOUND_EMAIL_MAX_MESSAGES"),
		MaxBytes:           s.settings.DisplayString("INBOUND_EMAIL_MAX_BYTES"),
		DefaultMaxMessages: settings.Default("INBOUND_EMAIL_MAX_MESSAGES"),
		DefaultMaxBytes:    settings.Default("INBOUND_EMAIL_MAX_BYTES"),
		Mailboxes:          stats.Mailboxes,
		ActiveMailboxes:    stats.ActiveMailboxes,
		Messages:           stats.Messages,
		Bytes:              stats.Bytes,
		BytesDisplay:       formatByteCount(byteCount(stats.Bytes)),
		Accepted:           accepted,
		Rejected:           rejected,
	}
	if running && addr != "" {
		data.ListenerAddress = addr
	}
	if hasStart {
		data.LastStartAt = lastStart.At.UTC().Format("2006-01-02 15:04:05 UTC")
		data.LastStartTarget = lastStart.Target
		data.LastStartDetail = lastStart.Detail
	}
	if hasStop {
		data.LastStopAt = lastStop.At.UTC().Format("2006-01-02 15:04:05 UTC")
		data.LastStopTarget = lastStop.Target
		data.LastStopDetail = lastStop.Detail
	}
	s.renderHTML(req, w, http.StatusOK, adminMailTmpl, data)
}

// handleAdminMailSave implements POST /admin/mail: it saves the inbound policy
// (enable/disable and the per-grain message/byte caps). Every changed setting
// gets one mail.policy audit row; values are validated before any write.
func (s *server) handleAdminMailSave(w http.ResponseWriter, req *http.Request) {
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

	enabledValue := "false"
	if v := strings.TrimSpace(req.PostFormValue("enabled")); v == "true" || v == "on" || v == "1" {
		enabledValue = "true"
	}
	maxMessages, err := parseInboundCap("INBOUND_EMAIL_MAX_MESSAGES", req.PostFormValue("max_messages"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	maxBytes, err := parseInboundCap("INBOUND_EMAIL_MAX_BYTES", req.PostFormValue("max_bytes"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	type change struct{ name, old, value string }
	var changes []change
	for _, candidate := range []struct{ name, value string }{
		{"INBOUND_EMAIL_ENABLED", enabledValue},
		{"INBOUND_EMAIL_MAX_MESSAGES", maxMessages},
		{"INBOUND_EMAIL_MAX_BYTES", maxBytes},
	} {
		if err := settings.Validate(candidate.name, candidate.value); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		old := s.settings.DisplayString(candidate.name)
		if old == candidate.value {
			continue
		}
		changes = append(changes, change{name: candidate.name, old: old, value: candidate.value})
	}
	if len(changes) == 0 {
		http.Redirect(w, req, "/admin/mail", http.StatusSeeOther)
		return
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin mail: beginning transaction", "error", err)
		http.Error(w, "could not save the inbound mail policy", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	now := time.Now()
	enabledChanged := false
	newEnabled := false
	for _, c := range changes {
		if err := tx.SetSetting(database.Setting{
			Name:      c.name,
			Value:     c.value,
			UpdatedAt: now,
			UpdatedBy: actor,
		}); err != nil {
			s.log.Error("admin mail: writing setting", "name", c.name, "error", err)
			http.Error(w, "could not save the inbound mail policy", http.StatusInternalServerError)
			return
		}
		detail := fmt.Sprintf("old=%s new=%s", c.old, c.value)
		if err := s.writeAudit(tx, actor, auditActionMailPolicy, c.name, detail); err != nil {
			s.log.Error("admin mail: audit", "name", c.name, "error", err)
			http.Error(w, "could not save the inbound mail policy", http.StatusInternalServerError)
			return
		}
		if c.name == "INBOUND_EMAIL_ENABLED" {
			enabledChanged = true
			newEnabled = c.value == "true"
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin mail: commit", "error", err)
		http.Error(w, "could not save the inbound mail policy", http.StatusInternalServerError)
		return
	}

	// Apply the enable flag to the running listener. Disabling stops the
	// listener immediately; enabling starts it with the current (live-read)
	// domain/TLS/listen settings, while a bind/TLS failure is logged and
	// shown in the page diagnostics.
	if enabledChanged {
		if !newEnabled {
			s.stopInboundSMTP()
		} else if s.inboundMailConfig().Active() {
			_, _, running, _, _ := s.inboundSMTPStats()
			if !running {
				if err := s.startInboundSMTP(); err != nil {
					s.log.Error("admin mail: starting inbound SMTP", "error", err)
				}
			}
		}
	}
	http.Redirect(w, req, "/admin/mail", http.StatusSeeOther)
}

// parseInboundCap validates a positive integer cap setting. An empty value
// falls back to the schema default so a blank form field cannot leave the
// setting unparseable for the live reader.
func parseInboundCap(name, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		value = settings.Default(name)
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n <= 0 {
		return "", fmt.Errorf("%s must be a positive integer", name)
	}
	return strconv.FormatInt(n, 10), nil
}

var adminMailTmpl = parsePage("admin-mail", templateSource("admin-mail"))
