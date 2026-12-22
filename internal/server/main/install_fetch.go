package servermain

// SSRF policy for install-by-URL (M13-07).
//
// fetchInstallPackage downloads an .spk from a user-supplied URL. The URL is
// validated for HTTPS, a host and no credentials, but that does not stop an
// authenticated user from making the server fetch loopback, RFC 1918,
// link-local metadata or the server's own HTTPS endpoints. The transport built
// here applies the same networkPolicy the app IpNetwork capability uses
// (ipnet.go), with its own default-off INSTALL_URL_ALLOW_PRIVATE_NETWORK
// opt-in: ALLOW_PRIVATE_NETWORK is never honoured for this platform action.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/settings"
)

// installURLAllowPrivateSetting is the opt-in setting for private hosts in
// install-by-URL; it is separate from ALLOW_PRIVATE_NETWORK (app network
// capabilities) on purpose.
const installURLAllowPrivateSetting = "INSTALL_URL_ALLOW_PRIVATE_NETWORK"

// installURLPolicy returns the policy for platform-initiated install-by-URL
// fetches. s.settings is the live layered source and the key is the install
// opt-in, so private ranges stay denied unless
// INSTALL_URL_ALLOW_PRIVATE_NETWORK is on; ALLOW_PRIVATE_NETWORK is never
// consulted. selfAddrs is snapshotted once per server.
func (s *server) installURLPolicy() networkPolicy {
	var src settings.Source
	if s != nil {
		src = s.settings
	}
	return networkPolicy{
		settings:       src,
		privateSetting: installURLAllowPrivateSetting,
		resolver:       net.DefaultResolver,
		selfAddrs:      localAddresses(),
	}
}

// defaultInstallURLTransport returns the server's cached policy transport
// used when no test transport is injected, so connections are reused instead
// of leaking a transport per request.
func (s *server) defaultInstallURLTransport() *http.Transport {
	s.installURLHTTPOnce.Do(func() {
		s.installURLHTTP = newInstallURLTransport(s.installURLPolicy())
	})
	return s.installURLHTTP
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
