package auth

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/logging"
)

// fakeLDAPDirectory records Authenticate calls and returns a canned user or
// error. It is how tests assert that a rejected password never reaches a bind.
type fakeLDAPDirectory struct {
	calls    int
	username string
	password string
	user     LDAPUser
	err      error
}

func (f *fakeLDAPDirectory) Authenticate(_ context.Context, username, password string) (LDAPUser, error) {
	f.calls++
	f.username = username
	f.password = password
	if f.err != nil {
		return LDAPUser{}, f.err
	}
	return f.user, nil
}

type ldapTestSettings struct {
	text  map[string]string
	flags map[string]bool
}

func (s ldapTestSettings) GetString(name string) string {
	if v, ok := s.text[name]; ok {
		return v
	}
	switch name {
	case "LDAP_UID_ATTR":
		return "uid"
	case "LDAP_EMAIL_ATTR":
		return "mail"
	case "LDAP_DISPLAY_NAME_ATTR":
		return "cn"
	case "LDAP_GROUPS_ATTR":
		return "memberOf"
	}
	return ""
}
func (s ldapTestSettings) GetUint16(string) uint16  { return 0 }
func (s ldapTestSettings) GetBool(name string) bool { return s.flags[name] }
func (s ldapTestSettings) GetInt(string) int        { return 0 }
func (s ldapTestSettings) Names() []string          { return nil }

func newFakeLDAPProvider(t *testing.T, dir LDAPDirectory) *LDAPProvider {
	t.Helper()
	p, err := NewLDAPProvider(LDAPConfig{
		URL:       "ldaps://ldap.example:636",
		BaseDN:    "ou=people,dc=example,dc=com",
		Directory: dir,
	})
	if err != nil {
		t.Fatalf("NewLDAPProvider: %v", err)
	}
	return p.(*LDAPProvider)
}

// ldapHandleForm drives p.HandleForm with a url-encoded POST body.
func ldapHandleForm(t *testing.T, p *LDAPProvider, username, password string) (Result, error) {
	t.Helper()
	body := url.Values{}
	body.Set("username", username)
	body.Set("password", password)
	req := httptest.NewRequest("POST", "/login/ldap", strings.NewReader(body.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return p.HandleForm(req, State{})
}

// TestLDAPRejectsEmptyPassword covers M17-02 R3: empty, blank and NUL-bearing
// passwords are refused before any directory call (so no anonymous bind can
// happen). RED: removing rejectEmptyPassword from HandleForm makes the fake
// directory record a call and this test fail.
func TestLDAPRejectsEmptyPassword(t *testing.T) {
	for _, pw := range []string{"", " ", "\t\n", "\x00", "secret\x00tail", "  \x00  "} {
		dir := &fakeLDAPDirectory{}
		p := newFakeLDAPProvider(t, dir)
		_, err := ldapHandleForm(t, p, "alice", pw)
		if err == nil {
			t.Errorf("password %q: HandleForm succeeded, want rejection", pw)
		}
		if err != nil && err.Error() != ldapMessageInvalidCredentials {
			t.Errorf("password %q: error = %q, want generic credentials message", pw, err.Error())
		}
		if dir.calls != 0 {
			t.Errorf("password %q: directory.Authenticate called %d times, want 0", pw, dir.calls)
		}
	}
	// An empty username is refused the same way, before binding.
	dir := &fakeLDAPDirectory{}
	p := newFakeLDAPProvider(t, dir)
	if _, err := ldapHandleForm(t, p, "  ", "secret"); err == nil {
		t.Error("blank username must be rejected")
	}
	if dir.calls != 0 {
		t.Errorf("blank username: directory.Authenticate called %d times, want 0", dir.calls)
	}
}

// TestLDAPRequiresTLSByDefault covers M17-02 R3: a plain ldap:// URL is
// refused unless StartTLS or the explicit insecure override is configured,
// and the override logs exactly one startup warning when the provider is
// registered.
func TestLDAPRequiresTLSByDefault(t *testing.T) {
	base := LDAPConfig{BaseDN: "dc=example,dc=com"}

	cfg := base
	cfg.URL = "ldap://ldap.example:389"
	if _, err := NewLDAPProvider(cfg); err == nil {
		t.Error("plain ldap:// without StartTLS or LDAP_ALLOW_INSECURE must be refused")
	}

	cfg = base
	cfg.URL = "ldaps://ldap.example:636"
	if p, err := NewLDAPProvider(cfg); err != nil {
		t.Errorf("ldaps:// must be accepted: %v", err)
	} else if p.(*LDAPProvider).Insecure() {
		t.Error("ldaps:// must not be reported as insecure")
	}

	cfg = base
	cfg.URL = "ldap://ldap.example:389"
	cfg.StartTLS = true
	if p, err := NewLDAPProvider(cfg); err != nil {
		t.Errorf("ldap:// with StartTLS must be accepted: %v", err)
	} else if p.(*LDAPProvider).Insecure() {
		t.Error("StartTLS must not be reported as insecure")
	}

	cfg = base
	cfg.URL = "ldap://ldap.example:389"
	cfg.AllowInsecure = true
	p, err := NewLDAPProvider(cfg)
	if err != nil {
		t.Fatalf("ldap:// with LDAP_ALLOW_INSECURE=true must be accepted: %v", err)
	}
	if !p.(*LDAPProvider).Insecure() {
		t.Error("the insecure override must mark the provider insecure")
	}

	// Other invalid configurations are refused at construction.
	for _, bad := range []LDAPConfig{
		{URL: "http://ldap.example", BaseDN: "dc=example"},
		{URL: "ldaps://ldap.example"}, // missing base DN
		{URL: "ldaps://ldap.example", BaseDN: "dc=example", BindDN: "cn=svc,dc=example"},
		{URL: "ldaps://ldap.example", BaseDN: "dc=example", UserFilter: "(uid=x)"}, // no placeholder
		{URL: "ldaps://ldap.example", BaseDN: "dc=example", UserFilter: "(&(uid={{username}})"},
	} {
		if _, err := NewLDAPProvider(bad); err == nil {
			t.Errorf("NewLDAPProvider(%+v) succeeded, want error", bad)
		}
	}
}

// TestLDAPFactoryDisabledAndWarning covers the factory contract: disabled or
// incomplete settings disable the provider with one warning, and an insecure
// configuration logs one extra startup warning and no password.
func TestLDAPFactoryDisabledAndWarning(t *testing.T) {
	t.Run("disabled by default", func(t *testing.T) {
		var buf bytes.Buffer
		lg := slog.New(slog.NewTextHandler(&buf, nil))
		reg := NewRegistry()
		reg.Load(ldapTestSettings{}, lg, LDAPFactory())
		if _, ok := reg.Get("ldap"); ok {
			t.Fatal("a disabled LDAP provider must not be registered")
		}
		if !strings.Contains(buf.String(), "ldap login disabled: LDAP_ENABLED") {
			t.Errorf("warning missing from log: %q", buf.String())
		}
		if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
			t.Errorf("expected exactly one warning, got %d: %q", n, buf.String())
		}
	})

	t.Run("insecure override warns once", func(t *testing.T) {
		var buf bytes.Buffer
		lg := slog.New(slog.NewTextHandler(&buf, nil))
		src := ldapTestSettings{
			text: map[string]string{
				"LDAP_URL":           "ldap://ldap.example:389",
				"LDAP_BASE_DN":       "dc=example,dc=com",
				"LDAP_BIND_DN":       "cn=svc,dc=example,dc=com",
				"LDAP_BIND_PASSWORD": "service-secret-password",
			},
			flags: map[string]bool{"LDAP_ENABLED": true, "LDAP_ALLOW_INSECURE": true},
		}
		reg := NewRegistry()
		reg.Load(src, lg, LDAPFactory())
		if _, ok := reg.Get("ldap"); !ok {
			t.Fatalf("insecure LDAP provider was not registered: %s", buf.String())
		}
		out := buf.String()
		if !strings.Contains(out, "insecure bind enabled") {
			t.Errorf("missing insecure warning: %q", out)
		}
		if n := strings.Count(out, "level=WARN"); n != 1 {
			t.Errorf("expected exactly one warning, got %d: %q", n, out)
		}
		if strings.Contains(out, "service-secret-password") {
			t.Errorf("bind password leaked to the log: %q", out)
		}
	})

	t.Run("secure configuration does not warn", func(t *testing.T) {
		var buf bytes.Buffer
		lg := slog.New(slog.NewTextHandler(&buf, nil))
		src := ldapTestSettings{
			text: map[string]string{
				"LDAP_URL":     "ldaps://ldap.example:636",
				"LDAP_BASE_DN": "dc=example,dc=com",
			},
			flags: map[string]bool{"LDAP_ENABLED": true},
		}
		reg := NewRegistry()
		reg.Load(src, lg, LDAPFactory())
		if _, ok := reg.Get("ldap"); !ok {
			t.Fatalf("secure LDAP provider was not registered: %s", buf.String())
		}
		if strings.Contains(buf.String(), "level=WARN") {
			t.Errorf("secure configuration must not warn: %q", buf.String())
		}
	})
}

// TestLDAPHandleFormReturnsCredential covers the bind result: the credential
// is type ldap scoped to the directory DN, profile fields come from the
// directory, and directory failures are shown as a generic message whose
// cause never appears in the user-facing error text.
func TestLDAPHandleFormReturnsCredential(t *testing.T) {
	dir := &fakeLDAPDirectory{user: LDAPUser{
		DN:          "uid=alice,ou=people,dc=example,dc=com",
		DisplayName: "Alice Example",
		Email:       "alice@example.com",
		Groups:      []string{"staff", "ops"},
	}}
	p := newFakeLDAPProvider(t, dir)
	res, err := ldapHandleForm(t, p, "alice", "correct horse battery staple")
	if err != nil {
		t.Fatalf("HandleForm: %v", err)
	}
	if dir.calls != 1 || dir.username != "alice" || dir.password != "correct horse battery staple" {
		t.Errorf("directory got (%d calls, %q, %q)", dir.calls, dir.username, dir.password)
	}
	wantCred := types.Credential{Type: types.LDAPCredential, ScopedID: dir.user.DN}
	if res.Credential != wantCred {
		t.Errorf("credential = %+v, want %+v", res.Credential, wantCred)
	}
	if res.DisplayName != "Alice Example" || res.Email != "alice@example.com" {
		t.Errorf("profile = %q / %q", res.DisplayName, res.Email)
	}
	if len(res.Groups) != 2 || res.Groups[0] != "staff" || res.Groups[1] != "ops" {
		t.Errorf("groups = %v", res.Groups)
	}

	// An invalid-credentials error is mapped to the generic message.
	dir.err = errLDAPInvalidCredentials
	if _, err := ldapHandleForm(t, p, "alice", "wrong"); err == nil || err.Error() != ldapMessageInvalidCredentials {
		t.Errorf("invalid credentials: error = %v, want %q", err, ldapMessageInvalidCredentials)
	}
	// A directory outage keeps the detail only on the Go cause, never on the
	// user-facing message.
	dir.err = errors.New("dial tcp 10.0.0.5:636: connection refused; secret-dir-detail")
	_, err = ldapHandleForm(t, p, "alice", "wrong")
	var pe *ProviderError
	if !errors.As(err, &pe) {
		t.Fatalf("directory error = %v, want *ProviderError", err)
	}
	if strings.Contains(err.Error(), "secret-dir-detail") || strings.Contains(err.Error(), "10.0.0.5") {
		t.Errorf("user-facing error leaks directory detail: %q", err.Error())
	}
	if pe.Cause == nil || !strings.Contains(pe.Cause.Error(), "secret-dir-detail") {
		t.Errorf("cause lost the operator detail: %v", pe.Cause)
	}
}

// TestLDAPDirectoryFilterAndTLS covers the pure production helpers: the search
// filter comes from configuration with the username escaped as a filter value,
// and the default TLS config verifies against the system roots with TLS 1.2+.
func TestLDAPDirectoryFilterAndTLS(t *testing.T) {
	dir := newLDAPDirectory(LDAPConfig{
		UIDAttr:    "uid",
		UserFilter: "(&(objectClass=person)(uid={{username}}))",
	})
	f := dir.userFilter(`bob)(uid=*`)
	if strings.Contains(f, "bob)(uid=*") {
		t.Fatalf("raw username spliced into filter: %q", f)
	}
	if !strings.Contains(f, `bob\29\28uid=\2a`) {
		t.Errorf("username not escaped as an LDAP filter value: %q", f)
	}
	if _, err := ldap.CompileFilter(f); err != nil {
		t.Errorf("escaped filter does not compile: %v (%q)", err, f)
	}
	def := newLDAPDirectory(LDAPConfig{UIDAttr: "uid"})
	if got := def.userFilter("alice"); got != "(uid=alice)" {
		t.Errorf("default filter = %q, want (uid=alice)", got)
	}

	tc := dir.tlsConfigFor("ldap.example.com")
	if tc.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %x, want TLS 1.2", tc.MinVersion)
	}
	if tc.ServerName != "ldap.example.com" {
		t.Errorf("ServerName = %q, want ldap.example.com", tc.ServerName)
	}
	if tc.RootCAs != nil {
		t.Error("default TLS config must use the system roots (nil RootCAs)")
	}
	// A test config is cloned, filling only an empty ServerName.
	custom := &tls.Config{MinVersion: tls.VersionTLS13}
	dir.cfg.TLSConfig = custom
	got := dir.tlsConfigFor("ldap.example.com")
	if got == custom || got.MinVersion != tls.VersionTLS13 || got.ServerName != "ldap.example.com" {
		t.Errorf("custom TLS config not cloned/filled: %+v", got)
	}
}

func TestLDAPProviderIdentity(t *testing.T) {
	var p Provider = newFakeLDAPProvider(t, &fakeLDAPDirectory{})
	if p.Type() != string(types.LDAPCredential) {
		t.Errorf("Type() = %q", p.Type())
	}
	fp, ok := p.(FormProvider)
	if !ok {
		t.Fatal("LDAPProvider must implement FormProvider")
	}
	if fp.FormAction() != "/login/ldap" {
		t.Errorf("FormAction() = %q", fp.FormAction())
	}
	if u, err := p.LoginURL(State{}); err != nil || u != "/login/ldap" {
		t.Errorf("LoginURL() = %q, %v", u, err)
	}
	if named, ok := p.(DisplayNamer); !ok || named.DisplayName() != "LDAP" {
		t.Error("LDAPProvider must implement DisplayNamer with label LDAP")
	}
	if _, err := p.HandleCallback(httptest.NewRequest("GET", "/login/ldap/callback", nil), State{}); err == nil {
		t.Error("HandleCallback must refuse: LDAP has no redirect callback")
	}
	if got := logging.Secret("x").Reveal(); got != "x" {
		t.Fatal("sanity check for logging.Secret")
	}
}
