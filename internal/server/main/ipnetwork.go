package servermain

// IP network capability server (M4-09b).
//
// Sandboxes have no route off the box (their network namespace holds loopback
// only, c/sandbox-launcher.c), so an app that needs the internet asks the user
// for an `IpNetwork` capability. The user approves a list of hosts in the
// shell's powerbox picker; the server serves the capability itself and
// enforces, on every call:
//
//   - M4-09a's policy (ipnet.go): loopback, link-local, multicast, the server's
//     own addresses, and private ranges unless ALLOW_PRIVATE_NETWORK is on;
//   - the user-approved host allowlist, so one grant reaches only what the user
//     named (an unrestricted IpNetwork is never handed out, R3);
//   - R4's limits: 100 connections a minute and 20 open at once, per grain;
//   - one `network.connect` audit row per attempt, with the resolved address and
//     the byte counts on close (R5).
//
// `IpInterface` (inbound listeners) is deliberately not served: `capnp/ip.capnp`
// gives it `listenTcp`/`listenUdp` and no `getNetwork`, and binding a listener
// on the server's own addresses is a different capability with a different
// policy. R2's own reading of the schema allows leaving it unimplemented, so
// release 1 grants outbound access only.
//
// Nothing here is persistable (R6): there is no AppPersistent implementation, so
// `SandstormApi.save` cannot store one of these capabilities.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/ip"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
)

const (
	// ipConnPerMinute and ipConnMaxConcurrent are R4's limits, per grain.
	ipConnPerMinute     = 100
	ipConnMaxConcurrent = 20
	ipConnWindow        = time.Minute

	// maxIPNetworkHosts bounds how many hosts one approval may name, so a
	// grant cannot become a manually typed "everything".
	maxIPNetworkHosts = 32

	// maxAuditHostLen truncates a host before it reaches the audit log (R5:
	// "truncate host length"). A DNS name is at most 253 bytes, but an app
	// supplies the string, so the value is bounded rather than trusted.
	maxAuditHostLen = 200

	// ipDownstreamDoneTimeout bounds the best-effort `done` call that tells
	// the app the stream ended, so a wedged app cannot keep the connection
	// (and its audit row) open forever.
	ipDownstreamDoneTimeout = 10 * time.Second
)

// auditActionNetworkConnect is the audit action for one connection attempt,
// successful or not. Like the other action names it is stored in
// auditLog.action and operators filter on it, so keep it stable.
const auditActionNetworkConnect = "network.connect"

var (
	// errIPRateLimited and errIPTooManyConnections are R4's two refusals. They
	// are sentinels so tests (and the caller's error message) can tell them
	// apart without matching strings.
	errIPRateLimited        = errors.New("connection rate limit exceeded for this grain (100 per minute)")
	errIPTooManyConnections = errors.New("too many open connections for this grain (20 at a time)")
	errIPHostNotAllowed     = errors.New("host is not among the addresses approved for this app")
)

// ipDialer is the part of policyDialer (M4-09a) the capability uses. Tests
// substitute a fake so no real socket is opened.
type ipDialer interface {
	DialContext(ctx context.Context, host string, port uint16) (net.Conn, netip.Addr, error)
}

// ipHostAllowlist is the set of destinations one user approval names. Entries
// are either DNS names or IP literals; the keys are canonical, so
// "Example.COM." and "example.com" are one entry.
type ipHostAllowlist struct {
	// approved is what the user typed, in order, for messages. Duplicates are
	// dropped, so it lines up with keys.
	approved []string
	keys     map[string]struct{}
}

// newIPHostAllowlist validates and canonicalises the hosts a caller approved.
// It checks syntax only; the policy check (which resolves names) is a separate
// step so the caller can run it with a bounded context.
func newIPHostAllowlist(entries []string) (ipHostAllowlist, error) {
	if len(entries) == 0 {
		return ipHostAllowlist{}, errors.New("no host was approved; an unrestricted network capability is never granted")
	}
	if len(entries) > maxIPNetworkHosts {
		return ipHostAllowlist{}, fmt.Errorf("at most %d hosts may be approved at once", maxIPNetworkHosts)
	}
	a := ipHostAllowlist{keys: make(map[string]struct{}, len(entries))}
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		key, err := canonicalIPHost(entry)
		if err != nil {
			return ipHostAllowlist{}, fmt.Errorf("%q is not a host name or IP address", entry)
		}
		if _, dup := a.keys[key]; dup {
			continue
		}
		a.keys[key] = struct{}{}
		a.approved = append(a.approved, entry)
	}
	if len(a.keys) == 0 {
		return ipHostAllowlist{}, errors.New("no host was approved; an unrestricted network capability is never granted")
	}
	return a, nil
}

// canonicalIPHost maps an allowlist entry or a requested host to the form the
// allowlist compares: an IP literal without a zone, or a lower-cased DNS name
// without a trailing dot or the brackets a URL would use.
func canonicalIPHost(host string) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", errors.New("empty host")
	}
	if addr, ok := parseHostLiteral(host); ok {
		return addr.Unmap().WithZone("").String(), nil
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if !validHostName(name) {
		return "", fmt.Errorf("%q is not a host name or IP address", host)
	}
	return name, nil
}

// permits reports whether host is one of the approved destinations. A grant for
// "example.com" does not permit its addresses: an address cannot be mapped back
// to the name the user approved, so an app that wants literals must have them
// approved.
func (a ipHostAllowlist) permits(host string) bool {
	key, err := canonicalIPHost(host)
	if err != nil {
		return false
	}
	_, ok := a.keys[key]
	return ok
}

// describe renders the approved hosts for a refusal message. There is nothing
// secret here: these are the hosts the user just approved for this very app.
func (a ipHostAllowlist) describe() string {
	if len(a.approved) == 0 {
		return "none"
	}
	return strings.Join(a.approved, ", ")
}

// checkWithPolicy runs the M4-09a policy over every approved entry, resolving
// names now. A host that does not resolve, or resolves to a denied address, is
// refused at approval time rather than making every later call fail. The result
// is not cached: R7 requires the policy on every call, because DNS can change
// between approval and use.
func (a ipHostAllowlist) checkWithPolicy(ctx context.Context, p networkPolicy) error {
	for _, host := range a.approved {
		if _, err := p.resolve(ctx, host); err != nil {
			return fmt.Errorf("%q: %w", host, err)
		}
	}
	return nil
}

// ipLimits enforces R4 for one server. Counters are keyed by grain, and are in
// memory like the other limiters in this package: they are a speed bump, not
// accounting, so a restart forgets them.
type ipLimits struct {
	mu     sync.Mutex
	now    func() time.Time
	window time.Duration
	limit  int
	max    int

	recent map[types.GrainID][]time.Time
	active map[types.GrainID]int
}

func newIPLimits() *ipLimits {
	return &ipLimits{
		now:    time.Now,
		window: ipConnWindow,
		limit:  ipConnPerMinute,
		max:    ipConnMaxConcurrent,
		recent: make(map[types.GrainID][]time.Time),
		active: make(map[types.GrainID]int),
	}
}

// acquire takes one connection slot for grain, or reports which limit refused
// it. The check and both counters are one operation, so concurrent callers
// cannot both slip past the last slot. The returned release function is safe to
// call more than once and is the only way a slot comes back.
func (l *ipLimits) acquire(grain types.GrainID) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if err := l.takeRateSlotLocked(grain); err != nil {
		return nil, err
	}
	if l.active[grain] >= l.max {
		return nil, errIPTooManyConnections
	}
	l.active[grain]++

	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.active[grain] <= 1 {
				delete(l.active, grain)
				return
			}
			l.active[grain]--
		})
	}, nil
}

// takeRateSlotLocked records one attempt for grain against the per-minute
// budget, or reports the rate refusal. acquire and checkRateOnly share it, so
// the window has one implementation. The caller holds l.mu.
func (l *ipLimits) takeRateSlotLocked(grain types.GrainID) error {
	now := l.now()
	cutoff := now.Add(-l.window)
	kept := l.recent[grain][:0]
	for _, t := range l.recent[grain] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.recent[grain] = kept
		return errIPRateLimited
	}
	l.recent[grain] = append(kept, now)
	return nil
}

// checkRateOnly records one attempt against the per-minute budget without
// taking a concurrency slot. It exists so a test can spend the budget without
// holding twenty connections open; acquire takes the same slot through
// takeRateSlotLocked.
func (l *ipLimits) checkRateOnly(grain types.GrainID) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.takeRateSlotLocked(grain)
}

// ipConnSet holds the connections whose audit row has not been written yet, and
// finishes them on server shutdown. Without it a connection that never closes
// would keep its "opened" state (and its audit row) forever, which is the
// pitfall M4-09b calls out.
type ipConnSet struct {
	mu   sync.Mutex
	open map[*ipConnection]struct{}
}

func newIPConnSet() *ipConnSet {
	return &ipConnSet{open: make(map[*ipConnection]struct{})}
}

func (s *ipConnSet) add(c *ipConnection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open[c] = struct{}{}
}

func (s *ipConnSet) remove(c *ipConnection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, c)
}

// closeAll finishes every open connection with a shutdown reason, writing its
// audit row from the byte counts it reached. It is called by server.Release
// while the database is still open.
func (s *ipConnSet) closeAll() {
	s.mu.Lock()
	conns := make([]*ipConnection, 0, len(s.open))
	for c := range s.open {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.finish(errIPServerStopped)
	}
}

// errIPServerStopped is the reason recorded for a connection the server closed
// during shutdown.
var errIPServerStopped = errors.New("server shut down before the connection closed")

// ipNetworkImpl serves ip.IpNetwork for one powerbox grant: one requesting
// grain, one approving account, one host allowlist.
//
// The capability is per-grant, not per-request: the same client is handed to
// every claim of the token (there is exactly one, the token is single use) and
// the per-connection state lives in ipConnection, not here.
type ipNetworkImpl struct {
	server    *server
	grainID   types.GrainID
	accountID types.AccountID
	// sessionID is the user session that approved the grant. UDP relay
	// sockets and limits are keyed by grain and session (M17-20), and the
	// capability is registered under it with M17-16's revocation registry.
	sessionID string
	hosts     ipHostAllowlist
}

// ipRemoteHostImpl is the `IpRemoteHost` handed to the app: one approved host,
// waiting for a port.
type ipRemoteHostImpl struct {
	net  ipNetworkImpl
	host string
}

// tcpPortImpl is the `TcpPort` handed to the app: one approved host and one
// port. Each `connect` call is one audited connection.
type tcpPortImpl struct {
	net  ipNetworkImpl
	host string
	port uint16
}

// ipNetworkError turns a policy or limit failure into the exception the app
// sees. The wrapped sentinel is kept for tests and for the audit reason.
func ipNetworkError(method string, err error) error {
	return exc.New(exc.Failed, method, err.Error())
}

// GetRemoteHost implements IpNetwork.getRemoteHost, the form an app uses when
// it already has an address. The address must literally be one the user
// approved: a name grant does not imply its addresses, because an address
// cannot be mapped back to the name the user consented to.
func (n ipNetworkImpl) GetRemoteHost(ctx context.Context, p ip.IpNetwork_getRemoteHost) error {
	addrStruct, err := p.Args().Address()
	if err != nil {
		return exc.WrapError("IpNetwork.getRemoteHost", err)
	}
	addr, ok := ipAddressToAddr(addrStruct)
	if !ok {
		return exc.New(exc.Failed, "IpNetwork.getRemoteHost", "the address is not a valid IPv6 or IPv4-mapped address")
	}
	host := addr.String()
	if !n.hosts.permits(host) {
		return ipNetworkError("IpNetwork.getRemoteHost",
			fmt.Errorf("%w: %s (approved: %s)", errIPHostNotAllowed, host, n.hosts.describe()))
	}
	// R7: never trust the approval. The policy runs again here, and again in
	// connect, and the dialer re-checks the address it selects.
	if err := n.policy().CheckAddr(addr); err != nil {
		return ipNetworkError("IpNetwork.getRemoteHost", err)
	}
	return returnHost(n, p.AllocResults, host)
}

// GetRemoteHostByName implements IpNetwork.getRemoteHostByName: the form a
// normal app uses, with a hostname (or an IP literal) from its own settings.
func (n ipNetworkImpl) GetRemoteHostByName(ctx context.Context, p ip.IpNetwork_getRemoteHostByName) error {
	name, err := p.Args().Address()
	if err != nil {
		return exc.WrapError("IpNetwork.getRemoteHostByName", err)
	}
	name = strings.TrimSpace(name)
	if !n.hosts.permits(name) {
		return ipNetworkError("IpNetwork.getRemoteHostByName",
			fmt.Errorf("%w: %q (approved: %s)", errIPHostNotAllowed, name, n.hosts.describe()))
	}
	// Resolve and check now so a denied destination is refused at this call
	// rather than at connect time, and so the app learns why. connect repeats
	// the check on the address it actually dials.
	if _, err := n.policy().resolve(ctx, name); err != nil {
		return ipNetworkError("IpNetwork.getRemoteHostByName", err)
	}
	return returnHost(n, p.AllocResults, name)
}

// returnHost allocates the results of a getRemoteHost* call and fills in the
// IpRemoteHost capability. The two methods return the same capability but their
// results structs are distinct generated types, so this is generic over the
// results type rather than duplicating the allocation.
//
// SetHost transfers the capability reference to the results message, which
// releases it when the message is released; do not release it here too.
func returnHost[R interface{ SetHost(ip.IpRemoteHost) error }](
	n ipNetworkImpl,
	alloc func() (R, error),
	host string,
) error {
	results, err := alloc()
	if err != nil {
		return err
	}
	return results.SetHost(ip.IpRemoteHost_ServerToClient(ipRemoteHostImpl{net: n, host: host}))
}

func (n ipNetworkImpl) policy() networkPolicy {
	if n.server == nil {
		return networkPolicy{}
	}
	return n.server.ipNet
}

// GetTcpPort implements IpRemoteHost.getTcpPort.
func (h ipRemoteHostImpl) GetTcpPort(ctx context.Context, p ip.IpRemoteHost_getTcpPort) error {
	port := p.Args().PortNum()
	if port == 0 {
		return exc.New(exc.Failed, "IpRemoteHost.getTcpPort", "port 0 is not a valid TCP port")
	}
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	tcp := ip.TcpPort_ServerToClient(tcpPortImpl{net: h.net, host: h.host, port: port})
	// SetPort transfers the reference to the results message.
	return results.SetPort(tcp)
}

// GetUdpPort implements IpRemoteHost.getUdpPort (M17-20). The UDP capability
// server and its policy/limit/audit rules live in ipnetwork_udp.go.
func (h ipRemoteHostImpl) GetUdpPort(ctx context.Context, p ip.IpRemoteHost_getUdpPort) error {
	return h.getUDPPort(ctx, p)
}

// Connect implements TcpPort.connect: it applies R4's limits, dials one of the
// policy-checked addresses, and hands the app a byte stream pair backed by the
// socket. The audit row is written when the connection ends, or immediately
// when it could not be opened.
func (t tcpPortImpl) Connect(ctx context.Context, p ip.TcpPort_connect) error {
	if t.net.server == nil {
		return exc.New(exc.Failed, "TcpPort.connect", "this capability has no server to dial from")
	}
	downstream := p.Args().Downstream()
	if !downstream.IsValid() {
		return exc.New(exc.Failed, "TcpPort.connect", "no downstream byte stream was provided")
	}
	if t.net.server.ipDialer == nil {
		return exc.New(exc.Failed, "TcpPort.connect", "this server cannot open network connections")
	}

	release, err := t.net.server.ipLimits.acquire(t.net.grainID)
	if err != nil {
		t.net.server.writeIPFailure(t.net.grainID, t.net.accountID, t.host, t.port, netip.Addr{}, err)
		return ipNetworkError("TcpPort.connect", err)
	}
	opened := false
	defer func() {
		if !opened {
			release()
		}
	}()

	conn, addr, err := t.net.server.ipDialer.DialContext(ctx, t.host, t.port)
	if err != nil {
		t.net.server.writeIPFailure(t.net.grainID, t.net.accountID, t.host, t.port, addr, err)
		return ipNetworkError("TcpPort.connect", err)
	}

	c := &ipConnection{
		server:     t.net.server,
		grainID:    t.net.grainID,
		accountID:  t.net.accountID,
		host:       t.host,
		port:       t.port,
		resolved:   addr,
		conn:       conn,
		downstream: downstream.AddRef(),
		started:    time.Now(),
		release:    release,
	}
	t.net.server.ipConns.add(c)
	opened = true

	results, err := p.AllocResults()
	if err != nil {
		c.abandon(err)
		return err
	}
	// SetUpstream transfers the reference to the results message.
	if err := results.SetUpstream(util.ByteStream_ServerToClient(ipUpstream{c: c})); err != nil {
		c.abandon(err)
		return err
	}
	go c.pump()
	return nil
}

// ipConnection is one open proxied TCP connection: the socket, the app's
// downstream sink, the byte counters, and the single-shot finish that writes
// the audit row.
type ipConnection struct {
	server    *server
	grainID   types.GrainID
	accountID types.AccountID
	host      string
	port      uint16
	resolved  netip.Addr

	conn       net.Conn
	downstream util.ByteStream

	// up counts bytes the app sent to the remote host, down counts bytes
	// received from it. Both are read by finish and written by different
	// goroutines (the pump and the app's write calls).
	up   atomic.Int64
	down atomic.Int64

	started time.Time
	once    sync.Once
	release func()
}

// pump copies the socket into the app's downstream stream until either side
// ends, then finishes the connection. It is the goroutine that owns the socket
// for reading.
func (c *ipConnection) pump() {
	// The pump, not finish, releases the downstream stream: it is the only
	// goroutine that reads from it, and finish may run on another goroutine
	// (shutdown, or the app dropping the upstream) while a write is in
	// flight. Releasing it there would be a use-after-free.
	defer c.downstream.Release()
	buf := make([]byte, 32*1024)
	var reason error
	for {
		n, err := c.conn.Read(buf)
		if n > 0 {
			if werr := c.writeDownstream(buf[:n]); werr != nil {
				reason = werr
				break
			}
			c.down.Add(int64(n))
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				reason = err
			}
			break
		}
	}
	c.finish(reason)
}

// abandon tears down a connection whose pump was never started. There is no
// pump to release the downstream stream, so this does it.
func (c *ipConnection) abandon(reason error) {
	c.finish(reason)
	c.downstream.Release()
}

// writeDownstream pushes one read from the socket into the app's stream.
func (c *ipConnection) writeDownstream(data []byte) error {
	// Write is a streaming call: it returns when the callee accepts the
	// bytes, which is the flow control the schema describes.
	return c.downstream.Write(context.Background(), func(p util.ByteStream_write_Params) error {
		return p.SetData(data)
	})
}

// finish ends the connection exactly once: it closes the socket, tells the app
// the stream ended (on a clean close), returns the concurrency slot, and writes
// the audit row with the final byte counts. reason is nil for an orderly close
// by either side and carries the failure otherwise.
//
// finish does not release the downstream stream; pump does, because pump is its
// only reader and finish can run concurrently with it.
func (c *ipConnection) finish(reason error) {
	c.once.Do(func() {
		_ = c.conn.Close()
		if reason == nil && c.downstream.IsValid() {
			// Best effort: the app learns the stream ended. Bounded so a
			// wedged app cannot hold the audit row hostage.
			ctx, cancel := context.WithTimeout(context.Background(), ipDownstreamDoneTimeout)
			fut, rel := c.downstream.Done(ctx, func(util.ByteStream_done_Params) error { return nil })
			if _, err := fut.Struct(); err != nil && c.server != nil && c.server.log != nil {
				c.server.log.Debug("ip network: downstream done failed",
					"grain", string(c.grainID), "error", err)
			}
			rel()
			cancel()
		}
		if c.release != nil {
			c.release()
		}
		if c.server != nil {
			// Write the audit row before removing the connection from the
			// open set: server.Release calls closeAll and then closes the
			// database, and closeAll only waits on connections it can still
			// see. Removing first lets an in-flight audit write race the
			// database close.
			c.server.writeIPConnection(c, reason)
			c.server.ipConns.remove(c)
		}
	})
}

// ipUpstream serves the `upstream` byte stream the app writes to; its bytes go
// to the socket.
type ipUpstream struct {
	c *ipConnection
}

func (u ipUpstream) Write(ctx context.Context, p util.ByteStream_write) error {
	data, err := p.Args().Data()
	if err != nil {
		return exc.WrapError("TcpPort.connect: upstream.write", err)
	}
	n, err := u.c.conn.Write(data)
	if n > 0 {
		u.c.up.Add(int64(n))
	}
	if err != nil {
		u.c.finish(err)
		return exc.WrapError("TcpPort.connect: upstream.write", err)
	}
	return nil
}

// Done half-closes the socket: the app has no more bytes to send, but it may
// still be waiting for a reply (an HTTP request is the common case), so the
// read loop, not this call, ends the connection.
func (u ipUpstream) Done(context.Context, util.ByteStream_done) error {
	if cw, ok := u.c.conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (u ipUpstream) ExpectSize(context.Context, util.ByteStream_expectSize) error {
	return nil
}

// Shutdown ends the connection when the app drops its last reference to the
// stream without calling done, which the schema says means the data was
// incomplete.
func (u ipUpstream) Shutdown() {
	u.c.finish(errors.New("the app dropped the connection"))
}

// writeIPConnection writes the audit row for a finished connection: host, port,
// resolved address, byte counts and how long it was open (R5), plus the reason
// when the connection did not end cleanly.
func (s *server) writeIPConnection(c *ipConnection, reason error) {
	detail := fmt.Sprintf("host=%s port=%d resolved=%s up=%d down=%d duration=%s",
		auditHost(c.host), c.port, c.resolved, c.up.Load(), c.down.Load(),
		time.Since(c.started).Round(time.Millisecond))
	if reason != nil {
		detail += " error=" + auditError(reason)
	}
	s.writeIPAudit(c.grainID, c.accountID, detail)
}

// writeIPFailure writes the audit row for an attempt that never got as far as a
// connection: the reason, and the resolved address only when one was selected
// before the failure.
func (s *server) writeIPFailure(grainID types.GrainID, accountID types.AccountID, host string, port uint16, addr netip.Addr, reason error) {
	if s == nil {
		return
	}
	detail := fmt.Sprintf("host=%s port=%d", auditHost(host), port)
	if addr.IsValid() {
		detail += " resolved=" + addr.String()
	}
	detail += " error=" + auditError(reason)
	s.writeIPAudit(grainID, accountID, detail)
}

// writeIPAudit appends one network.connect row.
func (s *server) writeIPAudit(grainID types.GrainID, accountID types.AccountID, detail string) {
	s.writeNetworkAudit(auditActionNetworkConnect, grainID, accountID, detail)
}

// writeNetworkAudit appends one IP-network audit row with the given action
// (network.connect for TCP, network.udp for UDP). It runs on the socket's own
// goroutine (or on the RPC goroutine for an early refusal), so it opens its own
// transaction; a failure to log is reported but never changes the app's result.
func (s *server) writeNetworkAudit(action string, grainID types.GrainID, accountID types.AccountID, detail string) {
	if s == nil {
		return
	}
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.logAuditFailure(grainID, err)
		return
	}
	defer tx.Rollback()
	if err := s.writeAudit(tx, accountID, action, string(grainID), detail); err != nil {
		s.logAuditFailure(grainID, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.logAuditFailure(grainID, err)
	}
}

func (s *server) logAuditFailure(grainID types.GrainID, err error) {
	if s.log != nil {
		s.log.Error("ip network: could not write the audit row",
			"grain", string(grainID), "error", err)
	}
}

// auditHost bounds and folds an app-supplied host so one audit row stays one
// line (R5). The host is not a secret: the user approved it for this app.
func auditHost(host string) string {
	host = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, host)
	if len(host) > maxAuditHostLen {
		host = host[:maxAuditHostLen] + "…"
	}
	return host
}

// auditError folds a reason for the audit row; the error text can come from the
// network and must not inject a line break.
func auditError(err error) string {
	if err == nil {
		return "none"
	}
	return auditHost(err.Error())
}

// ipAddressToAddr converts the schema's big-endian IPv6 address into a netip
// address. capnp/ip.capnp: "if the address is 1:2:3:4:5:6:7:8, then the lower
// 64 bits are 5:6:7:8 and the upper 64 bits are 1:2:3:4". IPv4 addresses
// arrive as IPv4-mapped IPv6, so the result is unmapped.
func ipAddressToAddr(a ip.IpAddress) (netip.Addr, bool) {
	var raw [16]byte
	binary.BigEndian.PutUint64(raw[0:8], a.Upper64())
	binary.BigEndian.PutUint64(raw[8:16], a.Lower64())
	addr, ok := netip.AddrFromSlice(raw[:])
	if !ok {
		return netip.Addr{}, false
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsUnspecified() && a.Upper64() == 0 && a.Lower64() == 0 {
		// 0.0.0.0/:: is "no address"; the policy refuses it, but report it as
		// invalid here so the message names the real problem.
		return netip.Addr{}, false
	}
	return addr, true
}
