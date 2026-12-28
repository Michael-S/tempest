package servermain

import (
	"context"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strings"
	"time"

	"log/slog"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/util"
)

type Config struct {
	HTTP HTTPConfig
	SMTP SMTPConfig

	// Dirs overrides the data directories for this server instance (M7-01a).
	// Empty fields fall back to the package-level variables, which in turn
	// default to the compiled-in config paths. Production leaves this zero;
	// the e2e harness sets every field to its temporary tree so parallel tests
	// never mutate package globals.
	Dirs Dirs

	// SystemLogRing is the server's bounded in-memory copy of its own log
	// output (M17-24). Main wires the logger through it; the admin system-log
	// download falls back to it when journald is unavailable. Nil disables the
	// fallback.
	SystemLogRing *logging.Ring
}

// Dirs is a set of per-server data directory overrides. An empty field means
// "use the package default".
type Dirs struct {
	TempDir          string
	PackagesDir      string
	GrainsDir        string
	BackupsDir       string
	AvatarsDir       string
	OrgsDir          string
	IndexDir         string
	DemoSandstormDir string
	MailDir          string
}

type HTTPConfig struct {
	RootDomain        string // Main Tempest domain name
	BindAddress       string // Address to listen on; empty means all interfaces
	Port              string
	TLSPort           string
	CertFile, KeyFile string
	DefaultTLS        bool
	// TLS reports that HTTPS listeners should be bound even without a
	// CertFile/KeyFile pair: a certificate manager (a stored certificate or
	// ACME, M5-06) will serve them through GetCertificate.
	TLS bool
	// TrustProxy makes X-Forwarded-Proto and X-Forwarded-Host authoritative.
	// Only enable it when a reverse proxy is the sole way to reach the
	// server; otherwise any client can spoof its scheme and host.
	TrustProxy bool
	// HTTP3 adds a QUIC/UDP HTTP/3 listener beside each HTTPS TCP listener
	// (M15-01). Off by default; requires an HTTPS listener.
	HTTP3 bool
}

// BaseURL returns the configured external base URL (scheme + host/port).
func (c HTTPConfig) BaseURL() string {
	scheme := "http"
	if c.DefaultTLS {
		scheme = "https"
	}
	return scheme + "://" + c.RootDomain
}

// listenAddress combines a bind address and port into an address suitable for
// net.Listen.  An empty bind address means all interfaces.  IPv6 literals may
// be given with or without brackets.
func listenAddress(bind, port string) string {
	bind = strings.TrimSpace(bind)
	if bind == "" {
		return ":" + port
	}
	if len(bind) >= 2 && bind[0] == '[' && bind[len(bind)-1] == ']' {
		bind = bind[1 : len(bind)-1]
	}
	return net.JoinHostPort(bind, port)
}

// BindAddresses splits BIND_ADDRESS on commas (M5-01). Each entry is trimmed
// and may be empty, which means all interfaces; an IPv6 literal may be written
// with or without brackets. BindAddress keeps the raw value for display.
func (c HTTPConfig) BindAddresses() []string {
	binds := strings.Split(c.BindAddress, ",")
	for i := range binds {
		binds[i] = strings.TrimSpace(binds[i])
	}
	return binds
}

// externalRequest returns the scheme and host the client used to reach the
// server.  For a direct connection that is the TLS state and the Host header;
// with TrustProxy set the first X-Forwarded-Proto / X-Forwarded-Host values
// take precedence.  RootDomain includes the port, so host values returned
// here include it too and can be compared with RootDomain directly.
func (c HTTPConfig) externalRequest(req *http.Request) (scheme, host string) {
	scheme, host = "http", req.Host
	if req.TLS != nil || req.URL.Scheme == "https" {
		scheme = "https"
	}
	if !c.TrustProxy {
		return
	}
	if proto := firstForwardedValue(req.Header.Get("X-Forwarded-Proto")); proto == "http" || proto == "https" {
		scheme = proto
	}
	if forwardedHost := firstForwardedValue(req.Header.Get("X-Forwarded-Host")); forwardedHost != "" {
		host = forwardedHost
	}
	return
}

// isHTTPS reports whether the client-facing request scheme is https, which
// decides whether cookies are marked Secure.
func (c HTTPConfig) isHTTPS(req *http.Request) bool {
	scheme, _ := c.externalRequest(req)
	return scheme == "https"
}

// firstForwardedValue returns the first element of a comma-separated
// X-Forwarded-* header (proxies may append to a chain), trimmed and
// lowercased.
func firstForwardedValue(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.ToLower(strings.TrimSpace(v))
}

type SMTPConfig struct {
	Host     string
	Port     string
	Username string
	Password string
}

func (c SMTPConfig) getAuth() smtp.Auth {
	return smtp.PlainAuth(
		c.Username,
		c.Username,
		c.Password,
		c.Host,
	)
}

// Configured reports whether the relay has the three values a send needs:
// host, port, and the sender address (SMTP_USERNAME is both the From header
// and the envelope sender).
func (c SMTPConfig) Configured() bool {
	return c.Host != "" && c.Port != "" && c.Username != ""
}

// smtpSendTimeout bounds one SMTP conversation so a hung relay cannot block the
// caller forever (M4-07's Pitfalls: an app RPC used to wait on it).
const smtpSendTimeout = 30 * time.Second

// SendMail delivers msg to the given envelope recipients through the
// configured relay, giving the conversation smtpSendTimeout.
func (c SMTPConfig) SendMail(to []string, msg []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), smtpSendTimeout)
	defer cancel()
	return c.SendMailContext(ctx, to, msg)
}

// SendMailContext is SendMail with a caller-supplied deadline. net/smtp has no
// context support, so the deadline is applied to the connection's read/write
// deadlines and cancellation closes the connection. Like smtp.SendMail this
// negotiates STARTTLS automatically but does not do implicit TLS on port 465;
// a relay that only speaks SMTPS must be reached through a local relay that
// speaks plain SMTP.
func (c SMTPConfig) SendMailContext(ctx context.Context, to []string, msg []byte) error {
	dialer := net.Dialer{}
	if deadline, ok := ctx.Deadline(); ok {
		dialer.Deadline = deadline
	}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.Host, c.Port))
	if err != nil {
		return err
	}
	// Close the connection when the context ends: the conversation below is
	// blocking and has no other way to observe cancellation.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stop:
		}
	}()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	client, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = client.Close() }()

	if c.Username != "" {
		if err := client.Auth(c.getAuth()); err != nil {
			return err
		}
	}
	if err := client.Mail(c.Username); err != nil {
		return err
	}
	for _, rcpt := range to {
		if err := client.Rcpt(rcpt); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return client.Quit()
}

func SMTPConfigFromSettings(src settings.Source) SMTPConfig {
	return SMTPConfig{
		Host:     src.GetString("SMTP_HOST"),
		Port:     src.GetString("SMTP_PORT"),
		Username: src.GetString("SMTP_USERNAME"),
		Password: src.GetString("SMTP_PASSWORD"),
	}
}

func HTTPConfigFromSettings(lg *slog.Logger, src settings.Source) HTTPConfig {
	baseURLStr := src.GetString("BASE_URL")
	baseURL := util.Must(url.Parse(baseURLStr))
	if baseURL.Scheme != "http" && baseURL.Scheme != "https" {
		logging.Panic(lg, "parsing BASE_URL: must use http(s) scheme")
	}
	if baseURL.Path != "" {
		logging.Panic(lg, "parsing BASE_URL: must not have a path")
	}
	// Grain UIs are served from per-grain hosts (ui-<id>.<root>), so an IP
	// literal cannot work for them.  Warn rather than reject, because a
	// literal is still useful for testing the root routes on IPv6 loopback.
	if net.ParseIP(baseURL.Hostname()) != nil {
		lg.Warn(
			"BASE_URL uses an IP literal; per-grain ui-* subdomains will not work. Use a DNS name with wildcard A/AAAA records.",
			"base-url", baseURLStr,
		)
	}
	cfg := HTTPConfig{
		DefaultTLS:  baseURL.Scheme == "https",
		RootDomain:  baseURL.Host,
		BindAddress: src.GetString("BIND_ADDRESS"),
		Port:        src.GetString("HTTP_PORT"),
		TLSPort:     src.GetString("HTTPS_PORT"),
		CertFile:    src.GetString("HTTPS_CERT_FILE"),
		KeyFile:     src.GetString("HTTPS_KEY_FILE"),
		TrustProxy:  src.GetBool("TRUST_PROXY"),
		HTTP3:       src.GetBool("HTTP3_ENABLED"),
	}
	return cfg
}

func ConfigFromSettings(lg *slog.Logger, src settings.Source) Config {
	return Config{
		HTTP: HTTPConfigFromSettings(lg, src),
		SMTP: SMTPConfigFromSettings(src),
	}
}
