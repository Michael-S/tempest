package servermain

import (
	"net"
	"net/smtp"
	"net/url"
	"strings"

	"log/slog"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/util"
)

type Config struct {
	HTTP HTTPConfig
	SMTP SMTPConfig
}

type HTTPConfig struct {
	RootDomain        string // Main Tempest domain name
	BindAddress       string // Address to listen on; empty means all interfaces
	Port              string
	TLSPort           string
	CertFile, KeyFile string
	DefaultTLS        bool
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

func (c SMTPConfig) SendMail(to []string, msg []byte) error {
	return smtp.SendMail(
		net.JoinHostPort(c.Host, c.Port),
		c.getAuth(),
		c.Username,
		to,
		msg,
	)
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
	}
	return cfg
}

func ConfigFromSettings(lg *slog.Logger, src settings.Source) Config {
	return Config{
		HTTP: HTTPConfigFromSettings(lg, src),
		SMTP: SMTPConfigFromSettings(src),
	}
}
