package servermain

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// setSetting inserts a settings override, as the admin page or a headless
// writer would.
func setSetting(t *testing.T, db database.DB, name, value string) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.SetSetting(database.Setting{Name: name, Value: value}))
	require.NoError(t, tx.Commit())
}

// TestAdminAppsListsGrainCounts covers M3-07c R1: /admin/apps lists every
// package (global included) with its grain count, and marks rows with grains
// as not uninstallable.
func TestAdminAppsListsGrainCounts(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	seedPackage(t, db, "", "pkg_global")
	seedPackage(t, db, "", "pkg_used")
	seedUninstallGrain(t, db, "pkg_used", "grain_one", "id_root", false)
	seedUninstallGrain(t, db, "pkg_used", "grain_two", "id_root", false)

	rec := withCookie(t, srv, "GET", "/admin/apps", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()

	assert.Contains(t, body, "pkg_global", "a global package must be listed")
	assert.Contains(t, body, "pkg_used")
	assert.Contains(t, body, "<td>2</td>", "the grain count must be shown")
	assert.Contains(t, body, "/admin/apps/pkg_global/uninstall",
		"a package with no grains offers the uninstall form")
	assert.Contains(t, body, "in use", "a package with grains is marked in use")
	assert.NotContains(t, body, "/admin/apps/pkg_used/uninstall")
}

// TestAdminUninstallGlobalPackage covers R1/R6: an admin can uninstall a
// global package through the HTML surface, the directory is removed, and the
// action is audited. A non-admin is refused before anything happens.
func TestAdminUninstallGlobalPackage(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)
	seedPackage(t, db, "", "pkg_global")

	// A user-role account is not an admin.
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	rec := serveHTTP(t, srv, adminForm(t, srv,
		"/admin/apps/pkg_global/uninstall", url.Values{}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = serveHTTP(t, srv, adminForm(t, srv,
		"/admin/apps/pkg_global/uninstall", url.Values{}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, _, err = tx.PackageByID("pkg_global")
	assert.Error(t, err, "the package row must be gone")
	require.NoError(t, tx.Rollback())

	rows := auditRows(t, db)
	require.Len(t, rows, 1, "a successful uninstall is one audited mutation")
	assert.Equal(t, auditActionAppUninstall, rows[0].Action)
	assert.Equal(t, "pkg_global", rows[0].Target)
}

// TestAdminUninstallRefusedWhileGrainsRemain covers the M1-09 rule through the
// admin page: the refusal is a 409, the row survives, and nothing is audited.
func TestAdminUninstallRefusedWhileGrainsRemain(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)
	seedPackage(t, db, "", "pkg_used")
	seedUninstallGrain(t, db, "pkg_used", "grain_one", "id_root", false)

	rec := serveHTTP(t, srv, adminForm(t, srv,
		"/admin/apps/pkg_used/uninstall", url.Values{}, adminCookie))
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "grain(s) still use this app")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, _, err = tx.PackageByID("pkg_used")
	assert.NoError(t, err, "the package must survive a refused uninstall")
	require.NoError(t, tx.Rollback())
	assert.Empty(t, auditRows(t, db))
}

// TestSettingsPageShowsSource covers R2: each row reports whether the value
// comes from the environment, the database, or the schema default.
func TestSettingsPageShowsSource(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)

	// Force the layers into a known state regardless of the developer's
	// environment: "" is "unset" to the Layered source.
	t.Setenv("SMTP_HOST", "env.example")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("ACME_EMAIL", "")
	setSetting(t, db, "SMTP_PORT", "587")

	rec := withCookie(t, srv, "GET", "/admin/settings", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()

	assert.Contains(t, body, "env.example", "the env value must be shown")
	assert.Contains(t, body, ">env<", "SMTP_HOST must report its env source")
	assert.Contains(t, body, ">db<", "SMTP_PORT must report its database source")
	assert.Contains(t, body, ">default<",
		"a setting with no override must report the schema default")
}

// TestRestartRequiredSettingRejected covers R3: a restart-required setting
// cannot be changed from the page, and the refused form writes nothing.
func TestRestartRequiredSettingRejected(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	t.Setenv("BASE_URL", "")

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/settings",
		url.Values{"BASE_URL": {"http://elsewhere.example"}}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "restart")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, ok, err := tx.Setting("BASE_URL")
	require.NoError(t, err)
	assert.False(t, ok, "a rejected change must not be stored")
	require.NoError(t, tx.Rollback())
	assert.Empty(t, auditRows(t, db))
}

// TestSecretReadRedacted covers R4: the page never renders a secret's value,
// and a blank secret field means "leave unchanged", not "set empty".
func TestSecretReadRedacted(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	t.Setenv("SMTP_PASSWORD", "")
	setSetting(t, db, "SMTP_PASSWORD", "hunter2")

	rec := withCookie(t, srv, "GET", "/admin/settings", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.NotContains(t, body, "hunter2", "a secret must never be rendered")
	assert.Contains(t, body, "&lt;set&gt;", "a set secret is shown as <set>")

	// Submitting a blank secret field leaves the stored value alone, while a
	// real change in the same form still lands.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/settings",
		url.Values{"SMTP_PASSWORD": {""}, "SMTP_PORT": {"2525"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	s, ok, err := tx.Setting("SMTP_PASSWORD")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "hunter2", s.Value, "a blank secret field must not clear it")
	s, ok, err = tx.Setting("SMTP_PORT")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "2525", s.Value)
	require.NoError(t, tx.Rollback())

	rows := auditRows(t, db)
	require.Len(t, rows, 1, "only the changed setting is audited")
	assert.Equal(t, auditActionSetting, rows[0].Action)
	assert.Equal(t, "SMTP_PORT", rows[0].Target,
		"the audit row names the setting, never its value")
}

// TestSmtpTestReturnsProviderError covers R5: the relay's error text is
// returned verbatim, with a 502, and the attempt is audited.
func TestSmtpTestReturnsProviderError(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("SMTP_USERNAME", "")
	setSetting(t, db, "SMTP_HOST", "smtp.example")
	setSetting(t, db, "SMTP_PORT", "587")
	setSetting(t, db, "SMTP_USERNAME", "mailer@example.com")

	srv.smtpSend = func(SMTPConfig, []string, []byte) error {
		return errors.New("535 5.7.8 authentication failed")
	}

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/smtp-test",
		url.Values{"to": {"admin@example.com"}}, adminCookie))
	assert.Equal(t, http.StatusBadGateway, rec.Code)
	assert.Contains(t, rec.Body.String(), "535 5.7.8 authentication failed")

	rows := auditRows(t, db)
	require.Len(t, rows, 1)
	assert.Equal(t, auditActionSMTPTest, rows[0].Action)
	assert.Equal(t, "admin@example.com", rows[0].Target)
	assert.Contains(t, rows[0].Detail, "failed")
}

// TestSmtpTestUsesLiveSettings covers R5's live-read rule: a value stored
// after startup is what the test uses, not the startup Config snapshot.
func TestSmtpTestUsesLiveSettings(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("SMTP_USERNAME", "")
	setSetting(t, db, "SMTP_HOST", "live.example")
	setSetting(t, db, "SMTP_PORT", "2525")
	setSetting(t, db, "SMTP_USERNAME", "mailer@example.com")

	var got SMTPConfig
	srv.smtpSend = func(cfg SMTPConfig, to []string, msg []byte) error {
		got = cfg
		require.Equal(t, []string{"admin@example.com"}, to)
		return nil
	}

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/smtp-test",
		url.Values{"to": {"admin@example.com"}}, adminCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "live.example", got.Host)
	assert.Equal(t, "2525", got.Port)
	assert.Contains(t, rec.Body.String(), "Test message sent")

	// The limiter allows one message per admin per minute.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/smtp-test",
		url.Values{"to": {"admin@example.com"}}, adminCookie))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
}

// TestSmtpTestWithoutConfiguration covers the explicit not-configured answer
// rather than a confusing dial error.
func TestSmtpTestWithoutConfiguration(t *testing.T) {
	_, srv, adminCookie := newAdminServer(t)
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_PORT", "")

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/smtp-test",
		url.Values{"to": {"admin@example.com"}}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.True(t, strings.Contains(rec.Body.String(), "SMTP is not configured"))
}

// TestAdminAppsAndSettingsRequireAdmin is the R6 guard check for the new
// surfaces.
func TestAdminAppsAndSettingsRequireAdmin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")

	for _, path := range []string{"/admin/apps", "/admin/settings"} {
		rec := withCookie(t, srv, "GET", path, userCookie)
		assert.Equal(t, http.StatusForbidden, rec.Code, "GET %s", path)
	}
	for _, path := range []string{
		"/admin/apps/pkg_x/uninstall",
		"/admin/settings",
		"/admin/smtp-test",
	} {
		rec := serveHTTP(t, srv, formRequest(t, path,
			url.Values{"to": {"admin@example.com"}}, userCookie))
		assert.Equal(t, http.StatusForbidden, rec.Code, "POST %s", path)
	}
}
