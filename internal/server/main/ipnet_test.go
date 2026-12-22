package servermain

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"zenhack.net/go/tempest/internal/server/settings"
)

// fakeResolver returns canned DNS answers. answersFn, when set, takes the
// 1-based call number so a test can simulate a name whose answer changes
// between lookups (DNS rebinding).
type fakeResolver struct {
	answers   map[string][]string
	answersFn func(call int) []string
	err       error
	calls     int
}

func (f *fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	var raw []string
	if f.answersFn != nil {
		raw = f.answersFn(f.calls)
	} else {
		raw = f.answers[host]
	}
	ret := make([]net.IPAddr, 0, len(raw))
	for _, s := range raw {
		ret = append(ret, net.IPAddr{IP: net.ParseIP(s)})
	}
	return ret, nil
}

// testPolicy builds a policy with no self addresses, so the outcome of a
// check depends only on the address and the settings source.
func testPolicy(src settings.Source, r addrResolver) networkPolicy {
	return networkPolicy{settings: src, resolver: r}
}

func TestDenylistLoopback(t *testing.T) {
	t.Parallel()
	p := testPolicy(fakeSource{}, nil)
	for _, host := range []string{
		"127.0.0.1",
		"127.0.0.53",
		"::1",
		"[::1]",
		"::ffff:127.0.0.1", // the classic IPv4-mapped bypass (R2)
		"::ffff:7f00:1",
		"[::ffff:127.0.0.1]",
	} {
		if err := p.Check(host); err == nil {
			t.Errorf("Check(%q) = nil, want a policy refusal", host)
		} else if !errors.Is(err, errAddressDenied) {
			t.Errorf("Check(%q) = %v, want it to wrap errAddressDenied", host, err)
		}
	}
}

func TestDenylistPrivateRanges(t *testing.T) {
	t.Parallel()
	p := testPolicy(fakeSource{}, nil)

	denied := []string{
		// RFC 1918
		"10.0.0.1", "10.255.255.255", "172.16.0.1", "172.31.255.254", "192.168.0.1",
		// IPv6 unique-local (fc00::/7)
		"fc00::1", "fd12:3456:789a::1",
		// link-local (v4 and v6)
		"169.254.1.1", "fe80::1", "fe80::1%eth0",
		// multicast
		"224.0.0.1", "239.255.255.250", "ff02::1", "ff01::1",
		// unspecified and limited broadcast
		"0.0.0.0", "::", "255.255.255.255",
		// v4-mapped forms of private/link-local
		"::ffff:10.0.0.1", "::ffff:169.254.1.1",
		// malformed or non-host strings
		"", "   ", "example.com:80", "http://example.com/", "a b", "1.2.3.999", "localhost:8080",
	}
	for _, host := range denied {
		if err := p.Check(host); err == nil {
			t.Errorf("Check(%q) = nil, want a policy refusal", host)
		}
	}

	allowed := []string{
		"93.184.216.34",
		"2606:2800:220:1:248:1893:25c8:1946",
		"[2606:2800:220:1:248:1893:25c8:1946]",
	}
	for _, host := range allowed {
		if err := p.Check(host); err != nil {
			t.Errorf("Check(%q) = %v, want nil", host, err)
		}
	}
}

func TestDenylistServerOwnAddresses(t *testing.T) {
	t.Parallel()
	own, err := netip.ParseAddr("93.184.216.34")
	if err != nil {
		t.Fatal(err)
	}
	p := networkPolicy{settings: fakeSource{}, selfAddrs: []netip.Addr{own}}
	if err := p.CheckAddr(own); err == nil {
		t.Error("CheckAddr of the server's own address = nil, want a refusal")
	}
	// The parsed literal form takes the same path as a resolved address.
	if err := p.Check("93.184.216.34"); err == nil {
		t.Error("Check of the server's own address = nil, want a refusal")
	}
	// A v4-mapped spelling of the same address is still the same address.
	if err := p.Check("::ffff:93.184.216.34"); err == nil {
		t.Error("Check of the v4-mapped own address = nil, want a refusal")
	}
}

func TestAllowPrivateWhenConfigured(t *testing.T) {
	t.Parallel()
	src := fakeSource{"ALLOW_PRIVATE_NETWORK": "true"}
	p := testPolicy(src, nil)

	for _, host := range []string{"10.0.0.1", "172.16.5.4", "192.168.1.1", "fc00::1", "fd12::1", "::ffff:10.0.0.1"} {
		if err := p.Check(host); err != nil {
			t.Errorf("Check(%q) with ALLOW_PRIVATE_NETWORK on = %v, want nil", host, err)
		}
	}
	// Turning it on must not open loopback, link-local, multicast or the
	// unspecified address.
	for _, host := range []string{"127.0.0.1", "::1", "169.254.1.1", "fe80::1", "ff02::1", "224.0.0.1", "0.0.0.0", "::", "255.255.255.255"} {
		if err := p.Check(host); err == nil {
			t.Errorf("Check(%q) with ALLOW_PRIVATE_NETWORK on = nil, want a refusal", host)
		}
	}

	// The setting is read per check, so an admin turning it off applies to
	// the next connection without rebuilding the policy.
	src["ALLOW_PRIVATE_NETWORK"] = "false"
	if err := p.Check("10.0.0.1"); err == nil {
		t.Error("Check(10.0.0.1) after clearing ALLOW_PRIVATE_NETWORK = nil, want a refusal")
	}
}

func TestInstallURLPolicyPrivateNetworkOptIn(t *testing.T) {
	t.Parallel()
	src := fakeSource{}
	own, err := netip.ParseAddr("93.184.216.34")
	if err != nil {
		t.Fatal(err)
	}
	newPolicy := func() networkPolicy {
		return networkPolicy{
			settings:       src,
			privateSetting: installURLAllowPrivateSetting,
			selfAddrs:      []netip.Addr{own},
		}
	}
	p := newPolicy()

	// Off by default: private ranges are refused and the message names the
	// install opt-in, not the app-only setting.
	for _, host := range []string{"10.0.0.1", "172.16.5.4", "192.168.1.1", "fc00::1", "fd12::1", "::ffff:10.0.0.1"} {
		err := p.Check(host)
		if !errors.Is(err, errAddressDenied) {
			t.Errorf("Check(%q) with install opt-in off = %v, want errAddressDenied", host, err)
			continue
		}
		if !strings.Contains(err.Error(), installURLAllowPrivateSetting) {
			t.Errorf("Check(%q) refusal %q does not name %s", host, err, installURLAllowPrivateSetting)
		}
	}

	// ALLOW_PRIVATE_NETWORK alone must not open the install policy.
	src["ALLOW_PRIVATE_NETWORK"] = "true"
	if err := p.Check("10.0.0.1"); !errors.Is(err, errAddressDenied) {
		t.Errorf("Check(10.0.0.1) with only ALLOW_PRIVATE_NETWORK on = %v, want errAddressDenied", err)
	}

	// Turning the install opt-in on applies to the next check on the same
	// policy (no rebuild), and opens RFC 1918 / ULA only.
	src[installURLAllowPrivateSetting] = "true"
	for _, host := range []string{"10.0.0.1", "172.16.5.4", "192.168.1.1", "fc00::1", "fd12::1", "::ffff:10.0.0.1"} {
		if err := p.Check(host); err != nil {
			t.Errorf("Check(%q) with install opt-in on = %v, want nil", host, err)
		}
	}
	for _, host := range []string{
		"127.0.0.1", "::1", "::ffff:127.0.0.1",
		"169.254.169.254", "fe80::1",
		"224.0.0.1", "ff02::1",
		"0.0.0.0", "::", "255.255.255.255",
		"93.184.216.34",
	} {
		if err := p.Check(host); !errors.Is(err, errAddressDenied) {
			t.Errorf("Check(%q) with install opt-in on = %v, want errAddressDenied", host, err)
		}
	}

	// The dial path honors the same live setting: private succeeds only when
	// on, and the always-refused addresses never reach the dialer.
	r := &fakeResolver{answers: map[string][]string{
		"mirror.example": {"10.0.0.5"},
		"meta.example":   {"169.254.169.254"},
	}}
	d := &recordingDialer{conn: newPipeConn(t)}
	pd := &policyDialer{
		policy: networkPolicy{
			settings:       src,
			privateSetting: installURLAllowPrivateSetting,
			resolver:       r,
		},
		timeout: time.Second,
		dialer:  d,
	}
	conn, addr, err := pd.DialContext(context.Background(), "mirror.example", 443)
	if err != nil {
		t.Fatalf("DialContext(mirror.example) with install opt-in on = %v, want nil", err)
	}
	_ = conn.Close()
	if addr.String() != "10.0.0.5" {
		t.Errorf("dialed %v, want 10.0.0.5", addr)
	}

	src[installURLAllowPrivateSetting] = "false"
	before := len(d.addrs)
	if _, _, err := pd.DialContext(context.Background(), "mirror.example", 443); !errors.Is(err, errAddressDenied) {
		t.Errorf("DialContext(mirror.example) after turning opt-in off = %v, want errAddressDenied", err)
	}
	if len(d.addrs) != before {
		t.Errorf("dialer saw %d connections after refusal, want none", len(d.addrs)-before)
	}

	src[installURLAllowPrivateSetting] = "true"
	if _, _, err := pd.DialContext(context.Background(), "meta.example", 443); !errors.Is(err, errAddressDenied) {
		t.Errorf("DialContext(meta.example) with install opt-in on = %v, want errAddressDenied", err)
	}
	if len(d.addrs) != before {
		t.Errorf("dialer saw %d connections for a metadata address, want none", len(d.addrs)-before)
	}
}

func TestResolvePrefersIPv6(t *testing.T) {
	t.Parallel()
	const host = "dual.example"
	r := &fakeResolver{answers: map[string][]string{
		host: {"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"},
	}}
	p := testPolicy(fakeSource{}, r)

	addrs, err := p.resolve(context.Background(), host)
	if err != nil {
		t.Fatalf("resolve(%q) = %v", host, err)
	}
	if len(addrs) != 2 {
		t.Fatalf("resolve(%q) returned %d addresses (%v), want 2", host, len(addrs), addrs)
	}
	if !addrs[0].Is6() {
		t.Errorf("resolve(%q)[0] = %v, want the IPv6 address first", host, addrs[0])
	}
	if !addrs[1].Is4() {
		t.Errorf("resolve(%q)[1] = %v, want the IPv4 address second", host, addrs[1])
	}

	// The policy-only entry point accepts the same name.
	if err := p.Check(host); err != nil {
		t.Errorf("Check(%q) = %v, want nil", host, err)
	}
}

func TestResolveFallsBackToIPv4(t *testing.T) {
	t.Parallel()
	const host = "v4only.example"
	r := &fakeResolver{answers: map[string][]string{
		host: {"93.184.216.34", "93.184.216.35"},
	}}
	p := testPolicy(fakeSource{}, r)

	addrs, err := p.resolve(context.Background(), host)
	if err != nil {
		t.Fatalf("resolve(%q) = %v", host, err)
	}
	if len(addrs) != 2 {
		t.Fatalf("resolve(%q) returned %d addresses (%v), want 2", host, len(addrs), addrs)
	}
	for i, addr := range addrs {
		if !addr.Is4() {
			t.Errorf("resolve(%q)[%d] = %v, want IPv4", host, i, addr)
		}
	}
	// The resolver's order within a family is kept.
	if addrs[0].String() != "93.184.216.34" || addrs[1].String() != "93.184.216.35" {
		t.Errorf("resolve(%q) = %v, want the resolver's order preserved", host, addrs)
	}
}

func TestResolveRejectsDeniedAddress(t *testing.T) {
	t.Parallel()
	p := testPolicy(fakeSource{}, &fakeResolver{answers: map[string][]string{
		// One public answer is not enough: a name answering with a loopback
		// address too is refused as a whole.
		"mixed.example":    {"93.184.216.34", "127.0.0.1"},
		"only.example":     {"10.0.0.1"},
		"empty.example":    {},
		"v6mapped.example": {"::ffff:169.254.1.1"},
	}})

	for _, host := range []string{"mixed.example", "only.example", "empty.example", "v6mapped.example"} {
		addrs, err := p.resolve(context.Background(), host)
		if err == nil {
			t.Errorf("resolve(%q) = %v, want an error", host, addrs)
		}
		if len(addrs) != 0 {
			t.Errorf("resolve(%q) returned addresses %v alongside the error", host, addrs)
		}
	}

	// A resolver failure is surfaced, not turned into an empty allowlist.
	p = testPolicy(fakeSource{}, &fakeResolver{err: errors.New("no such host")})
	if _, err := p.resolve(context.Background(), "boom.example"); err == nil {
		t.Error("resolve with a failing resolver = nil, want an error")
	}
}

func TestConnectTimeout(t *testing.T) {
	t.Parallel()
	d := &recordingDialer{block: true}
	pd := &policyDialer{
		policy:  testPolicy(fakeSource{}, nil),
		timeout: 50 * time.Millisecond,
		dialer:  d,
	}
	start := time.Now()
	_, _, err := pd.DialContext(context.Background(), "203.0.113.10", 80)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("DialContext to a hanging dialer = nil, want a timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("DialContext error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("DialContext took %v, want it bounded by the 50ms timeout", elapsed)
	}
	if len(d.addrs) != 1 || d.addrs[0] != "tcp 203.0.113.10:80" {
		t.Errorf("dialer saw %v, want one dial to the literal address", d.addrs)
	}

	// The production dialer carries the step's 30s bound.
	prod := newPolicyDialer(testPolicy(fakeSource{}, nil))
	if prod.timeout != 30*time.Second {
		t.Errorf("default dial timeout = %v, want 30s", prod.timeout)
	}
	nd, ok := prod.dialer.(*net.Dialer)
	if !ok {
		t.Fatalf("default dialer is %T, want *net.Dialer", prod.dialer)
	}
	if nd.Timeout != 30*time.Second {
		t.Errorf("net.Dialer.Timeout = %v, want 30s", nd.Timeout)
	}
	if nd.KeepAlive == 0 {
		t.Error("net.Dialer.KeepAlive is unset")
	}
}

func TestDialUsesCheckedAddress(t *testing.T) {
	t.Parallel()
	const host = "rebind.example"

	// Rebinding simulation: the first lookup is public, every later lookup
	// (which a hostname dial would do) answers loopback.
	r := &fakeResolver{answersFn: func(call int) []string {
		if call == 1 {
			return []string{"93.184.216.34"}
		}
		return []string{"127.0.0.1"}
	}}
	d := &recordingDialer{conn: newPipeConn(t)}
	pd := &policyDialer{policy: testPolicy(fakeSource{}, r), timeout: time.Second, dialer: d}

	conn, addr, err := pd.DialContext(context.Background(), host, 443)
	if err != nil {
		t.Fatalf("DialContext(%q) = %v", host, err)
	}
	defer func() { _ = conn.Close() }()
	if addr.String() != "93.184.216.34" {
		t.Errorf("DialContext returned address %v, want the checked 93.184.216.34", addr)
	}
	if r.calls != 1 {
		t.Errorf("resolver called %d times, want 1 (no re-resolution at connect time)", r.calls)
	}
	if len(d.addrs) != 1 || d.addrs[0] != "tcp 93.184.216.34:443" {
		t.Errorf("dialer saw %v, want one dial to the checked IP literal", d.addrs)
	}

	// A name that answers with a denied address is refused before any dial.
	r2 := &fakeResolver{answers: map[string][]string{host: {"127.0.0.1"}}}
	d2 := &recordingDialer{conn: newPipeConn(t)}
	pd2 := &policyDialer{policy: testPolicy(fakeSource{}, r2), timeout: time.Second, dialer: d2}
	if _, _, err := pd2.DialContext(context.Background(), host, 443); err == nil {
		t.Error("DialContext to a name resolving to loopback = nil, want a refusal")
	}
	if len(d2.addrs) != 0 {
		t.Errorf("dialer was called with %v, want no dial at all", d2.addrs)
	}
}

func TestDialFallsBackFromIPv6ToIPv4(t *testing.T) {
	t.Parallel()
	const host = "v6down.example"
	r := &fakeResolver{answers: map[string][]string{
		host: {"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"},
	}}
	conn := newPipeConn(t)
	d := &failFirstDialer{conn: conn}
	pd := &policyDialer{policy: testPolicy(fakeSource{}, r), timeout: time.Second, dialer: d}

	got, addr, err := pd.DialContext(context.Background(), host, 80)
	if err != nil {
		t.Fatalf("DialContext(%q) = %v", host, err)
	}
	defer func() { _ = got.Close() }()
	if len(d.addrs) != 2 {
		t.Fatalf("dialer saw %v, want the IPv6 then the IPv4 address", d.addrs)
	}
	if d.addrs[0] != "tcp [2606:2800:220:1:248:1893:25c8:1946]:80" {
		t.Errorf("first dial = %q, want the IPv6 address first", d.addrs[0])
	}
	if d.addrs[1] != "tcp 93.184.216.34:80" || addr.String() != "93.184.216.34" {
		t.Errorf("second dial = %q (addr %v), want the IPv4 fallback 93.184.216.34", d.addrs[1], addr)
	}
}

// recordingDialer records each dial and then blocks, fails or succeeds as the
// test configured.
type recordingDialer struct {
	addrs []string
	conn  net.Conn
	err   error
	block bool
}

func (d *recordingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.addrs = append(d.addrs, network+" "+address)
	if d.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if d.err != nil {
		return nil, d.err
	}
	return d.conn, nil
}

// failFirstDialer fails the first dial (the IPv6 address) and succeeds on the
// next one.
type failFirstDialer struct {
	addrs []string
	conn  net.Conn
}

func (d *failFirstDialer) DialContext(_ context.Context, network, address string) (net.Conn, error) {
	d.addrs = append(d.addrs, network+" "+address)
	if len(d.addrs) == 1 {
		return nil, errors.New("network is unreachable")
	}
	return d.conn, nil
}

// newPipeConn returns one end of an in-memory net.Conn; the other end is
// closed by the test cleanup.
func newPipeConn(t *testing.T) net.Conn {
	t.Helper()
	ours, theirs := net.Pipe()
	t.Cleanup(func() { _ = theirs.Close() })
	return ours
}
