package servermain

import (
	"html/template"
	"testing"
)

func TestTemplatesEmbeddedAndParse(t *testing.T) {
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 17 {
		t.Fatalf("embedded template count = %d, want 17", len(entries))
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || len(name) < 5 || name[len(name)-5:] != ".html" {
			t.Fatalf("unexpected entries in templates dir: %s", name)
		}
		tmplName := name[:len(name)-5]
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("template %s failed to parse: %v", tmplName, r)
				}
			}()
			if parsePage(tmplName, templateSource(tmplName)) == nil {
				t.Fatalf("template %s parsed to nil", tmplName)
			}
		}()
	}
	// The handler template vars are still installed and non-nil.
	vars := map[string]*template.Template{
		"admin-apps": adminAppsTmpl, "admin-settings": adminSettingsTmpl,
		"admin-smtp-test": adminSMTPTestTmpl, "admin-home": adminHomeTmpl,
		"admin-users": adminUsersTmpl, "admin-delete": adminDeleteTmpl,
		"admin-audit": adminAuditTmpl, "admin-grain-resources": adminGrainResourcesTmpl,
		"admin-grains": adminGrainsTmpl, "admin-resources": adminResourcesTmpl,
		"login-error": loginErrorTmpl, "signup": signupTmpl, "invites": inviteListTmpl,
		"login-dev": loginDevTmpl, "admin-orgs": adminOrgsTmpl, "admin-org": adminOrgTmpl,
		"login-email": loginEmailTmpl,
	}
	if len(vars) != len(entries) {
		t.Fatalf("template var count = %d, want %d", len(vars), len(entries))
	}
	for name, tmpl := range vars {
		if tmpl == nil {
			t.Fatalf("template var for %s is nil", name)
		}
	}
}
