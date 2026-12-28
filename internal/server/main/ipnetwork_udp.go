package servermain

// UDP support for the IP network capability (M17-20).
//
// An app gets a `UdpPort` from `IpRemoteHost.getUdpPort(port)` and calls
// `UdpPort.send(message, returnPort)`. The platform relays datagrams through a
// server-managed socket bound to an ephemeral local port (NAT-like); the socket
// is keyed by grain, user session and destination (host, port), so repeated
// sends to the same destination reuse one source port. Replies are delivered
// by calling `send` on the app-supplied `returnPort` capability; a send call
// itself never waits for packets.
//
// Security mirrors M4-09a/M4-09b:
//
//   - every send re-checks the approved host list and the policy on the pinned
//     resolved address; the socket is opened only after policy.resolve checks
//     every DNS answer, and the resolved address is pinned for the socket's
//     lifetime (no per-datagram re-resolution);
//   - replies are delivered only when they arrive from the pinned destination
//     address and port; a datagram from anywhere else is dropped (reflection
//     and amplification risk);
//   - per grain/session limits bound the packet rate, byte rate and open
//     sockets, and received datagrams wait in a bounded queue that drops when
//     full;
//   - a socket closes on capability release, session/grant revocation (the
//     M17-16 registry), idle timeout, or server shutdown;
//   - one `network.udp` audit row is written per socket lifetime and for each
//     refused send, with the same host folding and bounded host length as
//     `network.connect`. Payloads are never logged.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/ip"
	"zenhack.net/go/tempest/internal/common/types"
)

const (
	// udpDefaultIdleTimeout closes an idle relay socket (and writes its audit
	// row). The server field overrides it so tests do not have to wait a
	// minute; production keeps the constant.
	udpDefaultIdleTimeout = 60 * time.Second

	// udpPacketsPerMinute, udpBytesPerMinute and udpMaxConcurrent are R2's
	// per-grain/session limits, the UDP analogue of TCP's 100 connections a
	// minute and 20 open at once.
	udpPacketsPerMinute = 600
	udpBytesPerMinute   = 1 << 20
	udpMaxConcurrent    = 20

	// udpMaxDatagramSize is the largest possible UDP payload (IPv4 65507;
	// IPv6 allows slightly more, so 65535 is used as the receive bound).
	udpMaxDatagramSize = 65507

	// udpRecvQueueLen bounds the per-socket queue of received datagrams
	// awaiting delivery to the app's returnPort callback.
	udpRecvQueueLen = 64

	// udpDeliveryTimeout bounds one callback into the app's returnPort so a
	// wedged app cannot stall delivery forever.
	udpDeliveryTimeout = 10 * time.Second

	// udpReadBufferBytes caps the kernel receive buffer kept per socket.
	udpReadBufferBytes = 256 * 1024
)

// auditActionNetworkUDP is the audit action for a UDP relay attempt or socket
// lifetime. Like network.connect it is stored in auditLog.action and operators
// filter on it, so keep it stable.
const auditActionNetworkUDP = "network.udp"

var (
	// errUDPRateLimited, errUDPByteLimit and errUDPTooManySockets are R2's
	// three limit refusals. They are sentinels so tests can tell them apart
	// without matching strings.
	errUDPRateLimited    = errors.New("datagram rate limit exceeded for this grain (600 packets per minute)")
	errUDPByteLimit      = errors.New("datagram byte limit exceeded for this grain (1 MiB per minute)")
	errUDPTooManySockets = errors.New("too many open UDP sockets for this grain (20 at a time)")
	errUDPTooLarge       = errors.New("datagram exceeds the maximum UDP payload (65507 bytes)")
	errUDPServerStopped  = errors.New("server shut down before the UDP socket closed")
	errUDPIdleTimeout    = errors.New("UDP socket idle timeout")
	errUDPCapabilityGone = errors.New("the app dropped the UDP port capability")
)

// udpDialer is the part of the network policy that opens a relay socket. It
// exists as an interface so tests can supply a local UDP socket while the
// production implementation resolves and checks through M4-09a's policy (which
// refuses loopback, so a test cannot reach a local server through it).
type udpDialer interface {
	// OpenUDP resolves and policy-checks host, binds an ephemeral local UDP
	// socket for the pinned address's family, and returns the socket, the
	// pinned peer (resolved address + port) and the resolved address.
	OpenUDP(ctx context.Context, host string, port uint16) (net.PacketConn, netip.AddrPort, netip.Addr, error)
}

// policyUDPDialer is production's udpDialer: it resolves through the policy,
// checks every answer, pins the first usable address and binds an ephemeral
// wildcard socket of that address's family.
type policyUDPDialer struct {
	policy  networkPolicy
	timeout time.Duration
}

func newPolicyUDPDialer(policy networkPolicy) *policyUDPDialer {
	return &policyUDPDialer{policy: policy, timeout: dialTimeout}
}

func (d *policyUDPDialer) OpenUDP(ctx context.Context, host string, port uint16) (net.PacketConn, netip.AddrPort, netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()

	addrs, err := d.policy.resolve(ctx, host)
	if err != nil {
		return nil, netip.AddrPort{}, netip.Addr{}, err
	}
	var firstErr error
	for _, addr := range addrs {
		// Re-check the selected address: a caller that hands us an address
		// list cannot skip the policy.
		if err := d.policy.CheckAddr(addr); err != nil {
			return nil, netip.AddrPort{}, netip.Addr{}, err
		}
		addr = addr.Unmap().WithZone("")
		network := "udp6"
		local := &net.UDPAddr{IP: net.IPv6unspecified, Port: 0}
		if addr.Is4() {
			network = "udp4"
			local.IP = net.IPv4zero
		}
		conn, err := net.ListenUDP(network, local)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// Bound the kernel receive queue too; userspace additionally bounds
		// the delivery queue and drops what does not fit.
		_ = conn.SetReadBuffer(udpReadBufferBytes)
		return conn, netip.AddrPortFrom(addr, port), addr, nil
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("no address to bind for %q", host)
	}
	return nil, netip.AddrPort{}, netip.Addr{}, firstErr
}

// udpLimitKey scopes R2's limits to one grain and user session.
type udpLimitKey struct {
	grainID   types.GrainID
	sessionID string
}

type udpByteEvent struct {
	at time.Time
	n  int
}

// udpLimits enforces R2's per-grain/session packet rate, byte rate and open
// socket cap. Counters are in memory like the other limiters in this package:
// they are a speed bump, not accounting, so a restart forgets them.
type udpLimits struct {
	mu     sync.Mutex
	now    func() time.Time
	window time.Duration

	maxPackets int
	maxBytes   int
	maxSockets int

	packets map[udpLimitKey][]time.Time
	bytes   map[udpLimitKey][]udpByteEvent
	active  map[udpLimitKey]int
}

func newUDPLimits() *udpLimits {
	return &udpLimits{
		now:        time.Now,
		window:     time.Minute,
		maxPackets: udpPacketsPerMinute,
		maxBytes:   udpBytesPerMinute,
		maxSockets: udpMaxConcurrent,
		packets:    make(map[udpLimitKey][]time.Time),
		bytes:      make(map[udpLimitKey][]udpByteEvent),
		active:     make(map[udpLimitKey]int),
	}
}

// admit records one datagram of size bytes against the key's packet and byte
// budgets, or reports which refusal applies. Pruning, both checks and the
// recording are one operation under the mutex.
func (l *udpLimits) admit(key udpLimitKey, size int) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	cutoff := now.Add(-l.window)

	keptPackets := l.packets[key][:0]
	for _, t := range l.packets[key] {
		if t.After(cutoff) {
			keptPackets = append(keptPackets, t)
		}
	}
	if len(keptPackets) >= l.maxPackets {
		l.packets[key] = keptPackets
		return errUDPRateLimited
	}

	keptBytes := l.bytes[key][:0]
	total := 0
	for _, e := range l.bytes[key] {
		if e.at.After(cutoff) {
			keptBytes = append(keptBytes, e)
			total += e.n
		}
	}
	if total+size > l.maxBytes {
		l.bytes[key] = keptBytes
		return errUDPByteLimit
	}

	l.packets[key] = append(keptPackets, now)
	l.bytes[key] = append(keptBytes, udpByteEvent{at: now, n: size})
	return nil
}

// acquireSocket takes one open-socket slot for key, or reports the concurrency
// refusal. The returned release function is idempotent.
func (l *udpLimits) acquireSocket(key udpLimitKey) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[key] >= l.maxSockets {
		return nil, errUDPTooManySockets
	}
	l.active[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.active[key] <= 1 {
				delete(l.active, key)
				return
			}
			l.active[key]--
		})
	}, nil
}

// udpSocketKey identifies one relay socket: one grain/session talking to one
// destination. The host is canonical (canonicalIPHost) so equivalent spellings
// share a socket.
type udpSocketKey struct {
	grainID   types.GrainID
	sessionID string
	host      string
	port      uint16
}

// udpSocketSet holds the server's open relay sockets so shutdown can finish
// them (and write their audit rows) while the database is still open.
type udpSocketSet struct {
	mu    sync.Mutex
	socks map[udpSocketKey]*udpSocket
}

func newUDPSocketSet() *udpSocketSet {
	return &udpSocketSet{socks: make(map[udpSocketKey]*udpSocket)}
}

func (s *udpSocketSet) get(key udpSocketKey) *udpSocket {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.socks[key]
}

// add inserts sock unless another socket already claimed the key, in which
// case it returns that existing socket (the caller discards its new one).
func (s *udpSocketSet) add(sock *udpSocket) *udpSocket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.socks[sock.key]; ok {
		return existing
	}
	s.socks[sock.key] = sock
	return sock
}

func (s *udpSocketSet) remove(sock *udpSocket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.socks[sock.key]; ok && cur == sock {
		delete(s.socks, sock.key)
	}
}

func (s *udpSocketSet) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.socks)
}

// closeAll finishes every open socket with the shutdown reason, writing its
// audit row from the counters it reached. server.Release calls it while the
// database is still open.
func (s *udpSocketSet) closeAll() {
	s.mu.Lock()
	socks := make([]*udpSocket, 0, len(s.socks))
	for _, sock := range s.socks {
		socks = append(socks, sock)
	}
	s.mu.Unlock()
	for _, sock := range socks {
		sock.finish(errUDPServerStopped)
	}
}

// udpPortImpl serves `ip.UdpPort` for one approved remote host and port. It
// opens its relay socket lazily on the first send and reopens a fresh one
// after the previous one finished.
type udpPortImpl struct {
	net       ipNetworkImpl
	host      string
	port      uint16
	lifecycle *capLifecycle

	mu     sync.Mutex
	sock   *udpSocket
	closed bool
}

// getUDPPort is the body of IpRemoteHost.getUdpPort: it validates the host
// against the allowlist and the policy, rejects port 0, and hands out the UDP
// port capability, registered with M17-16's revocation registry.
func (h ipRemoteHostImpl) getUDPPort(ctx context.Context, p ip.IpRemoteHost_getUdpPort) error {
	port := p.Args().PortNum()
	if port == 0 {
		return exc.New(exc.Failed, "IpRemoteHost.getUdpPort", "port 0 is not a valid UDP port")
	}
	if !h.net.hosts.permits(h.host) {
		return ipNetworkError("IpRemoteHost.getUdpPort",
			fmt.Errorf("%w: %q (approved: %s)", errIPHostNotAllowed, h.host, h.net.hosts.describe()))
	}
	checkCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	if _, err := h.net.policy().resolve(checkCtx, h.host); err != nil {
		return ipNetworkError("IpRemoteHost.getUdpPort", err)
	}

	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	impl := &udpPortImpl{net: h.net, host: h.host, port: port}
	if h.net.server != nil {
		impl.lifecycle = h.net.server.trackCapability(capKeys{
			grainID:   h.net.grainID,
			accountID: h.net.accountID,
			sessionID: h.net.sessionID,
		}, "udp-port", impl.teardown)
	}
	return results.SetPort(ip.UdpPort_ServerToClient(impl))
}

// Send implements UdpPort.send: it applies the size, allowlist, policy and
// per-grain limits, sends one datagram through the relay socket and records
// the app's returnPort callback for replies. It never waits for a reply.
func (u *udpPortImpl) Send(ctx context.Context, p ip.UdpPort_send) error {
	const method = "UdpPort.send"
	if u.lifecycle.isRevoked() {
		return capabilityRevokedError(method)
	}
	srv := u.net.server
	if srv == nil {
		return exc.New(exc.Failed, method, "this capability has no server to send from")
	}
	u.mu.Lock()
	closed := u.closed
	u.mu.Unlock()
	if closed {
		return exc.New(exc.Failed, method, "the UDP port capability was released")
	}

	msg, err := p.Args().Msg()
	if err != nil {
		return exc.WrapError(method, err)
	}
	if !u.net.hosts.permits(u.host) {
		err := fmt.Errorf("%w: %q (approved: %s)", errIPHostNotAllowed, u.host, u.net.hosts.describe())
		srv.writeUDPFailure(u.net.grainID, u.net.accountID, u.host, u.port, netip.Addr{}, err)
		return ipNetworkError(method, err)
	}
	if len(msg) > udpMaxDatagramSize {
		srv.writeUDPFailure(u.net.grainID, u.net.accountID, u.host, u.port, netip.Addr{}, errUDPTooLarge)
		return ipNetworkError(method, errUDPTooLarge)
	}

	limitKey := udpLimitKey{grainID: u.net.grainID, sessionID: u.net.sessionID}
	if err := srv.udpLimits.admit(limitKey, len(msg)); err != nil {
		srv.writeUDPFailure(u.net.grainID, u.net.accountID, u.host, u.port, netip.Addr{}, err)
		return ipNetworkError(method, err)
	}

	sock, err := u.ensureSocket(ctx)
	if err != nil {
		srv.writeUDPFailure(u.net.grainID, u.net.accountID, u.host, u.port, netip.Addr{}, err)
		return ipNetworkError(method, err)
	}
	// R7/Pitfall: the policy runs on every datagram, not only at approval or
	// socket-open time.
	if err := srv.ipNet.CheckAddr(sock.resolved); err != nil {
		srv.writeUDPFailure(u.net.grainID, u.net.accountID, u.host, u.port, sock.resolved, err)
		return ipNetworkError(method, err)
	}

	if p.Args().HasReturnPort() {
		if rp := p.Args().ReturnPort(); rp.IsValid() {
			sock.setReturnPort(rp.AddRef())
		}
	}

	if err := sock.send(msg); err != nil {
		srv.writeUDPFailure(u.net.grainID, u.net.accountID, u.host, u.port, sock.resolved, err)
		return ipNetworkError(method, err)
	}
	return nil
}

// ensureSocket returns the capability's live relay socket, opening one on the
// first send (or after the previous one timed out or was closed). The server
// registry is keyed by grain/session/destination so two capabilities for the
// same destination share one socket.
func (u *udpPortImpl) ensureSocket(ctx context.Context) (*udpSocket, error) {
	srv := u.net.server
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return nil, errors.New("the UDP port capability was released")
	}
	if u.sock != nil {
		if !u.sock.isFinished() {
			return u.sock, nil
		}
		u.sock = nil
	}

	hostKey, err := canonicalIPHost(u.host)
	if err != nil {
		hostKey = u.host
	}
	key := udpSocketKey{
		grainID:   u.net.grainID,
		sessionID: u.net.sessionID,
		host:      hostKey,
		port:      u.port,
	}
	if existing := srv.udpSockets.get(key); existing != nil && !existing.isFinished() {
		u.sock = existing
		return existing, nil
	}
	if srv.udpDialer == nil {
		return nil, errors.New("this server cannot open network connections")
	}

	limitKey := udpLimitKey{grainID: u.net.grainID, sessionID: u.net.sessionID}
	release, err := srv.udpLimits.acquireSocket(limitKey)
	if err != nil {
		return nil, err
	}
	conn, peer, resolved, err := srv.udpDialer.OpenUDP(ctx, u.host, u.port)
	if err != nil {
		release()
		return nil, err
	}
	sock := newUDPSocket(srv, key, u.net.accountID, resolved, peer, conn, release)
	if existing := srv.udpSockets.add(sock); existing != sock {
		sock.discard()
		u.sock = existing
		return existing, nil
	}
	sock.start()
	u.sock = sock
	return sock, nil
}

// teardown closes the capability's socket exactly once. It is the lifecycle
// release handle and the body behind Shutdown.
func (u *udpPortImpl) teardown() {
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	u.closed = true
	sock := u.sock
	u.sock = nil
	u.mu.Unlock()
	if sock != nil {
		sock.finish(errUDPCapabilityGone)
	}
}

// revoke marks the capability revoked through the server registry (M17-16), or
// tears it down directly when no registry was wired.
func (u *udpPortImpl) revoke() {
	if u.lifecycle != nil {
		u.lifecycle.revoke()
		return
	}
	u.teardown()
}

// Shutdown runs when the app drops its last reference to the capability.
func (u *udpPortImpl) Shutdown() { u.revoke() }

// udpSocket is one relay socket: the local packet connection, the pinned
// destination, the counters, the bounded receive queue and the single-shot
// finish that writes the audit row. Reads and writes happen on the socket's
// own goroutines and never hold the server state lock.
type udpSocket struct {
	server    *server
	key       udpSocketKey
	grainID   types.GrainID
	accountID types.AccountID
	host      string
	port      uint16
	resolved  netip.Addr
	peer      netip.AddrPort

	conn net.PacketConn

	// up counts bytes the app sent to the destination, down bytes received
	// from it; packetsOut/packetsIn count the same; dropped counts datagrams
	// discarded because the source was unexpected or the queue was full.
	up         atomic.Int64
	down       atomic.Int64
	packetsOut atomic.Int64
	packetsIn  atomic.Int64
	dropped    atomic.Int64

	started     time.Time
	idleTimeout time.Duration
	queue       chan []byte
	done        chan struct{}

	once        sync.Once
	releaseSlot func()

	mu         sync.Mutex
	returnPort ip.UdpPort
	idleTimer  *time.Timer
	lastErr    error
	closed     bool
}

func newUDPSocket(
	srv *server,
	key udpSocketKey,
	accountID types.AccountID,
	resolved netip.Addr,
	peer netip.AddrPort,
	conn net.PacketConn,
	releaseSlot func(),
) *udpSocket {
	idle := udpDefaultIdleTimeout
	if srv != nil && srv.udpIdleTimeout > 0 {
		idle = srv.udpIdleTimeout
	}
	return &udpSocket{
		server:      srv,
		key:         key,
		grainID:     key.grainID,
		accountID:   accountID,
		host:        key.host,
		port:        key.port,
		resolved:    resolved,
		peer:        netip.AddrPortFrom(peer.Addr().Unmap().WithZone(""), peer.Port()),
		conn:        conn,
		started:     time.Now(),
		idleTimeout: idle,
		queue:       make(chan []byte, udpRecvQueueLen),
		done:        make(chan struct{}),
		releaseSlot: releaseSlot,
	}
}

// start launches the read and delivery goroutines and arms the idle timer.
func (s *udpSocket) start() {
	s.touch()
	go s.readLoop()
	go s.deliverLoop()
}

func (s *udpSocket) isFinished() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// touch resets the idle timer. The timer closes the socket and writes its audit
// row with the idle-timeout reason.
func (s *udpSocket) touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.idleTimer == nil {
		s.idleTimer = time.AfterFunc(s.idleTimeout, func() {
			s.finish(errUDPIdleTimeout)
		})
		return
	}
	s.idleTimer.Reset(s.idleTimeout)
}

// readLoop reads datagrams from the socket, keeps only those from the pinned
// destination, and queues them for delivery to the app's returnPort.
func (s *udpSocket) readLoop() {
	buf := make([]byte, udpMaxDatagramSize+1)
	for {
		n, from, err := s.conn.ReadFrom(buf)
		if err != nil {
			if s.isFinished() || errors.Is(err, net.ErrClosed) {
				return
			}
			s.finish(err)
			return
		}
		s.touch()
		if !udpSourceMatches(from, s.peer) {
			s.dropped.Add(1)
			continue
		}
		if n < 0 || n > udpMaxDatagramSize {
			s.dropped.Add(1)
			continue
		}
		s.down.Add(int64(n))
		s.packetsIn.Add(1)
		data := append([]byte(nil), buf[:n]...)
		select {
		case s.queue <- data:
		case <-s.done:
			return
		default:
			// Queue bound reached: drop the datagram rather than blocking the
			// reader (which would let one slow app stall the socket).
			s.dropped.Add(1)
		}
	}
}

// deliverLoop hands queued replies to the app's current returnPort callback.
func (s *udpSocket) deliverLoop() {
	for {
		select {
		case <-s.done:
			return
		case data := <-s.queue:
			s.deliver(data)
		}
	}
}

// deliver invokes returnPort.send(message) with a bounded deadline. A missing
// or failing callback drops the reply; delivery is best effort like UDP.
func (s *udpSocket) deliver(data []byte) {
	s.mu.Lock()
	rp := s.returnPort
	if rp.IsValid() {
		rp = rp.AddRef()
	}
	s.mu.Unlock()
	if !rp.IsValid() {
		return
	}
	defer rp.Release()

	ctx, cancel := context.WithTimeout(context.Background(), udpDeliveryTimeout)
	defer cancel()
	fut, rel := rp.Send(ctx, func(p ip.UdpPort_send_Params) error {
		return p.SetMsg(data)
	})
	_, err := fut.Struct()
	rel()
	if err != nil && s.server != nil && s.server.log != nil {
		s.server.log.Debug("ip network: udp reply delivery failed",
			"grain", string(s.grainID), "error", err)
	}
}

// setReturnPort records the callback for later replies, releasing the one it
// replaces. The caller must own a reference (AddRef) on rp.
func (s *udpSocket) setReturnPort(rp ip.UdpPort) {
	if !rp.IsValid() {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		rp.Release()
		return
	}
	old := s.returnPort
	s.returnPort = rp
	s.mu.Unlock()
	if old.IsValid() {
		old.Release()
	}
}

// send writes one datagram to the pinned destination and updates the
// counters. The caller re-checks the policy before calling this.
func (s *udpSocket) send(data []byte) error {
	n, err := s.conn.WriteTo(data, net.UDPAddrFromAddrPort(s.peer))
	if n > 0 {
		s.up.Add(int64(n))
		s.packetsOut.Add(1)
	}
	if err != nil {
		s.mu.Lock()
		s.lastErr = err
		s.mu.Unlock()
		return err
	}
	s.touch()
	return nil
}

// discard tears down a socket that never became the registry's entry (a racing
// open won the key); no audit row is written because nothing was sent.
func (s *udpSocket) discard() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.mu.Unlock()
	close(s.done)
	_ = s.conn.Close()
	if s.releaseSlot != nil {
		s.releaseSlot()
	}
}

// finish ends the socket exactly once: it stops the idle timer, closes the
// socket and queue, releases the app's returnPort reference and concurrency
// slot, and writes the audit row with the final counters. reason is nil for an
// orderly end and carries the failure otherwise.
func (s *udpSocket) finish(reason error) {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		if s.idleTimer != nil {
			s.idleTimer.Stop()
		}
		rp := s.returnPort
		s.returnPort = ip.UdpPort{}
		lastErr := s.lastErr
		s.mu.Unlock()

		close(s.done)
		if rp.IsValid() {
			rp.Release()
		}
		_ = s.conn.Close()
		if s.releaseSlot != nil {
			s.releaseSlot()
		}
		if reason == nil && lastErr != nil {
			reason = lastErr
		}
		if s.server != nil {
			// Write the audit row before removing the socket from the open
			// set: server.Release calls closeAll and then closes the database,
			// and closeAll only waits on sockets it can still see.
			s.server.writeUDPSocket(s, reason)
			s.server.udpSockets.remove(s)
		}
	})
}

// udpSourceMatches reports whether from is the pinned destination address and
// port. Everything else is dropped (reflection/amplification guard).
func udpSourceMatches(from net.Addr, peer netip.AddrPort) bool {
	a, ok := from.(*net.UDPAddr)
	if !ok || a == nil {
		return false
	}
	ip, ok := netip.AddrFromSlice(a.IP)
	if !ok {
		return false
	}
	addr := ip.Unmap().WithZone("")
	return addr == peer.Addr() && a.Port == int(peer.Port())
}

// writeUDPSocket writes the audit row for a finished socket: host, port,
// resolved address, byte and packet counts, dropped datagrams and duration
// (R3), plus the reason when it did not end cleanly. Payloads never appear.
func (s *server) writeUDPSocket(sock *udpSocket, reason error) {
	if s == nil {
		return
	}
	detail := fmt.Sprintf("proto=udp host=%s port=%d resolved=%s up=%d down=%d packets_out=%d packets_in=%d dropped=%d duration=%s",
		auditHost(sock.host), sock.port, sock.resolved,
		sock.up.Load(), sock.down.Load(),
		sock.packetsOut.Load(), sock.packetsIn.Load(), sock.dropped.Load(),
		time.Since(sock.started).Round(time.Millisecond))
	if reason != nil {
		detail += " error=" + auditError(reason)
	}
	s.writeUDPAudit(sock.grainID, sock.accountID, detail)
}

// writeUDPFailure writes the audit row for a send that never reached the
// socket (limit, policy, size or dial refusal), mirroring writeIPFailure.
func (s *server) writeUDPFailure(grainID types.GrainID, accountID types.AccountID, host string, port uint16, resolved netip.Addr, reason error) {
	if s == nil {
		return
	}
	detail := fmt.Sprintf("proto=udp host=%s port=%d", auditHost(host), port)
	if resolved.IsValid() {
		detail += " resolved=" + resolved.String()
	}
	detail += " error=" + auditError(reason)
	s.writeUDPAudit(grainID, accountID, detail)
}

// writeUDPAudit appends one network.udp row. It opens its own transaction, so
// it runs on a socket goroutine or the RPC goroutine without holding another
// transaction.
func (s *server) writeUDPAudit(grainID types.GrainID, accountID types.AccountID, detail string) {
	if s == nil {
		return
	}
	s.writeNetworkAudit(auditActionNetworkUDP, grainID, accountID, detail)
}
