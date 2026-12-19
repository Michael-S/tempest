package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
	certtls "zenhack.net/go/tempest/internal/server/tls"
)

// defaultSandstormDir is where the installed server keeps its data.
var defaultSandstormDir = filepath.Join(config.Localstatedir, "sandstorm")

// certCommand implements `tempest cert <self-signed|show>` (M5-06).
func certCommand(stdout, stderr io.Writer, args []string) int {
	if len(args) == 0 {
		usageError(stderr, "usage: tempest cert <self-signed|show> [flags]")
		return 2
	}
	switch args[0] {
	case "self-signed":
		return certSelfSignedCommand(stdout, stderr, args[1:])
	case "show":
		return certShowCommand(stdout, stderr, args[1:])
	default:
		usageError(stderr, fmt.Sprintf("unknown cert subcommand %q", args[0]))
		return 2
	}
}

// certSettingsSource opens the server's layered settings (env > database >
// schema default) when a database exists at sandstormDir, and falls back to
// the environment and defaults on a never-started server.
func certSettingsSource(sandstormDir string) (settings.Source, func(), error) {
	dbPath := filepath.Join(sandstormDir, "sandstorm.sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return settings.Environ, func() {}, nil
		}
		return nil, nil, err
	}
	db, err := database.OpenPath(dbPath)
	if err != nil {
		return nil, nil, err
	}
	return settings.NewLayered(db), func() { _ = db.Close() }, nil
}

// certRoot returns the root host name the server serves, from BASE_URL in the
// effective settings. It matches the directory the server uses: the URL host
// with any port stripped.
func certRoot(src settings.Source) (string, error) {
	raw := src.GetString("BASE_URL")
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parsing BASE_URL %q: %w", raw, err)
	}
	host := parsed.Hostname()
	if host == "" {
		return "", fmt.Errorf("BASE_URL %q has no host name", raw)
	}
	return host, nil
}

// certStoreDir returns this installation's certificate store for root.
func certStoreDir(sandstormDir, root string) string {
	return certtls.StoreDir(filepath.Join(sandstormDir, "certs"), root)
}

// certSelfSignedCommand implements `tempest cert self-signed [--hosts H1,H2]`
// (R6).
func certSelfSignedCommand(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("cert self-signed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	hostsFlag := fs.String("hosts", "",
		"comma-separated host names (default: BASE_URL host and *.<host>)")
	sandstormDir := fs.String("sandstorm-dir", defaultSandstormDir,
		"the server's data directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest cert self-signed [--hosts HOST[,HOST...]] [--sandstorm-dir DIR]")
		return 2
	}

	src, closeDB, err := certSettingsSource(*sandstormDir)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert self-signed: %v\n", err)
		return 1
	}
	defer closeDB()
	root, err := certRoot(src)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert self-signed: %v\n", err)
		return 1
	}
	hosts := []string{root, "*." + root}
	if *hostsFlag != "" {
		hosts = hosts[:0]
		for _, h := range strings.Split(*hostsFlag, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) == 0 {
			fmt.Fprintln(stderr, "tempest: cert self-signed: --hosts has no host names")
			return 2
		}
	}

	now := time.Now()
	dir := certStoreDir(*sandstormDir, root)
	var bundle *certtls.SelfSignedBundle
	reusedCA := false
	if caCertPEM, caKeyPEM, ok := certtls.LoadSelfSignedCA(dir, now); ok {
		bundle, err = certtls.GenerateSelfSignedBundleWithCA(hosts, now, caCertPEM, caKeyPEM)
		if err != nil {
			fmt.Fprintf(stderr, "tempest: cert self-signed: %v\n", err)
			return 1
		}
		reusedCA = true
	} else {
		bundle, err = certtls.GenerateSelfSignedBundle(hosts, now)
		if err != nil {
			fmt.Fprintf(stderr, "tempest: cert self-signed: %v\n", err)
			return 1
		}
	}
	meta, err := certtls.WriteSelfSigned(dir, bundle)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert self-signed: %v\n", err)
		return 1
	}
	cert, err := certtls.ParsePEMCertificate(bundle.CertPEM)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert self-signed: %v\n", err)
		return 1
	}
	caCert, err := certtls.ParsePEMCertificate(bundle.CAPEM)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert self-signed: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Wrote a self-signed certificate for %s\n", strings.Join(hosts, ", "))
	fmt.Fprintf(stdout, "  store:       %s\n", dir)
	fmt.Fprintf(stdout, "  expires:     %s\n", meta.NotAfter.Format(time.RFC3339))
	fmt.Fprintf(stdout, "  fingerprint: SHA256 %s\n", certtls.Fingerprint(cert))
	fmt.Fprintf(stdout, "  CA:          %s\n", filepath.Join(dir, certtls.CAFileName))
	fmt.Fprintf(stdout, "  CA SHA256:   %s\n", certtls.Fingerprint(caCert))
	fmt.Fprintln(stdout, "Warning: clients will not trust this certificate until ca.pem is added to their trust store.")
	if reusedCA {
		fmt.Fprintln(stdout, "Reused the stored local CA (ca.pem); clients that already trust it need no change.")
	}
	return 0
}

// certShowCommand implements `tempest cert show` (R7): subject, SANs, expiry
// and issuer of the certificate in the store.
func certShowCommand(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("cert show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sandstormDir := fs.String("sandstorm-dir", defaultSandstormDir,
		"the server's data directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest cert show [--sandstorm-dir DIR]")
		return 2
	}

	src, closeDB, err := certSettingsSource(*sandstormDir)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert show: %v\n", err)
		return 1
	}
	defer closeDB()
	root, err := certRoot(src)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert show: %v\n", err)
		return 1
	}
	dir := certStoreDir(*sandstormDir, root)
	cert, err := certtls.LoadCertificate(dir)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: cert show: %v\n", err)
		return 1
	}

	sans := append([]string(nil), cert.DNSNames...)
	for _, ip := range cert.IPAddresses {
		sans = append(sans, ip.String())
	}
	expiry := cert.NotAfter.Format(time.RFC3339)
	remaining := time.Until(cert.NotAfter).Round(time.Hour)
	if remaining < 0 {
		expiry += " (expired)"
	} else {
		expiry += fmt.Sprintf(" (in %s)", remaining)
	}
	fmt.Fprintf(stdout, "Subject:     %s\n", cert.Subject.String())
	fmt.Fprintf(stdout, "SANs:        %s\n", strings.Join(sans, ", "))
	fmt.Fprintf(stdout, "Expires:     %s\n", expiry)
	fmt.Fprintf(stdout, "Issuer:      %s\n", cert.Issuer.String())
	fmt.Fprintf(stdout, "Fingerprint: SHA256 %s\n", certtls.Fingerprint(cert))
	return 0
}
