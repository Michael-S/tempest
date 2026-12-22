package servermain

// IP network policy, resolution and dialing (M4-09a).
//
// Sandboxes run in a private network namespace with only loopback
// (c/sandbox-launcher.c), so every outbound connection an app makes is proxied
// by the platform through an IpNetwork capability (M4-09b). This file is the
// security core that capability uses:
//
//   - networkPolicy.Check / CheckAddr reject SSRF targets: loopback,
//     link-local, multicast, unspecified, limited broadcast, the server's own
//     addresses, and (unless the policy's private setting is on) RFC 1918 and
//     IPv6 unique-local ranges. The private setting defaults to
//     ALLOW_PRIVATE_NETWORK; install-by-URL uses its own opt-in key.
//   - networkPolicy.resolve turns a hostname into policy-checked addresses,
//     IPv6 first.
//   - policyDialer connects only to an address resolve checked, never to a
//     hostname, so a second DNS answer cannot swap in a denied address
//     (DNS rebinding).
//
// TLS: apps run TLS themselves over the byte stream the capability returns;
// the platform neither terminates TLS nor inspects the payload. For protocols
// without TLS the platform does see plaintext bytes as they are copied
// through, so the proxy is not an encryption boundary and apps must not
// treat it as one.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/settings"
)

// errAddressDenied is wrapped by every policy refusal. The message is what an
// app receives, so it names the reason without leaking the server's address
// list.
var errAddressDenied = errors.New("address is not permitted by the network policy")

// addrResolver is the part of *net.Resolver the policy needs. It exists so
// tests can substitute fixed DNS answers (including rebinding ones) without
// touching the network.
type addrResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// networkPolicy decides which destinations an app may reach, and resolves
// hostnames to addresses that have passed that decision.
//
// allowPrivate is read from the settings source on each check rather than
// captured at construction, so an admin flipping the private-network setting
// takes effect for the next connection without a restart.
type networkPolicy struct {
	settings settings.Source
	// privateSetting names the boolean setting that opens private ranges;
	// empty means "ALLOW_PRIVATE_NETWORK".
	privateSetting string
	resolver       addrResolver
	selfAddrs      []netip.Addr
}

// newNetworkPolicy builds the policy from the live settings source and
// records the server's own interface addresses so they can be denied.
func newNetworkPolicy(src settings.Source) networkPolicy {
	return networkPolicy{
		settings:  src,
		resolver:  net.DefaultResolver,
		selfAddrs: localAddresses(),
	}
}

// localAddresses returns the addresses assigned to this host's interfaces,
// unmapped and without zones, so CheckAddr can refuse them even when they are
// globally routable (reaching the server itself is never a legitimate app
// destination). Failure is ignored: the denylist still covers loopback and
// private ranges.
func localAddresses() []netip.Addr {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var ret []netip.Addr
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(ipnet.IP)
		if !ok {
			continue
		}
		ret = append(ret, addr.Unmap().WithZone(""))
	}
	return ret
}

// privateSettingName is the settings key that controls private destinations.
func (p networkPolicy) privateSettingName() string {
	if p.privateSetting != "" {
		return p.privateSetting
	}
	return "ALLOW_PRIVATE_NETWORK"
}

// allowPrivate reports whether private destinations are currently permitted.
// A policy built without a settings source (tests, or a zero value) is
// closed.
func (p networkPolicy) allowPrivate() bool {
	if p.settings == nil {
		return false
	}
	return p.settings.GetBool(p.privateSettingName())
}

// Check reports whether host may be contacted. host is either an IP literal
// (IPv4, IPv6, optionally bracketed or v4-mapped) or a DNS name; a name is
// resolved and every returned address must pass. Any refused address refuses
// the whole host: a name that answers with one public and one loopback
// address is a rebinding attempt, not a partly usable host.
func (p networkPolicy) Check(host string) error {
	_, err := p.resolve(context.Background(), host)
	return err
}

// CheckAddr reports whether addr may be contacted. It is capitalized so the
// dial path (and M4-09b) can re-check an address selected earlier instead of
// trusting the caller.
func (p networkPolicy) CheckAddr(addr netip.Addr) error {
	return p.checkAddr(addr, p.allowPrivate())
}

// checkAddr is CheckAddr with the setting already resolved, so resolve does
// not read the settings source once per address.
func (p networkPolicy) checkAddr(addr netip.Addr, allowPrivate bool) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address", errAddressDenied)
	}
	// Unmap first: ::ffff:127.0.0.1 is loopback, not a global IPv6 address.
	// The zone is dropped so a zoned literal cannot dodge the self-address
	// comparison.
	addr = addr.Unmap().WithZone("")
	switch {
	case addr.IsUnspecified(),
		addr.IsLoopback(),
		addr.IsLinkLocalUnicast(),
		addr.IsLinkLocalMulticast(),
		addr.IsInterfaceLocalMulticast(),
		addr.IsMulticast():
		return fmt.Errorf("%w: %s is a non-routable or local address", errAddressDenied, addr)
	case addr == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return fmt.Errorf("%w: %s is the limited broadcast address", errAddressDenied, addr)
	case addr.IsPrivate() && !allowPrivate:
		return fmt.Errorf("%w: %s is a private address (set %s to allow these)", errAddressDenied, addr, p.privateSettingName())
	}
	for _, self := range p.selfAddrs {
		if self == addr {
			return fmt.Errorf("%w: %s is this server's own address", errAddressDenied, addr)
		}
	}
	return nil
}

// resolve returns the policy-checked addresses for host, IPv6 first. The
// caller dials one of these addresses directly and must not resolve the
// name again.
func (p networkPolicy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	allowPrivate := p.allowPrivate()
	if addr, ok := parseHostLiteral(host); ok {
		if err := p.checkAddr(addr, allowPrivate); err != nil {
			return nil, err
		}
		return []netip.Addr{addr.Unmap().WithZone("")}, nil
	}
	if !validHostName(host) {
		return nil, fmt.Errorf("%w: invalid host %q", errAddressDenied, host)
	}
	if p.resolver == nil {
		return nil, fmt.Errorf("resolving %q: no resolver configured", host)
	}
	ips, err := p.resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolving %q: %w", host, err)
	}
	seen := make(map[netip.Addr]bool, len(ips))
	addrs := make([]netip.Addr, 0, len(ips))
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
		if err := p.checkAddr(addr, allowPrivate); err != nil {
			return nil, fmt.Errorf("%q resolves to %s: %w", host, addr, err)
		}
		addrs = append(addrs, addr)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolving %q: no usable addresses", host)
	}
	// Stable so the resolver's order among the v6 addresses (and among the v4
	// ones) is preserved; only the family preference is imposed here.
	sort.SliceStable(addrs, func(i, j int) bool {
		return addrs[i].Is6() && addrs[j].Is4()
	})
	return addrs, nil
}

// parseHostLiteral parses an IP literal, accepting the bracket form used in
// URLs and IPv4-mapped IPv6 addresses. A zone is accepted here and stripped
// by the caller.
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

// validHostName rejects empty hosts, host:port pairs, URLs and anything else
// that is not a plain DNS name, so a caller cannot smuggle a separator past
// the policy. An IPv4 literal that failed to parse is not a name either (the
// numeric-last-label rule below catches "1.2.3.999").
func validHostName(host string) bool {
	host = strings.TrimSpace(host)
	host = strings.TrimSuffix(host, ".")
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
	// A name whose last label is all digits is a malformed IP literal, not a
	// hostname; refusing it avoids handing the resolver something that
	// different libc versions parse differently.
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

// contextDialer is the part of *net.Dialer the policy dialer uses; tests
// substitute a fake to observe the exact address and to simulate a hang.
type contextDialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// policyDialer connects to policy-checked addresses. Addresses are tried
// sequentially in the order resolve returned them (IPv6 first, then IPv4),
// each with the same overall timeout, so one family being unreachable falls
// back to the other.
type policyDialer struct {
	policy  networkPolicy
	timeout time.Duration
	dialer  contextDialer
}

// dialTimeout bounds one DialContext call, including its DNS lookup.
const dialTimeout = 30 * time.Second

func newPolicyDialer(policy networkPolicy) *policyDialer {
	return &policyDialer{
		policy:  policy,
		timeout: dialTimeout,
		dialer: &net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		},
	}
}

// DialContext resolves host, checks every address it resolves to, and opens a
// TCP connection to one of those checked addresses (never to the hostname, so
// a second DNS answer cannot redirect the connection). It returns the
// connection and the address actually dialed, which callers record for audit.
//
// A policy refusal on the selected address is returned immediately and is not
// retried on the next address; connection errors are tried against the
// remaining addresses and the first error is returned if all fail.
func (d *policyDialer) DialContext(ctx context.Context, host string, port uint16) (net.Conn, netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()

	addrs, err := d.policy.resolve(ctx, host)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	var firstErr error
	for _, addr := range addrs {
		// Re-check the selected address: a caller (or a future edit) that
		// hands us an address list cannot skip the policy.
		if err := d.policy.CheckAddr(addr); err != nil {
			return nil, netip.Addr{}, err
		}
		conn, err := d.dialer.DialContext(ctx, "tcp", net.JoinHostPort(addr.String(), strconv.Itoa(int(port))))
		if err == nil {
			return conn, addr, nil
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
	return nil, netip.Addr{}, firstErr
}
