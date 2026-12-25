package settings

import (
	"sort"
	"testing"
)

// fakeStorage is an in-memory Storage. A missing key is "no override", while
// a key mapped to "" is a stored empty value.
type fakeStorage struct {
	values     map[string]string
	lastSetBy  string
	lastSetVal string
}

func newFakeStorage(values map[string]string) *fakeStorage {
	if values == nil {
		values = map[string]string{}
	}
	return &fakeStorage{values: values}
}

func (f *fakeStorage) SettingValue(name string) (string, bool, error) {
	v, ok := f.values[name]
	return v, ok, nil
}

func (f *fakeStorage) SettingNames() ([]string, error) {
	names := make([]string, 0, len(f.values))
	for name := range f.values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func (f *fakeStorage) SetSettingValue(name, value, updatedBy string) error {
	f.values[name] = value
	f.lastSetVal = value
	f.lastSetBy = updatedBy
	return nil
}

func envFromMap(vals map[string]string) func(string) string {
	return func(name string) string { return vals[name] }
}

func TestEnvOverridesDB(t *testing.T) {
	db := newFakeStorage(map[string]string{"BASE_URL": "https://db.example"})
	src := newLayered(envFromMap(map[string]string{"BASE_URL": "https://env.example"}), db)
	if got := src.GetString("BASE_URL"); got != "https://env.example" {
		t.Fatalf("GetString(BASE_URL) = %q, want the env value", got)
	}

	// Unset env means the database wins.
	src = newLayered(envFromMap(nil), db)
	if got := src.GetString("BASE_URL"); got != "https://db.example" {
		t.Fatalf("GetString(BASE_URL) = %q, want the database value", got)
	}
}

func TestDBOverridesDefault(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(nil))
	if got := src.GetString("BASE_URL"); got != "http://local.sandstorm.io" {
		t.Fatalf("GetString(BASE_URL) = %q, want the schema default", got)
	}

	src = newLayered(envFromMap(nil), newFakeStorage(map[string]string{
		"BASE_URL": "https://stored.example",
	}))
	if got := src.GetString("BASE_URL"); got != "https://stored.example" {
		t.Fatalf("GetString(BASE_URL) = %q, want the database value", got)
	}
}

// An empty string is a valid stored value; it must not fall through to the
// schema default the way an unset environment variable does.
func TestEmptyDBValueIsNotUnset(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(map[string]string{
		"HTTP_PORT": "",
	}))
	if got := src.GetString("HTTP_PORT"); got != "" {
		t.Fatalf("GetString(HTTP_PORT) = %q, want the stored empty value", got)
	}
}

func TestSecretReadRedacted(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(map[string]string{
		"SMTP_PASSWORD": "hunter2",
		"SMTP_HOST":     "smtp.example",
	}))
	if got := src.DisplayString("SMTP_PASSWORD"); got != "<set>" {
		t.Fatalf("DisplayString(SMTP_PASSWORD) = %q, want <set>", got)
	}
	// The value is still available to internal callers such as SMTP delivery.
	if got := src.GetString("SMTP_PASSWORD"); got != "hunter2" {
		t.Fatalf("GetString(SMTP_PASSWORD) = %q, want the real value", got)
	}
	if got := src.DisplayString("SMTP_HOST"); got != "smtp.example" {
		t.Fatalf("DisplayString(SMTP_HOST) = %q, want the real value", got)
	}

	// An unset secret reads as "" even on the display path.
	unset := newLayered(envFromMap(nil), newFakeStorage(nil))
	if got := unset.DisplayString("SMTP_PASSWORD"); got != "" {
		t.Fatalf("DisplayString(unset SMTP_PASSWORD) = %q, want empty", got)
	}
}

func TestRestartRequiredSetting(t *testing.T) {
	for _, name := range []string{
		"BASE_URL", "BIND_ADDRESS", "HTTP_PORT", "HTTPS_PORT",
		"HTTPS_CERT_FILE", "HTTPS_KEY_FILE",
		// M3-05: providers are built at startup.
		"GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET",
		"GITHUB_CLIENT_ID", "GITHUB_CLIENT_SECRET", "OAUTH_REDIRECT_BASE",
		// M17-01: the OIDC provider is built at startup too.
		"OIDC_ENABLED", "OIDC_ISSUER_URL", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET",
		"OIDC_SCOPES", "OIDC_AUTHORIZATION_ENDPOINT", "OIDC_TOKEN_ENDPOINT",
		"OIDC_USERINFO_ENDPOINT", "OIDC_JWKS_ENDPOINT", "OIDC_DISPLAY_NAME",
		// M17-02: the LDAP provider is built at startup too.
		"LDAP_ENABLED", "LDAP_URL", "LDAP_STARTTLS", "LDAP_ALLOW_INSECURE",
		"LDAP_BIND_DN", "LDAP_BIND_PASSWORD", "LDAP_BASE_DN", "LDAP_USER_FILTER",
		"LDAP_UID_ATTR", "LDAP_EMAIL_ATTR", "LDAP_DISPLAY_NAME_ATTR", "LDAP_GROUPS_ATTR",
		// M17-03: the SAML provider is built at startup too.
		"SAML_ENABLED", "SAML_IDP_METADATA_URL", "SAML_IDP_METADATA_FILE",
		"SAML_IDP_ENTITY_ID", "SAML_IDP_SSO_URL", "SAML_IDP_CERT",
		"SAML_SP_ENTITY_ID", "SAML_NAMEID_ATTR", "SAML_EMAIL_ATTR",
		"SAML_DISPLAY_NAME_ATTR", "SAML_GROUPS_ATTR",
	} {
		if !RestartRequired(name) {
			t.Errorf("RestartRequired(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"TRUST_PROXY", "SMTP_HOST"} {
		if RestartRequired(name) {
			t.Errorf("RestartRequired(%q) = true, want false", name)
		}
	}
}

func TestNamesIncludesDefaultsAndDB(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(map[string]string{
		"REMOVED_SETTING": "stale",
	}))
	names := src.Names()
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	// A schema name still at its default is listed...
	if !set["BASE_URL"] {
		t.Error("Names() is missing BASE_URL (a schema default)")
	}
	// ...and so is a stored row whose name is no longer in the schema, so
	// the admin page can offer to delete it.
	if !set["REMOVED_SETTING"] {
		t.Error("Names() is missing the stored REMOVED_SETTING row")
	}
	if !sort.StringsAreSorted(names) {
		t.Error("Names() is not sorted")
	}
}

func TestSetRejectsUnknownAndBadType(t *testing.T) {
	db := newFakeStorage(nil)
	src := newLayered(envFromMap(nil), db)

	if err := src.Set("NOT_A_SETTING", "x"); err == nil {
		t.Error("Set(unknown) returned nil, want an error")
	}
	if err := src.Set("TRUST_PROXY", "yes-please"); err == nil {
		t.Error("Set(TRUST_PROXY, non-bool) returned nil, want an error")
	}
	if err := src.SetAs("TRUST_PROXY", "true", "acct_alice"); err != nil {
		t.Fatalf("SetAs(TRUST_PROXY) = %v", err)
	}
	if db.lastSetVal != "true" || db.lastSetBy != "acct_alice" {
		t.Fatalf("stored (%q, by %q), want (true, acct_alice)",
			db.lastSetVal, db.lastSetBy)
	}
	if !src.GetBool("TRUST_PROXY") {
		t.Error("GetBool(TRUST_PROXY) = false after a stored true")
	}
}

// TestHTTP3Setting: HTTP3_ENABLED is an opt-in, restart-required boolean
// (M15-01 R2).
func TestHTTP3Setting(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(nil))
	if src.GetBool("HTTP3_ENABLED") {
		t.Error("HTTP3_ENABLED schema default = true, want false")
	}
	src = newLayered(envFromMap(map[string]string{"HTTP3_ENABLED": "true"}), newFakeStorage(nil))
	if !src.GetBool("HTTP3_ENABLED") {
		t.Error("HTTP3_ENABLED env override = false, want true")
	}
	if !RestartRequired("HTTP3_ENABLED") {
		t.Error("RestartRequired(HTTP3_ENABLED) = false, want true")
	}
}

// TestHTTP3SettingListed covers M15-03 R3: HTTP3_ENABLED is part of the
// schema's admin settings (Names()), so it appears on the admin settings page,
// and its default is false.
func TestHTTP3SettingListed(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(nil))
	found := false
	for _, name := range src.Names() {
		if name == "HTTP3_ENABLED" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Names() is missing HTTP3_ENABLED; it would not appear on /admin/settings")
	}
	if src.GetBool("HTTP3_ENABLED") {
		t.Error("HTTP3_ENABLED schema default = true, want false")
	}
}

func TestGetIntParsesTextSetting(t *testing.T) {
	src := newLayered(envFromMap(nil), newFakeStorage(map[string]string{
		"HTTP_PORT": "8080",
	}))
	if got := src.GetInt("HTTP_PORT"); got != 8080 {
		t.Fatalf("GetInt(HTTP_PORT) = %d, want 8080", got)
	}
}
