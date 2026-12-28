package spk

// App-index publishing and querying behind `spk publish` and `spk query`
// (M17-23).
//
// Publish uses the legacy Sandstorm app-index submission HTTP protocol
// documented in Sandstorm's app-index-submit.capnp: POST <endpoint>/upload
// with the signed .spk as the raw body and `Authorization: Bearer <token>`
// (the token is a webkey credential). There is no default endpoint and no
// endpoint invented for Tempest's own read-only signed app index.
//
// Query reads the documented app-index JSON formats (Tempest's signed index,
// or the legacy unsigned Sandstorm App Market index) over HTTPS or from a
// local mirror directory. It sends no credentials.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/market"
)

const (
	// PublishTimeout bounds one publish upload and its response.
	PublishTimeout = 2 * time.Minute
	// QueryTimeout bounds one app-index fetch.
	QueryTimeout = 30 * time.Second
	// MaxPublishResponseBytes is the largest publish response body accepted.
	MaxPublishResponseBytes = 64 << 10
	// MaxRedirects is the redirect limit for index requests.
	MaxRedirects = 3

	// IndexFormatSigned is Tempest's signed app-index JSON format.
	IndexFormatSigned = "signed"
	// IndexFormatSandstormMarket is the legacy unsigned Sandstorm market format.
	IndexFormatSandstormMarket = "sandstorm-market"
)

var (
	// ErrIndexHostDenied is wrapped when the URL policy refuses the target.
	ErrIndexHostDenied = errors.New("app-index host is not permitted by the network policy")
	// ErrAppNotFound is returned when query's app filter matches nothing.
	ErrAppNotFound = errors.New("app not found in app index")
)

const dialTimeout = 30 * time.Second

// PublishOptions controls building and uploading a package.
type PublishOptions struct {
	// Pack builds and signs the package (the M17-22 packer).
	Pack PackOptions
	// OutputPath optionally writes the packed .spk there as well.
	OutputPath string
	// IndexURL is the app-index base endpoint (https).
	IndexURL string
	// Token is the bearer credential. Callers read it from an environment
	// variable or a 0600 file; it is never accepted on argv and never logged.
	Token string
	// Yes sends the upload. Without it Publish is a dry run.
	Yes bool
	// DryRun forces a dry run even when Yes is set.
	DryRun bool
	// AllowPrivateNetwork allows loopback/private index hosts (development).
	AllowPrivateNetwork bool
	// Client overrides the HTTP client (tests only; the transport policy is
	// still applied to the URL and redirects).
	Client *http.Client
	// Stdout receives the summary line. Defaults to os.Stdout.
	Stdout io.Writer
}

// PublishResult summarizes a publish invocation.
type PublishResult struct {
	AppID      AppID
	Size       int
	URL        string
	OutputPath string
	Sent       bool
}

// Publish packs the app from opts.Pack and, when Yes is set or a token is
// configured (and DryRun is not set), POSTs the signed .spk to
// <IndexURL>/upload. Otherwise it prints a dry-run summary. The token is
// redacted from every returned error.
func Publish(ctx context.Context, opts PublishOptions) (PublishResult, error) {
	var res PublishResult
	if ctx == nil {
		ctx = context.Background()
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	if opts.Pack.Stderr == nil {
		opts.Pack.Stderr = os.Stderr
	}

	baseURL, err := parseIndexURL(opts.IndexURL)
	if err != nil {
		return res, err
	}
	uploadURL := *baseURL
	uploadURL.Path = strings.TrimRight(uploadURL.Path, "/") + "/upload"
	uploadURL.RawPath = ""
	res.URL = uploadURL.Redacted()

	if opts.Token != "" {
		if err := validateToken(opts.Token); err != nil {
			return res, err
		}
	}
	sending := !opts.DryRun && (opts.Yes || opts.Token != "")
	if sending && opts.Token == "" {
		return res, errors.New("publish requires a token: set SPK_APP_INDEX_TOKEN or use --token-file")
	}

	appID, data, err := BuildPackage(opts.Pack)
	if err != nil {
		return res, sanitizeError(err, opts.Token)
	}
	res.AppID = appID
	res.Size = len(data)

	if opts.OutputPath != "" {
		if err := os.WriteFile(opts.OutputPath, data, 0o666); err != nil {
			return res, err
		}
		res.OutputPath = opts.OutputPath
	}

	if !sending {
		fmt.Fprintf(stdout, "dry run: would publish %s (%d bytes) to %s\n",
			appID, len(data), uploadURL.Redacted())
		if res.OutputPath != "" {
			fmt.Fprintf(stdout, "wrote: %s\n", res.OutputPath)
		}
		return res, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL.String(), bytes.NewReader(data))
	if err != nil {
		return res, sanitizeError(err, opts.Token)
	}
	req.Header.Set("Authorization", "Bearer "+opts.Token)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := doIndexRequest(ctx, opts.Client, opts.AllowPrivateNetwork, PublishTimeout, true, req)
	if err != nil {
		return res, sanitizeError(fmt.Errorf("publishing to %s: %w", uploadURL.Redacted(), err), opts.Token)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readLimitedBody(resp.Body, MaxPublishResponseBytes)
	if err != nil {
		return res, fmt.Errorf("reading app-index response: %w", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		res.Sent = true
		fmt.Fprintf(stdout, "published %s to %s\n", appID, uploadURL.Redacted())
		return res, nil
	}
	msg := "app index returned " + resp.Status
	if detail := foldDiagnostic(string(body), 4096); detail != "" {
		msg += ": " + detail
	}
	return res, sanitizeError(errors.New(msg), opts.Token)
}

// QueryOptions controls a read-only app-index query.
type QueryOptions struct {
	// IndexURL is the HTTPS index JSON URL. Ignored when MirrorDir is set.
	IndexURL string
	// MirrorDir reads <dir>/index.json instead of fetching over the network.
	MirrorDir string
	// Format is IndexFormatSigned (default) or IndexFormatSandstormMarket.
	Format string
	// PublicKey verifies a signed index; required for IndexFormatSigned.
	PublicKey ed25519.PublicKey
	// AllowPrivateNetwork allows loopback/private index hosts (development).
	AllowPrivateNetwork bool
	// Client overrides the HTTP client (tests only).
	Client *http.Client
	// AppID optionally filters the result to one exact app id.
	AppID string
}

// QueryIndex fetches (or reads from a mirror) and parses the app index,
// optionally filtering to one app id. No credentials are sent.
func QueryIndex(ctx context.Context, opts QueryOptions) ([]market.IndexApp, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	format, err := normalizeIndexFormat(opts.Format)
	if err != nil {
		return nil, err
	}
	if format == IndexFormatSigned && len(opts.PublicKey) != ed25519.PublicKeySize {
		return nil, errors.New("signed app index requires a public key: set --public-key, --public-key-file, or SPK_APP_INDEX_PUBLIC_KEY")
	}

	var body []byte
	origin := ""
	if opts.MirrorDir != "" {
		f, err := os.Open(filepath.Join(opts.MirrorDir, market.IndexFileName))
		if err != nil {
			return nil, fmt.Errorf("reading mirrored app index: %w", err)
		}
		body, err = readLimitedBody(f, market.MaxIndexBytes)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("reading mirrored app index: %w", err)
		}
		if format == IndexFormatSandstormMarket {
			if opts.IndexURL == "" {
				return nil, errors.New("sandstorm-market mirror format needs --index-url to derive package and icon URLs")
			}
			u, err := parseIndexURL(opts.IndexURL)
			if err != nil {
				return nil, err
			}
			origin = u.Scheme + "://" + u.Host
		}
	} else {
		u, err := parseIndexURL(opts.IndexURL)
		if err != nil {
			return nil, err
		}
		if format == IndexFormatSandstormMarket {
			origin = u.Scheme + "://" + u.Host
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := doIndexRequest(ctx, opts.Client, opts.AllowPrivateNetwork, QueryTimeout, false, req)
		if err != nil {
			return nil, fmt.Errorf("fetching app index: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err = readLimitedBody(resp.Body, market.MaxIndexBytes)
		if err != nil {
			return nil, fmt.Errorf("reading app index: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			msg := "app index returned " + resp.Status
			if detail := foldDiagnostic(string(body), 4096); detail != "" {
				msg += ": " + detail
			}
			return nil, errors.New(msg)
		}
	}

	var apps []market.IndexApp
	if format == IndexFormatSigned {
		apps, err = market.ParseSignedIndex(body, opts.PublicKey)
		if err != nil {
			return nil, err
		}
	} else {
		apps, err = market.ParseSandstormMarketIndex(body, origin)
		if err != nil {
			return nil, err
		}
	}
	if opts.AppID != "" {
		filter := strings.TrimSpace(opts.AppID)
		filtered := make([]market.IndexApp, 0, 1)
		for _, app := range apps {
			if app.AppID == filter {
				filtered = append(filtered, app)
			}
		}
		if len(filtered) == 0 {
			return nil, fmt.Errorf("%w: %s", ErrAppNotFound, filter)
		}
		apps = filtered
	}
	return apps, nil
}

func normalizeIndexFormat(format string) (string, error) {
	switch strings.TrimSpace(format) {
	case "", IndexFormatSigned:
		return IndexFormatSigned, nil
	case IndexFormatSandstormMarket:
		return IndexFormatSandstormMarket, nil
	default:
		return "", fmt.Errorf("unknown app-index format %q (want %q or %q)",
			format, IndexFormatSigned, IndexFormatSandstormMarket)
	}
}

// parseIndexURL validates an HTTPS app-index URL: no credentials in the URL
// and no fragment.
func parseIndexURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("no app-index URL configured (use --index-url or SPK_APP_INDEX_URL)")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("invalid app-index URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("app-index URL must use https, got %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("app-index URL must not contain credentials")
	}
	if u.Fragment != "" {
		return nil, errors.New("app-index URL must not contain a fragment")
	}
	return u, nil
}

func validateToken(token string) error {
	if strings.ContainsAny(token, "\r\n") || strings.ContainsRune(token, 0) {
		return errors.New("publish token contains invalid characters")
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("publish token is empty")
	}
	return nil
}

func sanitizeError(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	msg := strings.ReplaceAll(err.Error(), secret, "[REDACTED]")
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

func foldDiagnostic(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
}

func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return data, nil
}

type ipResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

type indexPolicy struct {
	allowPrivate bool
	resolver     ipResolver
}

func (p indexPolicy) checkHost(ctx context.Context, host string) error {
	if addr, ok := parseHostLiteral(host); ok {
		return p.checkAddr(addr)
	}
	host = strings.TrimSpace(strings.TrimSuffix(host, "."))
	if !validHostName(host) {
		return fmt.Errorf("%w: invalid host %q", ErrIndexHostDenied, host)
	}
	resolver := p.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("resolving %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("resolving %q: no addresses", host)
	}
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip.IP)
		if !ok {
			continue
		}
		if err := p.checkAddr(addr); err != nil {
			return fmt.Errorf("%q resolves to %s: %w", host, addr.Unmap(), err)
		}
	}
	return nil
}

func (p indexPolicy) checkAddr(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrIndexHostDenied)
	}
	addr = addr.Unmap().WithZone("")
	switch {
	case addr.IsUnspecified(),
		addr.IsLinkLocalUnicast(),
		addr.IsLinkLocalMulticast(),
		addr.IsInterfaceLocalMulticast(),
		addr.IsMulticast():
		return fmt.Errorf("%w: %s is a non-routable or local address", ErrIndexHostDenied, addr)
	case addr == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return fmt.Errorf("%w: %s is the limited broadcast address", ErrIndexHostDenied, addr)
	case addr.IsLoopback() || addr.IsPrivate():
		if !p.allowPrivate {
			return fmt.Errorf("%w: %s is a local or private address (pass --allow-private-network to allow local index hosts)",
				ErrIndexHostDenied, addr)
		}
	}
	return nil
}

func (p indexPolicy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, ok := parseHostLiteral(host); ok {
		if err := p.checkAddr(addr); err != nil {
			return nil, err
		}
		return []netip.Addr{addr.Unmap().WithZone("")}, nil
	}
	host = strings.TrimSpace(strings.TrimSuffix(host, "."))
	if !validHostName(host) {
		return nil, fmt.Errorf("%w: invalid host %q", ErrIndexHostDenied, host)
	}
	resolver := p.resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolving %q: %w", host, err)
	}
	seen := map[netip.Addr]bool{}
	var addrs []netip.Addr
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap().WithZone("")
		if seen[addr] {
			continue
		}
		seen[addr] = true
		if err := p.checkAddr(addr); err != nil {
			return nil, fmt.Errorf("%q resolves to %s: %w", host, addr, err)
		}
		addrs = append(addrs, addr)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolving %q: no usable addresses", host)
	}
	return addrs, nil
}

func parseHostLiteral(host string) (netip.Addr, bool) {
	host = strings.TrimSpace(host)
	if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
		host = host[1 : len(host)-1]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr, true
}

func validHostName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			default:
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	allDigits := true
	for i := 0; i < len(last); i++ {
		if last[i] < '0' || last[i] > '9' {
			allDigits = false
			break
		}
	}
	return !allDigits
}

func newSafeTransport(policy indexPolicy) *http.Transport {
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			addrs, err := policy.resolve(ctx, host)
			if err != nil {
				return nil, err
			}
			var firstErr error
			for _, a := range addrs {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
				if err == nil {
					return conn, nil
				}
				if firstErr == nil {
					firstErr = err
				}
				if ctx.Err() != nil {
					break
				}
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("no address to dial for %q", host)
			}
			return nil, firstErr
		},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
}

// doIndexRequest validates the URL against the policy, applies the timeout
// and redirect policy, and performs req. When requireSameHost is set (publish),
// redirects to another host are refused so credentials are not forwarded.
func doIndexRequest(ctx context.Context, baseClient *http.Client, allowPrivate bool, timeout time.Duration, requireSameHost bool, req *http.Request) (*http.Response, error) {
	policy := indexPolicy{allowPrivate: allowPrivate, resolver: net.DefaultResolver}
	if err := policy.checkHost(ctx, req.URL.Hostname()); err != nil {
		return nil, err
	}
	var client http.Client
	if baseClient != nil {
		client = *baseClient
	}
	if client.Transport == nil {
		client.Transport = newSafeTransport(policy)
	}
	client.Timeout = timeout
	origCheck := client.CheckRedirect
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if origCheck != nil {
			if err := origCheck(r, via); err != nil {
				return err
			}
		}
		if len(via) > MaxRedirects {
			return fmt.Errorf("too many redirects (limit %d)", MaxRedirects)
		}
		u, err := parseIndexURL(r.URL.String())
		if err != nil {
			return fmt.Errorf("refusing redirect: %w", err)
		}
		if requireSameHost && len(via) > 0 && !strings.EqualFold(u.Host, via[0].URL.Host) {
			return errors.New("refusing to follow a redirect to a different host with credentials")
		}
		return policy.checkHost(r.Context(), u.Hostname())
	}
	return client.Do(req)
}
