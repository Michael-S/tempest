package settings

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"capnproto.org/go/capnp/v3/std/capnp/schema"
	"zenhack.net/go/tempest/capnp/settings"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/diskquota"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/util"
)

// Storage is the database-backed half of a layered Source. *database.DB
// implements it; the settings package does not import the database so that
// tests can substitute a map.
type Storage interface {
	// SettingValue returns the stored override for name. ok is false when
	// there is no row, which is different from a stored empty string.
	SettingValue(name string) (value string, ok bool, err error)

	// SettingNames returns the names of every stored override.
	SettingNames() ([]string, error)

	// SetSettingValue inserts or replaces an override. updatedBy may be
	// empty for headless writes (CLI, import).
	SetSettingValue(name, value, updatedBy string) error
}

// Layered is a Source that reads env > database > capnp default, in that
// order. Env wins so an operator can always override a value that an admin
// stored in the database; this is the existing contract, documented rather
// than reversed.
//
// Reads run per request (live-editable settings); there is no cache. A
// database error is fatal, matching the environment parser's behaviour for a
// malformed value.
type Layered struct {
	env func(string) string
	db  Storage
}

// NewLayered returns a Source backed by db and the process environment.
func NewLayered(db Storage) *Layered {
	return newLayered(os.Getenv, db)
}

// NewLayeredWithEnv is NewLayered with an injectable environment lookup. It
// is for CLI callers (M5-05b's health-check probe) that must read the
// service's environment from its EnvironmentFile rather than from their own
// process environment.
func NewLayeredWithEnv(env func(string) string, db Storage) *Layered {
	return newLayered(env, db)
}

// newLayered is the test seam: env is consulted first and must return "" for
// an unset variable (the same "empty means unset" contract as Environ).
func newLayered(env func(string) string, db Storage) *Layered {
	return &Layered{env: env, db: db}
}

// raw resolves name through all three layers without type-checking.
func (l *Layered) raw(name string) string {
	if _, ok := settingsInfo[name]; !ok {
		panic("No such setting: " + name)
	}
	if v := l.env(name); v != "" {
		return v
	}
	if l.db != nil {
		v, ok, err := l.db.SettingValue(name)
		if err != nil {
			util.Chkfatal(err)
		}
		if ok {
			return v
		}
	}
	return settingDefaults[name]
}

func (l *Layered) GetString(name string) string {
	getSettingInfo(name, schema.Type_Which_text)
	return l.raw(name)
}

func (l *Layered) GetUint16(name string) uint16 {
	getSettingInfo(name, schema.Type_Which_uint16)
	u64, err := strconv.ParseUint(l.raw(name), 10, 16)
	util.Chkfatal(err)
	return uint16(u64)
}

func (l *Layered) GetBool(name string) bool {
	getSettingInfo(name, schema.Type_Which_bool)
	val, err := strconv.ParseBool(l.raw(name))
	util.Chkfatal(err)
	return val
}

// GetInt reads a numeric setting as an int. Unlike the typed getters this
// accepts text settings whose value is decimal (ports are text in the schema),
// as well as the integer schema types.
func (l *Layered) GetInt(name string) int {
	getSettingInfoAny(name)
	val, err := strconv.Atoi(strings.TrimSpace(l.raw(name)))
	util.Chkfatal(err)
	return val
}

// Names returns every setting an admin could edit: the schema's adminSettings
// (which includes settings still at their default) plus any stored row for a
// name that has since disappeared from the schema. Sorted.
func (l *Layered) Names() []string {
	names := make(map[string]struct{}, len(settingsInfo))
	for name := range settingsInfo {
		names[name] = struct{}{}
	}
	if l.db != nil {
		stored, err := l.db.SettingNames()
		if err != nil {
			util.Chkfatal(err)
		}
		for _, name := range stored {
			names[name] = struct{}{}
		}
	}
	ret := make([]string, 0, len(names))
	for name := range names {
		ret = append(ret, name)
	}
	sort.Strings(ret)
	return ret
}

// MutableSource is a Source that can also write overrides. It is deliberately
// not part of Source: every read-only fake would otherwise have to grow a
// mutator.
type MutableSource interface {
	Source
	Set(name, value string) error
}

// Set stores an override with no account attribution. Use SetAs from an
// authenticated admin request so the audit trail records who changed what.
func (l *Layered) Set(name, value string) error {
	return l.SetAs(name, value, "")
}

// SetAs stores an override and records updatedBy (empty for headless writes).
// Restart-required settings may be written; RestartRequired reports that the
// new value takes effect on the next start rather than rejecting the write.
func (l *Layered) SetAs(name, value, updatedBy string) error {
	if _, ok := settingsInfo[name]; !ok {
		return fmt.Errorf("settings: no such setting %q", name)
	}
	if err := validateValue(name, value); err != nil {
		return err
	}
	if l.db == nil {
		return fmt.Errorf("settings: %s is read-only (no database storage)", name)
	}
	return l.db.SetSettingValue(name, value, updatedBy)
}

// DisplayString returns name's value for an admin UI: secrets are redacted to
// "<set>" (or "" when unset). Use this, not GetString, anywhere a value is
// about to be rendered or sent to a client.
func (l *Layered) DisplayString(name string) string {
	v := l.raw(name)
	if IsSecret(name) {
		if v == "" {
			return ""
		}
		return "<set>"
	}
	return v
}

// IsSecret reports whether the setting is write-only: reading it through a
// display path must never reveal the value. The naming convention is the
// contract; logging owns the rule because the same predicate decides which
// log attributes are redacted.
func IsSecret(name string) bool {
	return logging.IsSecret(name)
}

// App-index document formats accepted by APP_INDEX_FORMAT.
const (
	// AppIndexFormatSigned is the default: the index carries an inline
	// Ed25519 signature verified with APP_INDEX_PUBLIC_KEY.
	AppIndexFormatSigned = "signed"
	// AppIndexFormatSandstormMarket is the legacy unsigned Sandstorm App
	// Market index format (M11-01).
	AppIndexFormatSandstormMarket = "sandstorm-market"
)

// restartRequiredSettings are read once at startup (listeners, TLS, the
// canonical URL). A stored change is allowed, but it takes effect only on the
// next start.
var restartRequiredSettings = map[string]bool{
	"BASE_URL":        true,
	"BIND_ADDRESS":    true,
	"HTTP_PORT":       true,
	"HTTPS_PORT":      true,
	"HTTPS_CERT_FILE": true,
	"HTTPS_KEY_FILE":  true,
	// HTTP/3 binds its UDP listener at startup (M15-01).
	"HTTP3_ENABLED": true,
	// The inbound SMTP listener is started at startup when a domain is
	// configured (M17-05); changing the bind address or TLS files needs a
	// restart. The domain itself is also read at startup for the listener.
	"INBOUND_MAIL_DOMAIN":        true,
	"INBOUND_SMTP_LISTEN":        true,
	"INBOUND_SMTP_TLS_CERT_FILE": true,
	"INBOUND_SMTP_TLS_KEY_FILE":  true,
	// ACME config feeds certificate acquisition, which happens at startup.
	"ACME_DIRECTORY_URL": true,
	"ACME_DNS_PROVIDER":  true,
	"ACME_EMAIL":         true,
	// OAuth client settings are read when the login providers are built at
	// startup (M3-05), and OAUTH_REDIRECT_BASE feeds those redirect URLs.
	"GOOGLE_CLIENT_ID":     true,
	"GOOGLE_CLIENT_SECRET": true,
	"GITHUB_CLIENT_ID":     true,
	"GITHUB_CLIENT_SECRET": true,
	"OAUTH_REDIRECT_BASE":  true,
	// Generic OIDC provider settings (M17-01) are also read when the login
	// providers are built at startup.
	"OIDC_ENABLED":                true,
	"OIDC_ISSUER_URL":             true,
	"OIDC_CLIENT_ID":              true,
	"OIDC_CLIENT_SECRET":          true,
	"OIDC_SCOPES":                 true,
	"OIDC_AUTHORIZATION_ENDPOINT": true,
	"OIDC_TOKEN_ENDPOINT":         true,
	"OIDC_USERINFO_ENDPOINT":      true,
	"OIDC_JWKS_ENDPOINT":          true,
	"OIDC_DISPLAY_NAME":           true,
	// LDAP provider settings (M17-02) are read when the provider is built at
	// startup too.
	"LDAP_ENABLED":           true,
	"LDAP_URL":               true,
	"LDAP_STARTTLS":          true,
	"LDAP_ALLOW_INSECURE":    true,
	"LDAP_BIND_DN":           true,
	"LDAP_BIND_PASSWORD":     true,
	"LDAP_BASE_DN":           true,
	"LDAP_USER_FILTER":       true,
	"LDAP_UID_ATTR":          true,
	"LDAP_EMAIL_ATTR":        true,
	"LDAP_DISPLAY_NAME_ATTR": true,
	"LDAP_GROUPS_ATTR":       true,
	// SAML provider settings (M17-03) are also read when the login providers
	// are built at startup.
	"SAML_ENABLED":           true,
	"SAML_IDP_METADATA_URL":  true,
	"SAML_IDP_METADATA_FILE": true,
	"SAML_IDP_ENTITY_ID":     true,
	"SAML_IDP_SSO_URL":       true,
	"SAML_IDP_CERT":          true,
	"SAML_SP_ENTITY_ID":      true,
	"SAML_NAMEID_ATTR":       true,
	"SAML_EMAIL_ATTR":        true,
	"SAML_DISPLAY_NAME_ATTR": true,
	"SAML_GROUPS_ATTR":       true,
	// Demo mode (M5-07): the reset job is started at startup and reads its
	// interval then. OFFLINE_MODE is read per check, though ACME also reads
	// it during startup TLS setup (a change applies on the next restart).
	"DEMO_MODE":           true,
	"DEMO_RESET_INTERVAL": true,
}

// RestartRequired reports whether a change to name only takes effect after a
// restart. Live-editable settings return false and are read per request.
func RestartRequired(name string) bool {
	return restartRequiredSettings[name]
}

// Origin values reported by Layered.Origin. The admin settings page shows
// where the effective value comes from, which is what explains why editing a
// setting that is also set in the environment appears to do nothing.
const (
	OriginEnv     = "env"
	OriginDB      = "db"
	OriginDefault = "default"
)

// Origin reports which layer supplies name's effective value: OriginEnv,
// OriginDB, or OriginDefault. It mirrors raw's lookup order, so a stored
// override that the environment shadows still reports "env". A stored name
// that is no longer in the schema reports OriginDB (there is nothing else it
// could come from).
func (l *Layered) Origin(name string) string {
	if _, ok := settingsInfo[name]; !ok {
		return OriginDB
	}
	if l.env(name) != "" {
		return OriginEnv
	}
	if l.db != nil {
		_, ok, err := l.db.SettingValue(name)
		if err != nil {
			util.Chkfatal(err)
		}
		if ok {
			return OriginDB
		}
	}
	return OriginDefault
}

// Default returns name's schema default rendered as text ("" when the schema
// declares none). The admin settings page shows it next to the current value.
func Default(name string) string {
	return settingDefaults[name]
}

// Known reports whether name is declared in settings.capnp. Names() also
// returns stored overrides for names that have since disappeared from the
// schema; those are shown read-only, because they cannot be validated.
func Known(name string) bool {
	_, ok := settingsInfo[name]
	return ok
}

// TypeName is the schema-declared type of name in human terms: "text",
// "bool" or "int". Unknown names report "unknown".
func TypeName(name string) string {
	s, ok := settingsInfo[name]
	if !ok {
		return "unknown"
	}
	typ, err := s.Type()
	if err != nil {
		return "unknown"
	}
	switch typ.Which() {
	case schema.Type_Which_text:
		return "text"
	case schema.Type_Which_bool:
		return "bool"
	case schema.Type_Which_int8, schema.Type_Which_int16,
		schema.Type_Which_int32, schema.Type_Which_int64,
		schema.Type_Which_uint8, schema.Type_Which_uint16,
		schema.Type_Which_uint32, schema.Type_Which_uint64:
		return "int"
	default:
		return "unknown"
	}
}

// Validate reports whether value is acceptable for name without storing it.
// It is the same check SetAs applies, exported so a caller that writes several
// settings in one transaction (the admin page) can validate the whole form
// before touching the database.
func Validate(name, value string) error {
	if !Known(name) {
		return fmt.Errorf("settings: no such setting %q", name)
	}
	return validateValue(name, value)
}

// validateValue checks that value parses as the schema-declared type. It
// deliberately does not reject an empty string: several text settings default
// to "" (BIND_ADDRESS), so empty is a legitimate value.
func validateValue(name, value string) error {
	s := settingsInfo[name]
	typ, err := s.Type()
	if err != nil {
		return err
	}
	switch typ.Which() {
	case schema.Type_Which_text:
		switch name {
		case "APP_INDEX_FORMAT":
			switch value {
			case AppIndexFormatSigned, AppIndexFormatSandstormMarket:
				return nil
			default:
				return fmt.Errorf("settings: APP_INDEX_FORMAT must be %q or %q, got %q",
					AppIndexFormatSigned, AppIndexFormatSandstormMarket, value)
			}
		case "UPDATE_CHANNEL":
			switch value {
			case "", "stable", "beta":
				return nil
			default:
				return fmt.Errorf("settings: UPDATE_CHANNEL must be %q or %q, got %q",
					"stable", "beta", value)
			}
		case "MEMORY_MAX":
			return cgroup.ValidateMemoryMax(value)
		case "CPU_MAX":
			return cgroup.ValidateCPUMax(value)
		case "PIDS_MAX":
			return cgroup.ValidatePidsMax(value)
		case "DISK_QUOTA_BYTES":
			return diskquota.ValidateQuota(value)
		case "TRANSFERS_MAX_BYTES":
			if value == "" {
				return nil
			}
			if n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err != nil || n == 0 {
				return fmt.Errorf("settings: TRANSFERS_MAX_BYTES must be a positive byte count, got %q", value)
			}
			return nil
		case "GRAIN_STANDBY_TIMEOUT":
			_, err := ParseStandbyTimeout(value)
			return err
		case "TRANSFERS_MAX_ACTIVE":
			if value == "" {
				return nil
			}
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err != nil || n <= 0 {
				return fmt.Errorf("settings: TRANSFERS_MAX_ACTIVE must be a positive integer, got %q", value)
			}
			return nil
		}
		return nil
	case schema.Type_Which_bool:
		if _, err := strconv.ParseBool(value); err != nil {
			return fmt.Errorf("settings: %s expects a bool: %w", name, err)
		}
		return nil
	case schema.Type_Which_int8, schema.Type_Which_int16,
		schema.Type_Which_int32, schema.Type_Which_int64,
		schema.Type_Which_uint8, schema.Type_Which_uint16,
		schema.Type_Which_uint32, schema.Type_Which_uint64:
		if _, err := strconv.ParseInt(value, 10, 64); err != nil {
			return fmt.Errorf("settings: %s expects an integer: %w", name, err)
		}
		return nil
	default:
		return fmt.Errorf("settings: %s has unsupported type %s", name, typ.Which())
	}
}

// getSettingInfoAny is getSettingInfo without the type assertion, for callers
// that accept more than one schema type.
func getSettingInfoAny(name string) settings.Setting {
	s, ok := settingsInfo[name]
	if !ok {
		panic("No such setting: " + name)
	}
	return s
}

// defaultString renders a setting's schema default as text. It is called from
// init in settings.go, so every known setting has an entry in settingDefaults
// ("" when the schema declares no default).
func defaultString(s settings.Setting) (string, bool) {
	if !s.HasDefault() {
		return "", false
	}
	def, err := s.Default()
	util.Chkfatal(err)
	typ, err := s.Type()
	util.Chkfatal(err)
	switch typ.Which() {
	case schema.Type_Which_text:
		v, err := def.Text()
		util.Chkfatal(err)
		return v, true
	case schema.Type_Which_bool:
		return strconv.FormatBool(def.Bool()), true
	case schema.Type_Which_int8:
		return strconv.FormatInt(int64(def.Int8()), 10), true
	case schema.Type_Which_int16:
		return strconv.FormatInt(int64(def.Int16()), 10), true
	case schema.Type_Which_int32:
		return strconv.FormatInt(int64(def.Int32()), 10), true
	case schema.Type_Which_int64:
		return strconv.FormatInt(def.Int64(), 10), true
	case schema.Type_Which_uint8:
		return strconv.FormatUint(uint64(def.Uint8()), 10), true
	case schema.Type_Which_uint16:
		return strconv.FormatUint(uint64(def.Uint16()), 10), true
	case schema.Type_Which_uint32:
		return strconv.FormatUint(uint64(def.Uint32()), 10), true
	case schema.Type_Which_uint64:
		return strconv.FormatUint(def.Uint64(), 10), true
	default:
		panic(fmt.Sprintf("settings: no default encoding for type %s", typ.Which()))
	}
}
