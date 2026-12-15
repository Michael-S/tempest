package servermain

import (
	stdtls "crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"path/filepath"
	"strings"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/acme"
	"zenhack.net/go/tempest/internal/server/settings"
	certtls "zenhack.net/go/tempest/internal/server/tls"
)

// certsDir and acmeDir are the on-disk roots for the certificate store and
// ACME account state. They are variables so tests can point them at a temp
// directory; production leaves them at the compiled installation paths.
var (
	certsDir = config.CertsDir
	acmeDir  = config.AcmeDir
)

// rootHostname strips a port (if any) from the configured root domain, so it
// can be used as a DNS SAN and as a certificate store directory name.
func rootHostname(rootDomain string) string {
	if host, _, err := net.SplitHostPort(rootDomain); err == nil {
		return host
	}
	return rootDomain
}

// certDomains returns the names a certificate for root must cover: the root
// domain itself and its wildcard, which is what grain UIs use
// (ui-<grainID>.<root>).
func certDomains(root string) []string {
	return []string{root, "*." + root}
}

// configureTLS builds the shared HTTPS configuration (M5-06). An explicit
// HTTPS_CERT_FILE/HTTPS_KEY_FILE pair wins; otherwise a certificate manager is
// created when a stored certificate exists or ACME is configured, and its
// GetCertificate serves the listener so renewal needs no restart.
//
// It returns the manager (nil when the cert files are used or TLS is off), the
// tls.Config (nil when no HTTPS listener should be bound), and whether the
// ACME renewal loop should run.
func configureTLS(lg *slog.Logger, src settings.Source, httpCfg HTTPConfig) (*certtls.Manager, *stdtls.Config, bool, error) {
	if httpCfg.CertFile != "" && httpCfg.KeyFile != "" {
		conf, err := tlsConfig(httpCfg.CertFile, httpCfg.KeyFile)
		if err != nil {
			return nil, nil, false, err
		}
		return nil, conf, false, nil
	}
	mgr, acmeEnabled := setupCertificates(lg, src, httpCfg)
	if mgr == nil {
		return nil, nil, false, nil
	}
	return mgr, mgr.TLSConfig(), acmeEnabled, nil
}

// setupCertificates constructs the certificate manager for the configured
// root, loading an existing stored certificate and wiring ACME when
// ACME_DNS_PROVIDER is set. It returns nil when there is neither a stored
// certificate nor ACME configuration.
func setupCertificates(lg *slog.Logger, src settings.Source, httpCfg HTTPConfig) (*certtls.Manager, bool) {
	root := rootHostname(httpCfg.RootDomain)
	if root == "" {
		return nil, false
	}
	opts := certtls.Options{
		StoreDir:     certtls.StoreDir(certsDir, root),
		Domains:      certDomains(root),
		AttemptsPath: filepath.Join(acmeDir, "attempts.json"),
		Logger:       lg,
	}

	acmeEnabled := false
	if src.GetBool("OFFLINE_MODE") && !isLocalACMEDirectory(src.GetString("ACME_DIRECTORY_URL")) {
		// M5-07 R6: offline mode disables every outbound fetch, including
		// ACME, unless the directory URL points at a local ACME server.
		lg.Warn("offline mode is enabled; ACME is disabled unless ACME_DIRECTORY_URL points at a local directory")
	} else {
		acmeCfg, err := acme.ConfigFromSettings(src)
		switch {
		case err == nil:
			acmeEnabled = true
			acmeCfg.AccountKeyPath = filepath.Join(acmeDir, "account.key")
			acmeCfg.RegistrationPath = filepath.Join(acmeDir, "account.json")
			if src.GetString("ACME_EMAIL") == "" {
				lg.Warn("ACME_DNS_PROVIDER is set without ACME_EMAIL; the ACME server has no contact address for expiry notices")
			}
			opts.Obtain = acmeCfg.Obtain
		case errors.Is(err, acme.ErrNoProvider):
			// ACME is not configured; a stored self-signed certificate may still
			// be served.
		default:
			// A provider name that lego cannot construct (unknown name, missing
			// credentials in the environment) must not crash the server: keep
			// serving any stored certificate and say why (R5).
			lg.Error("ACME configuration is invalid; automatic certificate management is disabled",
				"error", err)
		}
	}

	mgr := certtls.NewManager(opts)
	if mgr.Current() == nil && !acmeEnabled {
		return nil, false
	}
	return mgr, acmeEnabled
}

// isLocalACMEDirectory reports whether an ACME directory URL points at a
// local ACME server rather than the public internet. Offline mode allows ACME
// only in that case (M5-07 R6). "Local" means a loopback or RFC 1918 address,
// localhost, or a .local hostname.
func isLocalACMEDirectory(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return false
}
