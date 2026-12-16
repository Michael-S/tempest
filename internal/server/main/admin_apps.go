package servermain

import (
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/market"
	"zenhack.net/go/tempest/internal/server/settings"
)

// This file is M3-07c: the admin apps, settings and SMTP-test surfaces. It is
// kept apart from admin.go (users, invites, audit) so neither file has to be
// read to understand the other; both share requireAdmin, checkCSRF,
// writeAudit and renderHTML.

const (
	// adminSMTPTestLimit is how many test messages one admin may send per
	// adminSMTPTestWindow.
	adminSMTPTestLimit = 1

	adminSMTPTestWindow = time.Minute
)

// adminAppRow is one installed package on /admin/apps.
type adminAppRow struct {
	ID           string
	AppID        string
	Title        string
	Version      string
	Owner        string
	OwnerName    string
	Installed    string
	Grains       int
	CanUninstall bool
}

// handleAdminApps implements GET /admin/apps. It lists every installed
// package, global or private, with the number of grains that use it. Global
// packages are included deliberately: an admin uninstalls server-wide apps
// here, which no per-user surface can do.
func (s *server) handleAdminApps(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin apps: reading CSRF token", "error", err)
		http.Error(w, "could not load the app list", http.StatusInternalServerError)
		return
	}

	l10n := s.requestL10N(req)
	// Read the package list before starting the write-free transaction below:
	// an in-memory SQLite database gives every connection its own tables, so
	// two transactions must not be open at once.
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin apps: beginning transaction", "error", err)
		http.Error(w, "could not load the app list", http.StatusInternalServerError)
		return
	}
	pkgs, err := tx.AllPackages()
	if err != nil {
		tx.Rollback()
		s.log.Error("admin apps: listing packages", "error", err)
		http.Error(w, "could not load the app list", http.StatusInternalServerError)
		return
	}
	ownerNames := make(map[types.AccountID]string)
	for _, pkg := range pkgs {
		if pkg.Owner == "" {
			continue
		}
		if _, done := ownerNames[pkg.Owner]; done {
			continue
		}
		name := string(pkg.Owner)
		account, err := tx.AccountByID(pkg.Owner)
		if err == nil && account.DisplayName != "" {
			name = account.DisplayName
		} else if err != nil && !errors.Is(err, database.ErrNoSuchAccount) {
			tx.Rollback()
			s.log.Error("admin apps: reading package owner", "error", err)
			http.Error(w, "could not load the app list", http.StatusInternalServerError)
			return
		}
		ownerNames[pkg.Owner] = name
	}
	tx.Rollback()

	rows := make([]adminAppRow, 0, len(pkgs))
	for _, pkg := range pkgs {
		row := adminAppRow{
			ID:           string(pkg.ID),
			AppID:        pkg.AppID,
			Title:        appinfo.Title(pkg.Manifest),
			Version:      fmt.Sprint(pkg.AppVersion),
			Owner:        string(pkg.Owner),
			Grains:       pkg.GrainCount,
			CanUninstall: pkg.GrainCount == 0,
		}
		if row.Title == "" {
			row.Title = pkg.AppID
		}
		if pkg.AppID == "" {
			row.Title = "unknown app"
		}
		if pkg.Owner == "" {
			row.Owner = "everyone"
			row.OwnerName = l10n.T("admin.apps.global")
		} else {
			row.OwnerName = ownerNames[pkg.Owner]
		}
		if !pkg.InstallTime.IsZero() {
			row.Installed = pkg.InstallTime.UTC().Format("2006-01-02 15:04")
		}
		rows = append(rows, row)
	}
	renderHTML(req, w, http.StatusOK, adminAppsTmpl, adminAppsData{
		CSRFToken: csrfToken,
		Apps:      rows,
		Offline:   s.offlineModeEnabled(),
	})
}

type adminAppsData struct {
	CSRFToken string
	Apps      []adminAppRow
	Offline   bool
}

// handleAdminUninstallApp implements POST /admin/apps/{id}/uninstall.
//
// The decision itself lives in uninstallPackage, shared with M1-09's capnp
// method: role and ownership are checked there, and a package with grains is
// refused rather than cascaded.
func (s *server) handleAdminUninstallApp(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	pkgID := types.ID[database.Package](mux.Vars(req)["id"])
	if pkgID == "" {
		http.Error(w, "missing package id", http.StatusBadRequest)
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin app uninstall: beginning transaction", "error", err)
		http.Error(w, "could not uninstall the app", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	role, err := tx.AccountRole(actor)
	if err != nil {
		s.log.Error("admin app uninstall: reading role", "error", err)
		http.Error(w, "could not uninstall the app", http.StatusInternalServerError)
		return
	}
	pkg, reason, err := s.uninstallPackage(tx, role, actor, pkgID)
	if err != nil {
		s.log.Error("admin app uninstall: removing package", "pkg", pkgID, "error", err)
		http.Error(w, "could not uninstall the app", http.StatusInternalServerError)
		return
	}
	if reason == uninstallNoSuchPackage {
		http.Error(w, reason, http.StatusNotFound)
		return
	}
	if reason != "" {
		// A refusal is a normal outcome (grains remain, or the package is
		// not the admin's to remove); it is not audited as a mutation.
		http.Error(w, reason, http.StatusConflict)
		return
	}
	if err := s.writeAudit(tx, actor, auditActionAppUninstall, string(pkg.ID),
		fmt.Sprintf("appId=%s version=%d", pkg.AppID, pkg.AppVersion)); err != nil {
		s.log.Error("admin app uninstall: audit", "error", err)
		http.Error(w, "could not uninstall the app", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin app uninstall: commit", "error", err)
		http.Error(w, "could not uninstall the app", http.StatusInternalServerError)
		return
	}
	s.removePackageDir(pkg.ID)
	http.Redirect(w, req, "/admin/apps", http.StatusSeeOther)
}

// adminSettingRow is one row of /admin/settings.
type adminSettingRow struct {
	Name            string
	Value           string
	Type            string
	Default         string
	Origin          string
	RestartRequired bool
	Secret          bool
	// Set is true for a secret that currently has a non-empty value. Value is
	// always empty for secrets: the page is write-only.
	Set bool
	// Stale is true for a stored override whose name is no longer in the
	// schema; it is shown read-only and cannot be edited.
	Stale bool
}

// handleAdminSettings implements GET /admin/settings: every setting with its
// effective value, type, default, source and restart flag. Secrets are shown
// as "<set>"/"" and their input is blank (blank means leave unchanged).
func (s *server) handleAdminSettings(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	// The CSRF token may write (a session minted before the column existed),
	// so resolve it before any read transaction.
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin settings: reading CSRF token", "error", err)
		http.Error(w, "could not load the settings", http.StatusInternalServerError)
		return
	}

	// Stored overrides are read first and the transaction is closed, because
	// the Layered source below queries the database per name.
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin settings: beginning transaction", "error", err)
		http.Error(w, "could not load the settings", http.StatusInternalServerError)
		return
	}
	stored, err := tx.Settings()
	tx.Rollback()
	if err != nil {
		s.log.Error("admin settings: listing stored overrides", "error", err)
		http.Error(w, "could not load the settings", http.StatusInternalServerError)
		return
	}
	storedValues := make(map[string]string, len(stored))
	for _, row := range stored {
		storedValues[row.Name] = row.Value
	}

	var rows []adminSettingRow
	for _, name := range s.settings.Names() {
		if !settings.Known(name) {
			rows = append(rows, adminSettingRow{
				Name:  name,
				Value: storedValues[name],
				Type:  settings.TypeName(name),
				Stale: true,
			})
			continue
		}
		row := adminSettingRow{
			Name:            name,
			Type:            settings.TypeName(name),
			Default:         settings.Default(name),
			Origin:          s.settings.Origin(name),
			RestartRequired: settings.RestartRequired(name),
			Secret:          settings.IsSecret(name),
		}
		if row.Secret {
			row.Set = s.settings.DisplayString(name) != ""
		} else {
			row.Value = s.settings.DisplayString(name)
		}
		rows = append(rows, row)
	}
	renderHTML(req, w, http.StatusOK, adminSettingsTmpl, adminSettingsData{
		CSRFToken: csrfToken,
		Rows:      rows,
		SMTPHost:  s.settings.GetString("SMTP_HOST"),
	})
}

type adminSettingsData struct {
	CSRFToken string
	Rows      []adminSettingRow
	SMTPHost  string
}

// handleAdminSettingsSave implements POST /admin/settings.
//
// It writes only the fields present in the form, inside one transaction, with
// one audit row per changed name. A restart-required setting cannot be
// changed here (M3-07c R3): the store reports the flag and this handler
// rejects the whole form, so a partial write cannot leave the database
// disagreeing with what the admin was told.
func (s *server) handleAdminSettingsSave(w http.ResponseWriter, req *http.Request) {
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

	// The current values are read before the write transaction: comparing
	// against env-or-stored values is what makes "unchanged" detectable, and
	// Layered opens its own short transactions per name.
	names := s.settings.Names()
	current := make(map[string]string, len(names))
	for _, name := range names {
		if settings.Known(name) {
			current[name] = s.settings.DisplayString(name)
		}
	}

	type change struct{ name, old, value string }
	var changes []change
	for _, name := range names {
		if !settings.Known(name) {
			// A stored override whose schema entry is gone is read-only.
			continue
		}
		submitted, present := req.PostForm[name]
		if !present {
			continue
		}
		value := submitted[0]
		if settings.IsSecret(name) {
			// A blank field (or the literal marker echoed back unchanged)
			// means "leave it alone"; there is no way to clear a secret
			// from this page, by design.
			if value == "" || value == "<set>" {
				continue
			}
		} else if value == current[name] {
			continue
		}
		if settings.RestartRequired(name) {
			http.Error(w,
				name+" is read at startup and cannot be changed while Tempest is "+
					"running; set it in the environment or restart after saving it "+
					"elsewhere",
				http.StatusBadRequest)
			return
		}
		if err := settings.Validate(name, value); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		changes = append(changes, change{name: name, old: current[name], value: value})
	}
	if len(changes) == 0 {
		http.Redirect(w, req, "/admin/settings", http.StatusSeeOther)
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin settings: beginning transaction", "error", err)
		http.Error(w, "could not save the settings", http.StatusInternalServerError)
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
			s.log.Error("admin settings: writing override", "name", c.name, "error", err)
			http.Error(w, "could not save the settings", http.StatusInternalServerError)
			return
		}
		// Audit the name, never the value: a value may be a secret.
		if err := s.writeAudit(tx, actor, auditActionSetting, c.name, ""); err != nil {
			s.log.Error("admin settings: audit", "name", c.name, "error", err)
			http.Error(w, "could not save the settings", http.StatusInternalServerError)
			return
		}
		// R6: changing the index signing key is a trust-root change, so it
		// gets its own audit row with old and new fingerprints.
		if c.name == "APP_INDEX_PUBLIC_KEY" {
			detail := fmt.Sprintf("old=%s new=%s",
				market.KeyFingerprint(c.old), market.KeyFingerprint(c.value))
			if err := s.writeAudit(tx, actor, auditActionIndexKey, c.name, detail); err != nil {
				s.log.Error("admin settings: audit index key", "error", err)
				http.Error(w, "could not save the settings", http.StatusInternalServerError)
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin settings: commit", "error", err)
		http.Error(w, "could not save the settings", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, req, "/admin/settings", http.StatusSeeOther)
}

// handleAdminSMTPTest implements POST /admin/smtp-test.
//
// It reads SMTP_* from s.settings per request, not from the startup Config, so
// an admin can fix a broken relay without restarting. The provider's error is
// returned verbatim; anything else would replace the one piece of information
// that says what is wrong (bad credentials, wrong port, TLS mismatch).
func (s *server) handleAdminSMTPTest(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	// R5: demo mode disables all email sending (M5-07).
	if s.demoModeEnabled() {
		http.Error(w, "email sending is disabled in demo mode", http.StatusForbidden)
		return
	}
	if !s.smtpLimiter.Allow(string(actor)) {
		http.Error(w, "one test message per minute; wait and try again",
			http.StatusTooManyRequests)
		return
	}
	raw := strings.TrimSpace(req.FormValue("to"))
	if raw == "" {
		http.Error(w, "a recipient address is required", http.StatusBadRequest)
		return
	}
	// Parse rather than trusting the string: it goes into a MAIL TO command
	// and the message headers, where a bare newline would be an injection.
	parsed, err := mail.ParseAddress(raw)
	if err != nil {
		http.Error(w, "invalid recipient address: "+err.Error(), http.StatusBadRequest)
		return
	}
	addr := parsed.Address

	cfg := SMTPConfigFromSettings(s.settings)
	if cfg.Host == "" || cfg.Port == "" {
		http.Error(w, "SMTP is not configured: set SMTP_HOST and SMTP_PORT first",
			http.StatusBadRequest)
		return
	}

	send := s.smtpSend
	if send == nil {
		send = func(c SMTPConfig, to []string, msg []byte) error {
			return c.SendMail(to, msg)
		}
	}

	msg := []byte(
		"To: " + addr + "\r\n" +
			"From: " + cfg.Username + "\r\n" +
			"Subject: Tempest SMTP test\r\n" +
			"Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n" +
			"Content-Type: text/plain; charset=utf-8\r\n" +
			"\r\n" +
			"This is a test message from the Tempest admin settings page.\r\n",
	)
	sendErr := send(cfg, []string{addr}, msg)

	// The attempt is audited whether it succeeded or not: repeated failures
	// are exactly what an operator wants to see in the log. The error text
	// may contain a relay's response, but never the password.
	detail := "ok"
	if sendErr != nil {
		detail = "failed: " + sendErr.Error()
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("admin smtp test: beginning transaction", "error", err)
	} else {
		if err := s.writeAudit(tx, actor, auditActionSMTPTest, addr, detail); err != nil {
			s.log.Error("admin smtp test: audit", "error", err)
		}
		if err := tx.Commit(); err != nil {
			s.log.Error("admin smtp test: commit", "error", err)
		}
	}

	status := http.StatusOK
	message := s.requestL10N(req).T("admin.smtp_test.sent", addr)
	if sendErr != nil {
		status = http.StatusBadGateway
		message = sendErr.Error()
	}
	renderHTML(req, w, status, adminSMTPTestTmpl, adminSMTPTestData{
		To:      addr,
		Message: message,
		Failed:  sendErr != nil,
	})
}

type adminSMTPTestData struct {
	To      string
	Message string
	Failed  bool
}

var adminAppsTmpl = parsePage("admin-apps", `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>{{T "nav.apps"}}</title>
</head>
<body>
<h1>{{T "nav.apps"}}</h1>
<p><a href="/admin">{{T "nav.administration"}}</a></p>
<p>{{T "admin.apps.explain"}}</p>
{{if .Offline}}
<p>{{T "admin.apps.offline_notice"}}</p>
{{else}}
<h2>{{T "admin.apps.install_url_title"}}</h2>
<form action="/admin/apps/install-url" method="post">
  <input type="hidden" name="csrf" value="{{.CSRFToken}}" />
  <label for="install-url">{{T "admin.apps.url_label"}}</label>
  <input id="install-url" name="url" type="url" required />
  <button type="submit">{{T "apps.install_global"}}</button>
</form>
{{end}}
<table>
<thead><tr>
  <th>{{T "admin.col.app"}}</th><th>{{T "admin.col.version"}}</th><th>{{T "admin.col.package"}}</th><th>{{T "admin.col.owner"}}</th>
  <th>{{T "admin.col.installed"}}</th><th>{{T "nav.grains"}}</th><th>{{T "admin.col.actions"}}</th>
</tr></thead>
<tbody>
{{range .Apps}}
<tr>
  <td>{{.Title}}{{if .AppID}} <span title="{{.AppID}}">({{.AppID}})</span>{{end}}</td>
  <td>{{.Version}}</td>
  <td><code>{{.ID}}</code></td>
  <td>{{.OwnerName}} <code>{{.Owner}}</code></td>
  <td>{{if .Installed}}{{.Installed}}{{else}}—{{end}}</td>
  <td>{{.Grains}}</td>
  <td>
    {{if .CanUninstall}}
    <form action="/admin/apps/{{.ID}}/uninstall" method="post">
      <input type="hidden" name="csrf" value="{{$.CSRFToken}}" />
      <button type="submit">{{T "admin.apps.uninstall"}}</button>
    </form>
    {{else}}{{T "admin.apps.in_use"}}{{end}}
  </td>
</tr>
{{else}}
<tr><td colspan="7">{{T "admin.apps.empty"}}</td></tr>
{{end}}
</tbody>
</table>
</body>
</html>
`)

var adminSettingsTmpl = parsePage("admin-settings", `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>{{T "admin.settings.title"}}</title>
</head>
<body>
<h1>{{T "admin.settings.title"}}</h1>
<p><a href="/admin">{{T "nav.administration"}}</a></p>
{{if .SMTPHost}}<p>{{T "admin.settings.smtp_configured" .SMTPHost}}</p>{{else}}<p>{{T "admin.settings.smtp_missing"}}</p>{{end}}
<form action="/admin/settings" method="post">
<input type="hidden" name="csrf" value="{{.CSRFToken}}" />
<table>
<thead><tr>
  <th>{{T "admin.col.setting"}}</th><th>{{T "admin.col.value"}}</th><th>{{T "admin.col.type"}}</th><th>{{T "admin.col.default"}}</th>
  <th>{{T "admin.col.source"}}</th><th>{{T "admin.col.notes"}}</th>
</tr></thead>
<tbody>
{{range .Rows}}
<tr>
  <td><code>{{.Name}}</code></td>
  <td>
  {{if .Stale}}<code>{{.Value}}</code>
  {{else if .Secret}}
    <input type="password" name="{{.Name}}" value="" autocomplete="new-password" />
    {{if .Set}}<code>&lt;set&gt;</code>{{else}}<em>{{T "admin.settings.unset"}}</em>{{end}}
  {{else}}
    <input type="text" name="{{.Name}}" value="{{.Value}}" />
  {{end}}
  </td>
  <td>{{.Type}}</td>
  <td>{{if .Default}}<code>{{.Default}}</code>{{else}}—{{end}}</td>
  <td>{{if .Stale}}{{T "admin.settings.stale"}}{{else}}{{.Origin}}{{end}}</td>
  <td>
    {{if .Stale}}{{T "admin.settings.stale_note"}}{{end}}
    {{if .RestartRequired}}{{T "admin.settings.restart_note"}}{{end}}
    {{if .Secret}}{{T "admin.settings.secret_note"}}{{end}}
  </td>
</tr>
{{end}}
</tbody>
</table>
<p><button type="submit">{{T "admin.settings.save"}}</button></p>
</form>
<h2>{{T "admin.settings.smtp_title"}}</h2>
<form action="/admin/smtp-test" method="post">
  <input type="hidden" name="csrf" value="{{.CSRFToken}}" />
  <p>
    <label for="smtp-to">{{T "admin.settings.recipient"}}</label>
    <input id="smtp-to" name="to" type="email" required />
    <button type="submit">{{T "admin.settings.send"}}</button>
  </p>
</form>
</body>
</html>
`)

var adminSMTPTestTmpl = parsePage("admin-smtp-test", `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>{{T "admin.smtp_test.title"}}</title>
</head>
<body>
<h1>{{T "admin.smtp_test.title"}}</h1>
{{if .Failed}}
<p role="alert"><strong>{{T "admin.smtp_test.rejected"}}</strong></p>
<pre>{{.Message}}</pre>
{{else}}
<p>{{.Message}}</p>
{{end}}
<p><a href="/admin/settings">{{T "admin.smtp_test.back"}}</a></p>
</body>
</html>
`)
