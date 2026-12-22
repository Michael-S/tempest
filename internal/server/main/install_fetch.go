package servermain

// SSRF policy for install-by-URL (M13-07).
//
// fetchInstallPackage downloads an .spk from a user-supplied URL. The URL is
// validated for HTTPS, a host and no credentials, but that does not stop an
// authenticated user from making the server fetch loopback, RFC 1918,
// link-local metadata or the server's own HTTPS endpoints. The transport built
// here applies the same networkPolicy the app IpNetwork capability uses
// (ipnet.go), with a policy that never consults ALLOW_PRIVATE_NETWORK: an
// install is a platform action, not an app network request.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// installURLPolicy is the fixed policy for platform-initiated install-by-URL
// fetches. A nil settings source leaves private ranges denied; selfAddrs is
// snapshotted at package init.
var installURLPolicy = networkPolicy{
	resolver:  net.DefaultResolver,
	selfAddrs: localAddresses(),
}

var (
	installURLDefaultOnce      sync.Once
	installURLDefaultTransport *http.Transport
)

// defaultInstallURLTransport returns the process-wide policy transport used
// when no test transport is injected, so connections are reused instead of
// leaking a transport per request.
func defaultInstallURLTransport() *http.Transport {
	installURLDefaultOnce.Do(func() {
		installURLDefaultTransport = newInstallURLTransport(installURLPolicy)
	})
	return installURLDefaultTransport
}

// newInstallURLTransport builds the policy-backed transport for install-by-URL
// (R1): no proxy (HTTP_PROXY must not bypass the policy), a DialContext that
// dials only addresses the policy checked, and conservative timeouts (the
// overall download is still bounded by the handler's context).
func newInstallURLTransport(policy networkPolicy) *http.Transport {
	return installURLTransportFor(newPolicyDialer(policy))
}

// installURLTransportFor is the test seam behind newInstallURLTransport: a
// test passes a policyDialer with a fake resolver and fake contextDialer.
func installURLTransportFor(pd *policyDialer) *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           installDialContext(pd),
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
}

// installDialContext adapts a policyDialer to http.Transport.DialContext. The
// policy dialer resolves the host and connects only to checked IP literals,
// which is what prevents DNS rebinding between validation and connect.
func installDialContext(pd *policyDialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid port: %w", err)
		}
		conn, _, err := pd.DialContext(ctx, host, uint16(port))
		return conn, err
	}
}

// installRedirectCheck is the CheckRedirect policy for install-by-URL. It keeps
// the redirect limit and the HTTPS/no-credentials rules and, when policy is
// non-nil, fast-fails a redirect to a hostname the policy refuses before any
// dial (the dialer's per-connection check remains the authoritative rebinding
// defense).
func installRedirectCheck(policy *networkPolicy) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > installURLMaxRedirects {
			return errTooManyInstallRedirects
		}
		if !strings.EqualFold(req.URL.Scheme, "https") {
			return errors.New("redirect to a non-https URL refused")
		}
		if req.URL.User != nil {
			return errors.New("redirect with credentials in the URL refused")
		}
		if policy != nil {
			if err := policy.Check(req.URL.Hostname()); err != nil {
				return fmt.Errorf("package URL resolves to a refused address: %w", err)
			}
		}
		return nil
	}
}
