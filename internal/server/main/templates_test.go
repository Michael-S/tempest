package servermain

import (
	"html/template"
	"regexp"
	"strings"
	"testing"
)

func TestTemplatesEmbeddedAndParse(t *testing.T) {
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 22 {
		t.Fatalf("embedded template count = %d, want 22", len(entries))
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
		"login-email": loginEmailTmpl, "admin-ldap": adminLDAPTmpl, "login-ldap": loginLDAPTmpl,
		"admin-mail": adminMailTmpl, "admin-transfers": adminTransfersTmpl,
		"admin-logs": adminLogsTmpl,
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

func TestTemplatesAccessibilityBasics(t *testing.T) {
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 22 {
		t.Fatalf("embedded template count = %d, want 22", len(entries))
	}
	thTag := regexp.MustCompile(`(?s)<th\b[^>]*>`)
	for _, e := range entries {
		name := e.Name()
		tmplName := strings.TrimSuffix(name, ".html")
		src := templateSource(tmplName)

		if !strings.Contains(src, `<html lang="en">`) {
			t.Errorf("%s: missing <html lang=\"en\">", name)
		}
		if !strings.Contains(src, `class="skip-link"`) {
			t.Errorf("%s: missing skip link class", name)
		}
		if !strings.Contains(src, `href="#main"`) {
			t.Errorf("%s: skip link does not target #main", name)
		}
		if !strings.Contains(src, `id="main"`) || !strings.Contains(src, "<main") {
			t.Errorf("%s: missing <main id=\"main\"> landmark", name)
		}
		if !strings.Contains(src, "</main>") {
			t.Errorf("%s: missing closing </main>", name)
		}
		for _, tag := range thTag.FindAllString(src, -1) {
			if !strings.Contains(tag, `scope="col"`) {
				t.Errorf("%s: th missing scope=\"col\": %s", name, tag)
			}
		}
		skip := strings.Index(src, `class="skip-link"`)
		if skip < 0 {
			continue
		}
		main := strings.Index(src, "<main")
		if main < 0 || skip > main {
			t.Errorf("%s: skip link must precede <main", name)
		}
		for _, marker := range []string{"<form", "<table", "<h1"} {
			if idx := strings.Index(src, marker); idx >= 0 && skip > idx {
				t.Errorf("%s: skip link must precede first %s", name, marker)
			}
		}
	}
}
