package servermain

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/mail"
)

// TestAdminMailPageRedactsAndAudits covers M17-06 R4/R5: the admin mail page
// shows the effective configuration, listener details and storage counts,
// never exposes message bodies/senders or unrelated secrets, and every policy
// change is saved and audited.
func TestAdminMailPageRedactsAndAudits(t *testing.T) {
	t.Setenv("INBOUND_MAIL_DOMAIN", "mail.example.com")
	t.Setenv("INBOUND_EMAIL_ENABLED", "")
	t.Setenv("INBOUND_SMTP_LISTEN", "127.0.0.1:2525")
	t.Setenv("INBOUND_SMTP_TLS_CERT_FILE", "")
	t.Setenv("INBOUND_SMTP_TLS_KEY_FILE", "")
	t.Setenv("SMTP_PASSWORD", "smtp-secret-canary")

	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)
	oldMailDir := mailDir
	mailDir = t.TempDir()
	t.Cleanup(func() { mailDir = oldMailDir })

	// Seed a grain, its mailbox and one stored message whose sender/subject
	// must never appear on the admin page.
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestGrain(t, tx, "grain_mail", "id_root")
	require.NoError(t, tx.Commit())

	store := srv.mailStore()
	mb, err := store.CreateMailbox(context.Background(), "grain_mail", time.Now())
	require.NoError(t, err)
	raw := []byte("From: body-sender-canary@example.org\r\nSubject: body-subject-canary\r\n\r\nbody-canary\r\n")
	_, err = store.StoreMessage(context.Background(), srv.inboundMailConfig(), mb, raw, mail.MessageMeta{
		MessageID: "<msg@example.org>",
		Sender:    "body-sender-canary@example.org",
		Subject:   "body-subject-canary",
	}, time.Now())
	require.NoError(t, err)

	// Seed listener audit history so the last start/stop records render.
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, srv.writeAudit(tx, "id_root", auditActionInboundSMTPStart, "127.0.0.1:2525", "domain=mail.example.com"))
	require.NoError(t, srv.writeAudit(tx, "id_root", auditActionInboundSMTPStop, "", "accepted=3 rejected=2"))
	require.NoError(t, tx.Commit())

	rec := withCookie(t, srv, "GET", "/admin/mail", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "mail.example.com")
	assert.Contains(t, body, "127.0.0.1:2525")
	assert.Contains(t, body, "accepted=3 rejected=2")
	assert.Contains(t, body, "1 active of 1 mailbox(es), 1 message(s)")
	for _, secret := range []string{
		"body-sender-canary", "body-subject-canary", "body-canary",
		"msg@example.org", "smtp-secret-canary",
	} {
		assert.NotContains(t, body, secret, "admin mail page must not expose %q", secret)
	}

	// A policy change saves all fields in one transaction and audits each
	// changed setting.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/mail", url.Values{
		"enabled":      {"true"},
		"max_messages": {"250"},
		"max_bytes":    {"10485760"},
	}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	settings := map[string]string{}
	tx, err = db.Begin()
	require.NoError(t, err)
	rows, err := tx.Settings()
	require.NoError(t, err)
	for _, row := range rows {
		settings[row.Name] = row.Value
	}
	require.NoError(t, tx.Rollback())
	assert.Equal(t, "true", settings["INBOUND_EMAIL_ENABLED"])
	assert.Equal(t, "250", settings["INBOUND_EMAIL_MAX_MESSAGES"])
	assert.Equal(t, "10485760", settings["INBOUND_EMAIL_MAX_BYTES"])

	var policyRows []database.AuditEntry
	for _, row := range auditRows(t, db) {
		if row.Action == auditActionMailPolicy {
			policyRows = append(policyRows, row)
		}
	}
	require.Len(t, policyRows, 3, "one mail.policy row per changed setting")
	targets := map[string]bool{}
	for _, row := range policyRows {
		targets[row.Target] = true
		assert.NotEmpty(t, row.Detail)
	}
	assert.True(t, targets["INBOUND_EMAIL_ENABLED"])
	assert.True(t, targets["INBOUND_EMAIL_MAX_MESSAGES"])
	assert.True(t, targets["INBOUND_EMAIL_MAX_BYTES"])

	// Saving the same values again writes no extra audit rows.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/mail", url.Values{
		"enabled":      {"true"},
		"max_messages": {"250"},
		"max_bytes":    {"10485760"},
	}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	countPolicy := func() int {
		n := 0
		for _, row := range auditRows(t, db) {
			if row.Action == auditActionMailPolicy {
				n++
			}
		}
		return n
	}
	assert.Equal(t, 3, countPolicy())

	// Invalid caps are refused before any write, and a blank cap resets to
	// the schema default.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/mail", url.Values{
		"enabled":      {"true"},
		"max_messages": {"0"},
		"max_bytes":    {"10485760"},
	}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, strings.ToLower(rec.Body.String()), "positive integer")
	assert.Equal(t, 3, countPolicy())

	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/mail", url.Values{
		"enabled":      {"true"},
		"max_messages": {""},
		"max_bytes":    {"10485760"},
	}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	setting, ok, err := db.SettingValue("INBOUND_EMAIL_MAX_MESSAGES")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "1000", setting, "blank cap restores the schema default")
}

func TestAdminMailPageRequiresAdmin(t *testing.T) {
	db, srv, _ := newAdminServer(t)
	addTestAccountWithRole(t, db, "id_bob", "user", devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	rec := withCookie(t, srv, "GET", "/admin/mail", userCookie)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = serveHTTP(t, srv, formRequest(t, "/admin/mail", url.Values{}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
}
