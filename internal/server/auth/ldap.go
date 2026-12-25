package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-ldap/ldap/v3"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/settings"
)

const (
	// ldapDefaultTimeout bounds dial, StartTLS, bind and search. A stuck
	// directory must not hold a login request (or the server) indefinitely.
	ldapDefaultTimeout = 10 * time.Second

	// ldapUsernamePlaceholder is the placeholder LDAP_USER_FILTER must
	// contain. It is replaced with the escaped submitted username.
	ldapUsernamePlaceholder = "{{username}}"

	// ldapDefaultDisplayName is the login/signup button label.
	ldapDefaultDisplayName = "LDAP"

	// ldapMessageInvalidCredentials is the only credential error a user sees,
	// whether the directory rejected the password, the search found no user,
	// or the directory was unreachable. It does not distinguish the cases, so
	// it cannot be used to enumerate accounts or probe the directory.
	ldapMessageInvalidCredentials = "invalid username or password"

	// ldapMessageDirectoryDown is shown when the directory cannot be reached.
	// It reveals no host, error code or directory text.
	ldapMessageDirectoryDown = "the login directory is unavailable; try again later"
)

var (
	// errLDAPInvalidCredentials means the submitted credentials were not
	// accepted (or the user entry could not be resolved to exactly one row).
	errLDAPInvalidCredentials = errors.New("ldap: invalid credentials")

	// errLDAPDirectoryDown means the directory could not be reached or
	// returned an error that is not a credential refusal.
	errLDAPDirectoryDown = errors.New("ldap: directory unavailable")
)

// LDAPUser is the directory record returned by a successful bind and search.
// DN is the stable directory id stored as the credential's scoped id.
type LDAPUser struct {
	DN          string
	DisplayName string
	Email       string
	Groups      []string
}

// LDAPDirectory is the directory operation the LDAP provider performs. The
// production implementation talks to the directory over go-ldap; tests
// substitute a fake to assert that a rejected password never reaches a bind
// and to inject directory errors.
type LDAPDirectory interface {
	Authenticate(ctx context.Context, username, password string) (LDAPUser, error)
}

// LDAPConfig configures the LDAP login provider. Empty attributes take the
// schema defaults. Directory and TLSConfig exist so tests can substitute a
// fake directory and a test certificate; production uses go-ldap and the
// system roots.
type LDAPConfig struct {
	URL             string
	StartTLS        bool
	AllowInsecure   bool
	BindDN          string
	BindPassword    logging.Secret
	BaseDN          string
	UserFilter      string
	UIDAttr         string
	EmailAttr       string
	DisplayNameAttr string
	GroupsAttr      string
	Timeout         time.Duration

	// TLSConfig, when non-nil, replaces the default system-root TLS config
	// (minimum TLS 1.2, server name from LDAP_URL). Tests use it for a
	// self-signed test directory.
	TLSConfig *tls.Config

	// Directory, when non-nil, replaces the go-ldap directory client.
	Directory LDAPDirectory
}

// LDAPProvider implements Provider and FormProvider for an LDAP directory.
// It binds per login with the submitted password and discards it; only the
// user's DN, profile fields and group names leave HandleForm.
type LDAPProvider struct {
	cfg      LDAPConfig
	dir      LDAPDirectory
	insecure bool
}

// LDAPFactory builds the LDAP provider from settings. Disabled or incomplete
// settings return an error so Registry.Load logs one warning and installs no
// routes.
func LDAPFactory() Factory {
	return Factory{
		Type: string(types.LDAPCredential),
		Build: func(src settings.Source) (Provider, error) {
			if !src.GetBool("LDAP_ENABLED") {
				return nil, &MissingSettingsError{Names: []string{"LDAP_ENABLED"}}
			}
			var missing []string
			urlText := strings.TrimSpace(src.GetString("LDAP_URL"))
			if urlText == "" {
				missing = append(missing, "LDAP_URL")
			}
			baseDN := strings.TrimSpace(src.GetString("LDAP_BASE_DN"))
			if baseDN == "" {
				missing = append(missing, "LDAP_BASE_DN")
			}
			bindDN := strings.TrimSpace(src.GetString("LDAP_BIND_DN"))
			bindPassword := logging.Secret(src.GetString("LDAP_BIND_PASSWORD"))
			if bindDN != "" && bindPassword.Reveal() == "" {
				missing = append(missing, "LDAP_BIND_PASSWORD")
			}
			if len(missing) > 0 {
				return nil, &MissingSettingsError{Names: missing}
			}
			cfg := LDAPConfig{
				URL:             urlText,
				StartTLS:        src.GetBool("LDAP_STARTTLS"),
				AllowInsecure:   src.GetBool("LDAP_ALLOW_INSECURE"),
				BindDN:          bindDN,
				BindPassword:    bindPassword,
				BaseDN:          baseDN,
				UserFilter:      strings.TrimSpace(src.GetString("LDAP_USER_FILTER")),
				UIDAttr:         strings.TrimSpace(src.GetString("LDAP_UID_ATTR")),
				EmailAttr:       strings.TrimSpace(src.GetString("LDAP_EMAIL_ATTR")),
				DisplayNameAttr: strings.TrimSpace(src.GetString("LDAP_DISPLAY_NAME_ATTR")),
				GroupsAttr:      strings.TrimSpace(src.GetString("LDAP_GROUPS_ATTR")),
			}
			return NewLDAPProvider(cfg)
		},
	}
}

// NewLDAPProvider validates cfg and returns the provider. Configuration
// errors (bad URL, plaintext without the explicit override, malformed filter)
// are returned so the factory disables the provider with one warning.
func NewLDAPProvider(cfg LDAPConfig) (Provider, error) {
	cfg.URL = strings.TrimSpace(cfg.URL)
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "ldap" && u.Scheme != "ldaps") || u.Host == "" {
		return nil, fmt.Errorf("LDAP_URL must be an ldap:// or ldaps:// URL with a host")
	}
	cfg.BaseDN = strings.TrimSpace(cfg.BaseDN)
	if cfg.BaseDN == "" {
		return nil, fmt.Errorf("LDAP_BASE_DN is required")
	}
	cfg.BindDN = strings.TrimSpace(cfg.BindDN)
	if cfg.BindDN != "" && cfg.BindPassword.Reveal() == "" {
		return nil, fmt.Errorf("LDAP_BIND_PASSWORD is required when LDAP_BIND_DN is set")
	}
	insecure := u.Scheme == "ldap" && !cfg.StartTLS && cfg.AllowInsecure
	if u.Scheme == "ldap" && !cfg.StartTLS && !cfg.AllowInsecure {
		return nil, fmt.Errorf("LDAP_URL uses ldap:// without StartTLS; set LDAP_STARTTLS=true or LDAP_ALLOW_INSECURE=true")
	}
	if cfg.UIDAttr == "" {
		cfg.UIDAttr = "uid"
	}
	if cfg.EmailAttr == "" {
		cfg.EmailAttr = "mail"
	}
	if cfg.DisplayNameAttr == "" {
		cfg.DisplayNameAttr = "cn"
	}
	if cfg.GroupsAttr == "" {
		cfg.GroupsAttr = "memberOf"
	}
	cfg.UserFilter = strings.TrimSpace(cfg.UserFilter)
	if cfg.UserFilter != "" {
		if !strings.Contains(cfg.UserFilter, ldapUsernamePlaceholder) {
			return nil, fmt.Errorf("LDAP_USER_FILTER must contain %s", ldapUsernamePlaceholder)
		}
		if _, err := ldap.CompileFilter(strings.ReplaceAll(cfg.UserFilter, ldapUsernamePlaceholder, "user")); err != nil {
			return nil, fmt.Errorf("LDAP_USER_FILTER is not a valid LDAP filter: %w", err)
		}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = ldapDefaultTimeout
	}
	dir := cfg.Directory
	if dir == nil {
		cfg.Directory = nil
		dir = newLDAPDirectory(cfg)
	}
	return &LDAPProvider{cfg: cfg, dir: dir, insecure: insecure}, nil
}

func (p *LDAPProvider) Type() string { return string(types.LDAPCredential) }

// DisplayName is the label on the login/signup buttons.
func (p *LDAPProvider) DisplayName() string { return ldapDefaultDisplayName }

// Insecure reports whether the provider was configured to bind without TLS
// (ldap:// with StartTLS off and LDAP_ALLOW_INSECURE=true). The server logs
// one startup warning for it.
func (p *LDAPProvider) Insecure() bool { return p.insecure }

// LogStartupWarning implements StartupWarner.
func (p *LDAPProvider) LogStartupWarning(lg *slog.Logger) {
	if p.insecure {
		lg.Warn("ldap: insecure bind enabled (LDAP_ALLOW_INSECURE=true); user passwords are sent without TLS")
	}
}

// LoginURL returns the form route (LDAP has no redirect flow).
func (p *LDAPProvider) LoginURL(State) (string, error) { return p.FormAction(), nil }

// FormAction is the path the login form posts to.
func (p *LDAPProvider) FormAction() string { return "/login/" + p.Type() }

// HandleCallback is never routed: LDAP logins are submitted through the form.
func (p *LDAPProvider) HandleCallback(*http.Request, State) (Result, error) {
	return Result{}, providerError("LDAP login must be submitted through the login form")
}

// rejectEmptyPassword reports whether password must be refused before any
// binding. An empty password makes some directories accept an anonymous bind,
// and a NUL can truncate the value on the wire, so both blank and NUL-bearing
// values are refused.
func rejectEmptyPassword(password string) bool {
	if password == "" {
		return true
	}
	if strings.ContainsRune(password, '\x00') {
		return true
	}
	return strings.TrimSpace(password) == ""
}

// HandleForm validates the submitted LDAP form and returns the directory
// identity. It rejects empty/blank/NUL passwords before touching the
// directory, and returns generic errors that never include directory text.
func (p *LDAPProvider) HandleForm(r *http.Request, _ State) (Result, error) {
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	if username == "" || !utf8.ValidString(username) || rejectEmptyPassword(password) {
		return Result{}, providerError(ldapMessageInvalidCredentials)
	}
	user, err := p.dir.Authenticate(r.Context(), username, password)
	if err != nil {
		if errors.Is(err, errLDAPInvalidCredentials) {
			return Result{}, providerError(ldapMessageInvalidCredentials)
		}
		// The cause stays on the Go error for debug logs; Error() (the
		// user-facing Message) is generic.
		return Result{}, &ProviderError{Message: ldapMessageDirectoryDown, Cause: err}
	}
	if user.DN == "" {
		return Result{}, providerError(ldapMessageInvalidCredentials)
	}
	return Result{
		Credential: types.Credential{
			Type:     types.LDAPCredential,
			ScopedID: user.DN,
		},
		DisplayName: user.DisplayName,
		Email:       user.Email,
		Groups:      user.Groups,
	}, nil
}

// ldapDirectory is the production LDAPDirectory over go-ldap.
type ldapDirectory struct {
	cfg LDAPConfig
}

func newLDAPDirectory(cfg LDAPConfig) *ldapDirectory {
	return &ldapDirectory{cfg: cfg}
}

// tlsConfigFor returns the TLS configuration for host: system roots by
// default, minimum TLS 1.2, server name taken from LDAP_URL. A test-supplied
// TLSConfig is cloned and only fills an empty ServerName.
func (d *ldapDirectory) tlsConfigFor(host string) *tls.Config {
	if d.cfg.TLSConfig != nil {
		tc := d.cfg.TLSConfig.Clone()
		if tc.ServerName == "" {
			tc.ServerName = host
		}
		return tc
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: host,
	}
}

func (d *ldapDirectory) dial() (*ldap.Conn, error) {
	u, err := url.Parse(d.cfg.URL)
	if err != nil {
		return nil, err
	}
	tc := d.tlsConfigFor(u.Hostname())
	conn, err := ldap.DialURL(d.cfg.URL,
		ldap.DialWithDialer(&net.Dialer{Timeout: d.cfg.Timeout}),
		ldap.DialWithTLSConfig(tc),
	)
	if err != nil {
		return nil, err
	}
	conn.SetTimeout(d.cfg.Timeout)
	if u.Scheme == "ldap" && d.cfg.StartTLS {
		if err := conn.StartTLS(tc); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return conn, nil
}

func isLDAPCredentialRefusal(err error) bool {
	return ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) ||
		ldap.IsErrorWithCode(err, ldap.LDAPResultInappropriateAuthentication)
}

func (d *ldapDirectory) userFilter(username string) string {
	escaped := ldap.EscapeFilter(username)
	if d.cfg.UserFilter != "" {
		return strings.ReplaceAll(d.cfg.UserFilter, ldapUsernamePlaceholder, escaped)
	}
	return "(" + d.cfg.UIDAttr + "=" + escaped + ")"
}

func (d *ldapDirectory) searchUser(conn *ldap.Conn, username string) (*ldap.Entry, error) {
	attrs := make([]string, 0, 4)
	for _, a := range []string{d.cfg.DisplayNameAttr, d.cfg.EmailAttr, d.cfg.GroupsAttr, d.cfg.UIDAttr} {
		if a != "" {
			attrs = append(attrs, a)
		}
	}
	req := ldap.NewSearchRequest(
		d.cfg.BaseDN,
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		2, // more than one match is an error, not a first-row pick
		0,
		false,
		d.userFilter(username),
		attrs,
		nil,
	)
	res, err := conn.Search(req)
	if err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
			return nil, errLDAPInvalidCredentials
		}
		return nil, fmt.Errorf("%w: search: %v", errLDAPDirectoryDown, err)
	}
	if len(res.Entries) != 1 {
		// Zero matches means the submitted name is not a directory user;
		// several matches means ambiguity. Both refuse the login without
		// saying which.
		return nil, errLDAPInvalidCredentials
	}
	return res.Entries[0], nil
}

func ldapUserFromEntry(entry *ldap.Entry, cfg LDAPConfig) LDAPUser {
	user := LDAPUser{
		DN:          entry.DN,
		DisplayName: entry.GetAttributeValue(cfg.DisplayNameAttr),
		Email:       entry.GetAttributeValue(cfg.EmailAttr),
	}
	if cfg.GroupsAttr != "" {
		for _, g := range entry.GetAttributeValues(cfg.GroupsAttr) {
			if g = strings.TrimSpace(g); g != "" {
				user.Groups = append(user.Groups, g)
			}
		}
	}
	return user
}

// Authenticate performs the directory login. With LDAP_BIND_DN set it binds
// as the service account, searches for the user entry and rebinds as that
// entry's DN with the submitted password. Without it, it binds directly as
// <uid>=<username>,<base DN> and then searches for profile attributes. The
// password only ever lives in this call's bind request.
func (d *ldapDirectory) Authenticate(ctx context.Context, username, password string) (LDAPUser, error) {
	if err := ctx.Err(); err != nil {
		return LDAPUser{}, fmt.Errorf("%w: %v", errLDAPDirectoryDown, err)
	}
	conn, err := d.dial()
	if err != nil {
		return LDAPUser{}, fmt.Errorf("%w: dial: %v", errLDAPDirectoryDown, err)
	}
	defer func() { _ = conn.Close() }()

	if d.cfg.BindDN != "" {
		if err := conn.Bind(d.cfg.BindDN, d.cfg.BindPassword.Reveal()); err != nil {
			return LDAPUser{}, fmt.Errorf("%w: service bind: %v", errLDAPDirectoryDown, err)
		}
		entry, err := d.searchUser(conn, username)
		if err != nil {
			return LDAPUser{}, err
		}
		if err := conn.Bind(entry.DN, password); err != nil {
			if isLDAPCredentialRefusal(err) {
				return LDAPUser{}, errLDAPInvalidCredentials
			}
			return LDAPUser{}, fmt.Errorf("%w: user bind: %v", errLDAPDirectoryDown, err)
		}
		return ldapUserFromEntry(entry, d.cfg), nil
	}

	userDN := d.cfg.UIDAttr + "=" + ldap.EscapeDN(username) + "," + d.cfg.BaseDN
	if err := conn.Bind(userDN, password); err != nil {
		if isLDAPCredentialRefusal(err) {
			return LDAPUser{}, errLDAPInvalidCredentials
		}
		return LDAPUser{}, fmt.Errorf("%w: bind: %v", errLDAPDirectoryDown, err)
	}
	entry, err := d.searchUser(conn, username)
	if err != nil {
		return LDAPUser{}, err
	}
	return ldapUserFromEntry(entry, d.cfg), nil
}
