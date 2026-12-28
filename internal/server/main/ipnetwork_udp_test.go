package servermain

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/ip"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// fakeUDPDialer stands in for policyUDPDialer. It hands the server a real
// local UDP socket bound to loopback while reporting a public resolved
// address, so the policy check passes and the test's loopback "server" plays
// the approved destination. Production resolves and checks through
// policyUDPDialer, which refuses loopback outright.
type fakeUDPDialer struct {
	mu       sync.Mutex
	calls    int
	openFn   func() (net.PacketConn, error)
	peer     netip.AddrPort
	resolved netip.Addr
	err      error
}

func (d *fakeUDPDialer) OpenUDP(ctx context.Context, host string, port uint16) (net.PacketConn, netip.AddrPort, netip.Addr, error) {
	d.mu.Lock()
	d.calls++
	openFn, peer, resolved, err := d.openFn, d.peer, d.resolved, d.err
	d.mu.Unlock()
	if err != nil {
		return nil, netip.AddrPort{}, netip.Addr{}, err
	}
	conn, err := openFn()
	if err != nil {
		return nil, netip.AddrPort{}, netip.Addr{}, err
	}
	return conn, peer, resolved, nil
}

func (d *fakeUDPDialer) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

// observingPacketConn records Close so a test can assert the relay socket was
// really closed.
type observingPacketConn struct {
	net.PacketConn
	once   sync.Once
	closed chan struct{}
}

func newObservingPacketConn(c net.PacketConn) *observingPacketConn {
	return &observingPacketConn{PacketConn: c, closed: make(chan struct{})}
}

func (c *observingPacketConn) Close() error {
	err := c.PacketConn.Close()
	c.once.Do(func() { close(c.closed) })
	return err
}

func (c *observingPacketConn) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-c.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the UDP relay socket was never closed")
	}
}

// udpTestEnv wires a server whose policy answers example.com with a public
// address, a fake UDP dialer handing out real loopback sockets, and a local
// UDP socket acting as the approved remote destination.
type udpTestEnv struct {
	srv        *server
	db         database.DB
	dialer     *fakeUDPDialer
	remote     *net.UDPConn
	remoteAddr netip.AddrPort
	resolved   netip.Addr
}

func newUDPTestEnv(t *testing.T, db database.DB) *udpTestEnv {
	t.Helper()
	srv, _ := ipTestServer(t, db, map[string][]string{
		"example.com": {"93.184.216.34"},
	})
	remote, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })

	remoteAddr := netip.AddrPortFrom(
		netip.AddrFrom4([4]byte{127, 0, 0, 1}),
		uint16(remote.LocalAddr().(*net.UDPAddr).Port),
	)
	dialer := &fakeUDPDialer{
		peer:     remoteAddr,
		resolved: netip.MustParseAddr("93.184.216.34"),
		openFn: func() (net.PacketConn, error) {
			return net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		},
	}
	srv.udpDialer = dialer
	return &udpTestEnv{
		srv:        srv,
		db:         db,
		dialer:     dialer,
		remote:     remote,
		remoteAddr: remoteAddr,
		resolved:   dialer.resolved,
	}
}

// testUDPNetwork returns the IpNetwork client for one grant with explicit
// grain/account/session identity.
func testUDPNetwork(
	t *testing.T,
	srv *server,
	grainID types.GrainID,
	accountID types.AccountID,
	sessionID string,
	hosts ...string,
) ip.IpNetwork {
	t.Helper()
	impl := ipNetworkImpl{
		server:    srv,
		grainID:   grainID,
		accountID: accountID,
		sessionID: sessionID,
		hosts:     testAllowlist(t, hosts...),
	}
	client := ip.IpNetwork_ServerToClient(impl)
	t.Cleanup(client.Release)
	return client
}

// udpPortCap asks host for its UDP port capability.
func udpPortCap(t *testing.T, hostClient ip.IpRemoteHost, port uint16) (ip.UdpPort, error) {
	t.Helper()
	fut, rel := hostClient.GetUdpPort(context.Background(), func(p ip.IpRemoteHost_getUdpPort_Params) error {
		p.SetPortNum(port)
		return nil
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return ip.UdpPort{}, err
	}
	return res.Port().AddRef(), nil
}

// sendUDP drives UdpPort.send. ret may be an invalid capability (no reply
// callback).
func sendUDP(ctx context.Context, port ip.UdpPort, msg []byte, ret ip.UdpPort) error {
	fut, rel := port.Send(ctx, func(p ip.UdpPort_send_Params) error {
		if err := p.SetMsg(msg); err != nil {
			return err
		}
		if ret.IsValid() {
			return p.SetReturnPort(ret)
		}
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

// udpReturnCollector is the app-side returnPort callback: it records every
// datagram the platform delivers.
type udpReturnCollector struct {
	mu   sync.Mutex
	msgs [][]byte
	ch   chan []byte
}

func newUDPReturnCollector() *udpReturnCollector {
	return &udpReturnCollector{ch: make(chan []byte, 32)}
}

func (c *udpReturnCollector) Send(ctx context.Context, p ip.UdpPort_send) error {
	data, err := p.Args().Msg()
	if err != nil {
		return err
	}
	cp := append([]byte(nil), data...)
	c.mu.Lock()
	c.msgs = append(c.msgs, cp)
	c.mu.Unlock()
	select {
	case c.ch <- cp:
	default:
	}
	return nil
}

func (c *udpReturnCollector) wait(t *testing.T) []byte {
	t.Helper()
	select {
	case m := <-c.ch:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no UDP reply was delivered to the app's returnPort")
		return nil
	}
}

func (c *udpReturnCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.msgs)
}

// readRemoteDatagram reads one datagram the relay sent, returning the payload
// and the relay's local address (the sender the destination would reply to).
func readRemoteDatagram(t *testing.T, conn *net.UDPConn) ([]byte, *net.UDPAddr) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	buf := make([]byte, udpMaxDatagramSize+1)
	n, from, err := conn.ReadFromUDP(buf)
	require.NoError(t, err)
	return append([]byte(nil), buf[:n]...), from
}

// waitForUDPDropped waits until the server's sockets have dropped want
// datagrams (unexpected source or full queue).
func (e *udpTestEnv) waitForUDPDropped(t *testing.T, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.srv.udpSockets.mu.Lock()
		var got int64
		for _, sock := range e.srv.udpSockets.socks {
			got += sock.dropped.Load()
		}
		e.srv.udpSockets.mu.Unlock()
		if got >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("dropped datagram counter stayed at %d, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitAuditDetail waits for an audit row with action whose detail contains
// substr (newest first). It is like waitAudit but does not mistake an older
// row of the same action for the new one.
func waitAuditDetail(t *testing.T, db database.DB, action, substr string) database.AuditEntry {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tx, err := db.Begin()
		require.NoError(t, err)
		entries, err := tx.ListAudit(50)
		tx.Rollback()
		require.NoError(t, err)
		for _, entry := range entries {
			if entry.Action == action && strings.Contains(entry.Detail, substr) {
				return entry
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s audit row containing %q appeared", action, substr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestUDPPortPolicyRejectsLoopbackAndPrivate proves R1's policy check on
// getUdpPort: a granted host list naming a denied address still refuses it,
// a denied destination never opens a socket, and ALLOW_PRIVATE_NETWORK is the
// only way a private address becomes reachable.
func TestUDPPortPolicyRejectsLoopbackAndPrivate(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")
	env := newUDPTestEnv(t, db)

	// Build the allowlist directly: the approval path (`getRemoteHostByName`,
	// `beginNetworkCapabilityRequest`) refuses these hosts earlier, so this is
	// what proves getUdpPort runs the policy itself.
	impl := ipNetworkImpl{
		server:    env.srv,
		grainID:   "grain123",
		accountID: "id_alice",
		sessionID: "sid-alice",
		hosts:     testAllowlist(t, "127.0.0.1", "10.0.0.1", "0.0.0.0", "224.0.0.1", "::1", "example.com"),
	}
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "0.0.0.0", "224.0.0.1", "::1"} {
		hostClient := ip.IpRemoteHost_ServerToClient(ipRemoteHostImpl{net: impl, host: host})
		_, err := udpPortCap(t, hostClient, 53)
		hostClient.Release()
		require.Error(t, err, host)
		assert.Equal(t, exc.Failed, exc.TypeOf(err), host)
		assert.Contains(t, err.Error(), "network policy", host)
	}
	assert.Equal(t, 0, env.dialer.callCount(), "a denied destination must never open a relay socket")

	hostClient := ip.IpRemoteHost_ServerToClient(ipRemoteHostImpl{net: impl, host: "example.com"})
	defer hostClient.Release()
	_, err := udpPortCap(t, hostClient, 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "port 0")

	// The server's own address is always refused, even when approved.
	env.srv.ipNet.selfAddrs = []netip.Addr{netip.MustParseAddr("93.184.216.34")}
	_, err = udpPortCap(t, hostClient, 53)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "this server's own address")

	// With ALLOW_PRIVATE_NETWORK on, a private destination passes the policy.
	env.srv.ipNet = testPolicy(
		fakeSource{"ALLOW_PRIVATE_NETWORK": "true"},
		&fakeResolver{answers: map[string][]string{"example.com": {"93.184.216.34"}}},
	)
	priv := ipRemoteHostImpl{
		net: ipNetworkImpl{
			server:    env.srv,
			grainID:   "grain123",
			accountID: "id_alice",
			sessionID: "sid-alice",
			hosts:     testAllowlist(t, "10.0.0.1"),
		},
		host: "10.0.0.1",
	}
	privClient := ip.IpRemoteHost_ServerToClient(priv)
	defer privClient.Release()
	port, err := udpPortCap(t, privClient, 53)
	require.NoError(t, err)
	port.Release()
}

// TestUDPPortRelaysOnlyApprovedDestination proves R2's relay and filtering:
// the app's datagram reaches the approved destination, its reply arrives on
// the app's returnPort callback, a datagram from an unexpected source is
// dropped, and repeated sends reuse one relay socket (one source port).
func TestUDPPortRelaysOnlyApprovedDestination(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")
	env := newUDPTestEnv(t, db)

	netClient := testUDPNetwork(t, env.srv, "grain123", "id_alice", "sid-alice", "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := udpPortCap(t, hostClient, 5353)
	require.NoError(t, err)
	defer portClient.Release()

	ret := newUDPReturnCollector()
	retClient := ip.UdpPort_ServerToClient(ret)
	defer retClient.Release()

	require.NoError(t, sendUDP(context.Background(), portClient, []byte("hello"), retClient))
	got, relayAddr := readRemoteDatagram(t, env.remote)
	assert.Equal(t, "hello", string(got))

	// A different local socket sends to the relay's ephemeral port: the
	// platform must drop it and never deliver it to the app.
	attacker, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	require.NoError(t, err)
	defer attacker.Close()
	_, err = attacker.WriteToUDP([]byte("evil"), relayAddr)
	require.NoError(t, err)
	env.waitForUDPDropped(t, 1)

	// The approved destination replies; that one is delivered.
	_, err = env.remote.WriteToUDP([]byte("world"), relayAddr)
	require.NoError(t, err)
	assert.Equal(t, "world", string(ret.wait(t)))
	assert.Equal(t, 1, ret.count(), "only the approved destination's reply may be delivered")

	// Repeated sends reuse the same relay socket, so the source port stays
	// stable (NAT-like, as the schema describes).
	require.NoError(t, sendUDP(context.Background(), portClient, []byte("again"), retClient))
	got, relayAddr2 := readRemoteDatagram(t, env.remote)
	assert.Equal(t, "again", string(got))
	assert.Equal(t, relayAddr.String(), relayAddr2.String(),
		"repeated sends to one destination must reuse the relay socket")

	// A host the user did not approve cannot even get a UDP port capability.
	_, err = remoteHost(t, netClient, "other.example")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "approved")
}

// TestUDPPortLimitsBytesPacketsAndConcurrency proves R2's limits: the packet
// rate, the byte rate and the open-socket cap refuse with the documented
// errors, the minute window prunes, and releasing a capability frees a slot.
func TestUDPPortLimitsBytesPacketsAndConcurrency(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")
	env := newUDPTestEnv(t, db)
	netClient := testUDPNetwork(t, env.srv, "grain123", "id_alice", "sid-alice", "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()

	now := time.Unix(1_700_000_000, 0)
	// Packet rate: two packets a minute, then the window rolls over.
	lim := newUDPLimits()
	lim.maxPackets = 2
	lim.maxBytes = 1 << 20
	lim.now = func() time.Time { return now }
	env.srv.udpLimits = lim

	portClient, err := udpPortCap(t, hostClient, 5001)
	require.NoError(t, err)
	require.NoError(t, sendUDP(context.Background(), portClient, []byte("a"), ip.UdpPort{}))
	require.NoError(t, sendUDP(context.Background(), portClient, []byte("b"), ip.UdpPort{}))
	err = sendUDP(context.Background(), portClient, []byte("c"), ip.UdpPort{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rate limit")
	now = now.Add(2 * time.Minute)
	require.NoError(t, sendUDP(context.Background(), portClient, []byte("d"), ip.UdpPort{}))
	portClient.Release()

	// Byte rate: one 6-byte datagram fits a 10-byte minute; the next does not.
	limBytes := newUDPLimits()
	limBytes.maxPackets = 100
	limBytes.maxBytes = 10
	limBytes.now = func() time.Time { return now }
	env.srv.udpLimits = limBytes
	portClient, err = udpPortCap(t, hostClient, 5002)
	require.NoError(t, err)
	require.NoError(t, sendUDP(context.Background(), portClient, []byte("123456"), ip.UdpPort{}))
	err = sendUDP(context.Background(), portClient, []byte("123456"), ip.UdpPort{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "byte limit")
	portClient.Release()

	// Concurrency: two open sockets per grain/session, the third refused
	// until one capability is released and its socket is closed.
	limSockets := newUDPLimits()
	limSockets.maxPackets = 100
	limSockets.maxBytes = 1 << 20
	limSockets.maxSockets = 2
	limSockets.now = func() time.Time { return now }
	env.srv.udpLimits = limSockets
	first, err := udpPortCap(t, hostClient, 5003)
	require.NoError(t, err)
	second, err := udpPortCap(t, hostClient, 5004)
	require.NoError(t, err)
	third, err := udpPortCap(t, hostClient, 5005)
	require.NoError(t, err)
	defer third.Release()
	require.NoError(t, sendUDP(context.Background(), first, []byte("1"), ip.UdpPort{}))
	require.NoError(t, sendUDP(context.Background(), second, []byte("2"), ip.UdpPort{}))
	err = sendUDP(context.Background(), third, []byte("3"), ip.UdpPort{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "too many open UDP sockets")

	first.Release()
	require.Eventually(t, func() bool {
		return sendUDP(context.Background(), third, []byte("3"), ip.UdpPort{}) == nil
	}, 5*time.Second, 10*time.Millisecond, "releasing a capability must free the concurrency slot")
	second.Release()
}

// TestUDPPortAuditRecordsNoPayload proves R3: one network.udp row per socket
// lifetime with host, port, resolved address and byte/packet counts, and the
// datagram payloads never appear in it.
func TestUDPPortAuditRecordsNoPayload(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")
	env := newUDPTestEnv(t, db)
	netClient := testUDPNetwork(t, env.srv, "grain123", "id_alice", "sid-alice", "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := udpPortCap(t, hostClient, 7001)
	require.NoError(t, err)

	ret := newUDPReturnCollector()
	retClient := ip.UdpPort_ServerToClient(ret)
	defer retClient.Release()

	payload := []byte("SECRET-PAYLOAD-abc123")
	reply := []byte("REPLY-SECRET-xyz789")
	require.NoError(t, sendUDP(context.Background(), portClient, payload, retClient))
	got, relayAddr := readRemoteDatagram(t, env.remote)
	require.Equal(t, string(payload), string(got))
	_, err = env.remote.WriteToUDP(reply, relayAddr)
	require.NoError(t, err)
	require.Equal(t, string(reply), string(ret.wait(t)))

	// Releasing the capability closes the socket and writes the row.
	portClient.Release()
	entry := waitAudit(t, db, auditActionNetworkUDP)
	assert.Equal(t, "grain123", entry.Target)
	assert.Equal(t, types.AccountID("id_alice"), entry.Actor)
	assert.Contains(t, entry.Detail, "proto=udp")
	assert.Contains(t, entry.Detail, "host=example.com")
	assert.Contains(t, entry.Detail, "port=7001")
	assert.Contains(t, entry.Detail, "resolved=93.184.216.34")
	assert.Contains(t, entry.Detail, fmt.Sprintf("up=%d", len(payload)))
	assert.Contains(t, entry.Detail, fmt.Sprintf("down=%d", len(reply)))
	assert.Contains(t, entry.Detail, "packets_out=1")
	assert.Contains(t, entry.Detail, "packets_in=1")
	assert.NotContains(t, entry.Detail, string(payload), "the audit row must not contain the datagram payload")
	assert.NotContains(t, entry.Detail, string(reply), "the audit row must not contain the reply payload")
}

// TestUDPPortReleaseClosesSocketAndTimesOut proves R4's cleanup: releasing the
// capability and letting the idle timer fire both close the relay socket and
// write an audit row with the reason.
func TestUDPPortReleaseClosesSocketAndTimesOut(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")
	env := newUDPTestEnv(t, db)

	var mu sync.Mutex
	var conns []*observingPacketConn
	env.dialer.openFn = func() (net.PacketConn, error) {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			return nil, err
		}
		oc := newObservingPacketConn(c)
		mu.Lock()
		conns = append(conns, oc)
		mu.Unlock()
		return oc, nil
	}
	lastConn := func() *observingPacketConn {
		mu.Lock()
		defer mu.Unlock()
		return conns[len(conns)-1]
	}

	netClient := testUDPNetwork(t, env.srv, "grain123", "id_alice", "sid-alice", "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()

	portClient, err := udpPortCap(t, hostClient, 8001)
	require.NoError(t, err)
	require.NoError(t, sendUDP(context.Background(), portClient, []byte("x"), ip.UdpPort{}))
	readRemoteDatagram(t, env.remote)
	released := lastConn()
	portClient.Release()
	released.waitClosed(t)
	entry := waitAuditDetail(t, db, auditActionNetworkUDP, "error=the app dropped the UDP port capability")

	// Idle timeout: a short server timeout closes the socket without the app
	// doing anything and records the reason.
	env.srv.udpIdleTimeout = 100 * time.Millisecond
	portClient2, err := udpPortCap(t, hostClient, 8002)
	require.NoError(t, err)
	defer portClient2.Release()
	require.NoError(t, sendUDP(context.Background(), portClient2, []byte("y"), ip.UdpPort{}))
	readRemoteDatagram(t, env.remote)
	timedOut := lastConn()
	require.NotSame(t, released, timedOut)
	timedOut.waitClosed(t)
	idleEntry := waitAuditDetail(t, db, auditActionNetworkUDP, "error=UDP socket idle timeout")
	assert.NotEqual(t, entry.ID, idleEntry.ID)
	assert.Contains(t, idleEntry.Detail, "port=8002")

	// After the timeout the capability still works: the next send opens a
	// fresh socket.
	require.NoError(t, sendUDP(context.Background(), portClient2, []byte("z"), ip.UdpPort{}))
	got, _ := readRemoteDatagram(t, env.remote)
	assert.Equal(t, "z", string(got))
	assert.Equal(t, 3, env.dialer.callCount(), "a timed-out capability must reopen a socket on its next send")
}

// TestUDPPortRevokedGrantDeniedOnNextSend proves R4's M17-16 integration:
// removing the named grant revokes the UdpPort capability on the already-open
// connection, closes its socket and refuses the next send.
func TestUDPPortRevokedGrantDeniedOnNextSend(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, []bool{true, false})
	tx, err := db.Begin()
	require.NoError(t, err)
	aliceCred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	env := newUDPTestEnv(t, db)
	// Bob's capability comes from the named grant, keyed by his session.
	impl := ipNetworkImpl{
		server:    env.srv,
		grainID:   "grain123",
		accountID: "id_bob",
		sessionID: "sid-bob",
		hosts:     testAllowlist(t, "example.com"),
	}
	hostClient := ip.IpRemoteHost_ServerToClient(ipRemoteHostImpl{net: impl, host: "example.com"})
	defer hostClient.Release()
	portClient, err := udpPortCap(t, hostClient, 53)
	require.NoError(t, err)
	defer portClient.Release()

	require.NoError(t, sendUDP(context.Background(), portClient, []byte("before"), ip.UdpPort{}))
	readRemoteDatagram(t, env.remote)

	ctrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: aliceCred},
		DB:      db,
		Server:  env.srv,
	})
	defer ctrl.Release()
	fut, rel := ctrl.RemoveGrant(context.Background(), func(p external.UiView_Controller_removeGrant_Params) error {
		return p.SetGrantee("id_bob")
	})
	_, err = fut.Struct()
	rel()
	require.NoError(t, err)

	err = sendUDP(context.Background(), portClient, []byte("after"), ip.UdpPort{})
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "revoked")
	waitAuditDetail(t, db, auditActionNetworkUDP, "error=the app dropped the UDP port capability")
}
