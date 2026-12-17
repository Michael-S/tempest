package servermain

import (
	"bytes"
	"context"
	"errors"
	"io"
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
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// fakeIPDialer stands in for policyDialer. It records what the capability asked
// for and returns a canned connection, address or error, so no test opens a real
// socket.
type fakeIPDialer struct {
	mu    sync.Mutex
	calls int
	hosts []string
	ports []uint16

	conn net.Conn
	addr netip.Addr
	err  error
}

func (d *fakeIPDialer) DialContext(ctx context.Context, host string, port uint16) (net.Conn, netip.Addr, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	d.hosts = append(d.hosts, host)
	d.ports = append(d.ports, port)
	if d.err != nil {
		return nil, netip.Addr{}, d.err
	}
	return d.conn, d.addr, nil
}

func (d *fakeIPDialer) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

// recordStream is a util.ByteStream server standing in for the app's downstream
// sink: it records the bytes pushed to it and signals done.
type recordStream struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	done    chan struct{}
	doneErr error
}

func newRecordStream() *recordStream {
	return &recordStream{done: make(chan struct{})}
}

func (r *recordStream) Write(ctx context.Context, p util.ByteStream_write) error {
	data, err := p.Args().Data()
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf.Write(data)
	return nil
}

func (r *recordStream) Done(context.Context, util.ByteStream_done) error {
	r.markDone(nil)
	return nil
}

func (r *recordStream) ExpectSize(context.Context, util.ByteStream_expectSize) error {
	return nil
}

func (r *recordStream) markDone(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.done:
	default:
		r.doneErr = err
		close(r.done)
	}
}

func (r *recordStream) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.buf.Bytes()...)
}

func (r *recordStream) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the app's downstream stream never saw done")
	}
}

// ipTestServer builds a server whose network policy answers names from answers
// (no DNS) and whose dialer is a fake.
func ipTestServer(t *testing.T, db database.DB, answers map[string][]string) (*server, *fakeIPDialer) {
	t.Helper()
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.ipNet = testPolicy(fakeSource{}, &fakeResolver{answers: answers})
	dialer := &fakeIPDialer{addr: netip.MustParseAddr("93.184.216.34")}
	srv.ipDialer = dialer
	return srv, dialer
}

// ipTestDB opens an on-disk test database. The audit row is written from the
// connection's own goroutine, and ":memory:" gives each pooled connection its
// own database, so these tests need a file.
func ipTestDB(t *testing.T) database.DB {
	t.Helper()
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedGrainWithCredential creates a user account with a login credential, owns
// grain123, and commits, so the server's own transactions see it.
func seedGrainWithCredential(t *testing.T, db database.DB, account types.AccountID, cred types.Credential) {
	t.Helper()
	addTestAccountWithRole(t, db, account, types.RoleUser, cred)
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestGrain(t, tx, "grain123", account)
	require.NoError(t, tx.Commit())
}

// testAllowlist builds an allowlist through the real constructor, so the tests
// exercise the canonicalisation the grant path uses.
func testAllowlist(t *testing.T, hosts ...string) ipHostAllowlist {
	t.Helper()
	list, err := newIPHostAllowlist(hosts)
	require.NoError(t, err)
	return list
}

// testNetwork returns the IpNetwork client for one grant.
func testNetwork(t *testing.T, srv *server, hosts ...string) ip.IpNetwork {
	t.Helper()
	impl := ipNetworkImpl{
		server:    srv,
		grainID:   "grain123",
		accountID: "id_alice",
		hosts:     testAllowlist(t, hosts...),
	}
	client := ip.IpNetwork_ServerToClient(impl)
	t.Cleanup(client.Release)
	return client
}

// remoteHost asks net for host's remote-host capability and returns it.
func remoteHost(t *testing.T, netClient ip.IpNetwork, host string) (ip.IpRemoteHost, error) {
	t.Helper()
	fut, rel := netClient.GetRemoteHostByName(context.Background(), func(p ip.IpNetwork_getRemoteHostByName_Params) error {
		return p.SetAddress(host)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return ip.IpRemoteHost{}, err
	}
	return res.Host().AddRef(), nil
}

// tcpPort asks host for its TCP port capability.
func tcpPort(t *testing.T, hostClient ip.IpRemoteHost, port uint16) (ip.TcpPort, error) {
	t.Helper()
	fut, rel := hostClient.GetTcpPort(context.Background(), func(p ip.IpRemoteHost_getTcpPort_Params) error {
		p.SetPortNum(port)
		return nil
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return ip.TcpPort{}, err
	}
	return res.Port().AddRef(), nil
}

// connectPort calls TcpPort.connect with downstream and returns the upstream
// stream the app writes to.
func connectPort(ctx context.Context, portClient ip.TcpPort, downstream util.ByteStream) (util.ByteStream, error) {
	fut, rel := portClient.Connect(ctx, func(p ip.TcpPort_connect_Params) error {
		return p.SetDownstream(downstream)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return util.ByteStream{}, err
	}
	return res.Upstream().AddRef(), nil
}

// waitAudit waits for a row with the given action. The close path writes it
// from the connection's own goroutine, so a test cannot read it synchronously.
func waitAudit(t *testing.T, db database.DB, action string) database.AuditEntry {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tx, err := db.Begin()
		require.NoError(t, err)
		entries, err := tx.ListAudit(50)
		tx.Rollback()
		require.NoError(t, err)
		for _, entry := range entries {
			if entry.Action == action {
				return entry
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s audit row appeared", action)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGetRemoteHostRejectsDeniedHost(t *testing.T) {
	t.Parallel()
	// The allowlist is built directly here: the grant path refuses
	// 127.0.0.1 outright (see TestBeginNetworkCapabilityRequestRefusesDeniedHost).
	// Constructing it this way is what proves R7's per-call check -- an approved
	// entry does not get a pass on the policy.
	srv, _ := ipTestServer(t, ipTestDB(t), map[string][]string{
		"blocked.example": {"127.0.0.1"},
	})
	netClient := testNetwork(t, srv, "example.com", "127.0.0.1", "blocked.example")

	for _, host := range []string{"127.0.0.1", "blocked.example"} {
		_, err := remoteHost(t, netClient, host)
		require.Error(t, err, "getRemoteHostByName(%q) must be refused", host)
		assert.Equal(t, exc.Failed, exc.TypeOf(err), "getRemoteHostByName(%q): %v", host, err)
		assert.Contains(t, err.Error(), "network policy", "getRemoteHostByName(%q)", host)
	}

	// getRemoteHost (the address form) goes through the same policy.
	_, err := remoteHostLiteral(t, netClient, netip.MustParseAddr("127.0.0.1"))
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))

	// A host the user did not approve is refused before the policy runs.
	_, err = remoteHost(t, netClient, "other.example")
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "approved")
}

// remoteHostLiteral calls IpNetwork.getRemoteHost with an address.
func remoteHostLiteral(t *testing.T, netClient ip.IpNetwork, addr netip.Addr) (ip.IpRemoteHost, error) {
	t.Helper()
	fut, rel := netClient.GetRemoteHost(context.Background(), func(p ip.IpNetwork_getRemoteHost_Params) error {
		a, err := p.NewAddress()
		if err != nil {
			return err
		}
		setIPAddress(a, addr)
		return nil
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return ip.IpRemoteHost{}, err
	}
	return res.Host().AddRef(), nil
}

// setIPAddress fills an IpAddress from a netip address, following the schema's
// big-endian split.
func setIPAddress(dst ip.IpAddress, addr netip.Addr) {
	addr = addr.Unmap()
	if addr.Is4() {
		addr = netip.AddrFrom16(addr.As16())
	}
	raw := addr.As16()
	dst.SetUpper64(bytesToUint64(raw[0:8]))
	dst.SetLower64(bytesToUint64(raw[8:16]))
}

func bytesToUint64(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

func TestInvalidPortRejected(t *testing.T) {
	t.Parallel()
	srv, _ := ipTestServer(t, ipTestDB(t), map[string][]string{"example.com": {"93.184.216.34"}})
	netClient := testNetwork(t, srv, "example.com")

	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()

	// Port 0 is the only out-of-range value a UInt16 can carry.
	_, err = tcpPort(t, hostClient, 0)
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "port 0")

	// UDP is not proxied; the call reports that rather than failing silently.
	fut, rel := hostClient.GetUdpPort(context.Background(), func(p ip.IpRemoteHost_getUdpPort_Params) error {
		p.SetPortNum(53)
		return nil
	})
	defer rel()
	_, err = fut.Struct()
	require.Error(t, err)
	assert.Equal(t, exc.Unimplemented, exc.TypeOf(err))
}

// TestIPNetworkRateLimit is R4's per-minute limit. It is not named TestRateLimit
// because M4-07's email test already owns that name in this package.
func TestIPNetworkRateLimit(t *testing.T) {
	t.Parallel()
	limits := newIPLimits()

	// Drain the per-minute budget without opening connections (the
	// concurrency limit would otherwise refuse first).
	for i := 0; i < ipConnPerMinute; i++ {
		require.NoError(t, limits.checkRateOnly("grain123"), "connection %d", i+1)
	}
	_, err := limits.acquire("grain123")
	require.ErrorIs(t, err, errIPRateLimited)

	// The limit is per grain.
	release, err := limits.acquire("grain_other")
	require.NoError(t, err)
	release()

	// And it is a window: once the oldest attempts age out the budget returns.
	now := time.Now()
	limits.now = func() time.Time { return now.Add(2 * ipConnWindow) }
	release, err = limits.acquire("grain123")
	require.NoError(t, err)
	release()

	// The capability consults the limit before dialing.
	limits = newIPLimits()
	for i := 0; i < ipConnPerMinute; i++ {
		require.NoError(t, limits.checkRateOnly("grain123"))
	}
	srv, dialer := ipTestServer(t, ipTestDB(t), map[string][]string{"example.com": {"93.184.216.34"}})
	srv.ipLimits = limits
	netClient := testNetwork(t, srv, "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := tcpPort(t, hostClient, 443)
	require.NoError(t, err)
	defer portClient.Release()

	downstream := newRecordStream()
	_, err = connectPort(context.Background(), portClient, util.ByteStream_ServerToClient(downstream))
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "rate limit")
	assert.Zero(t, dialer.callCount(), "a rate-limited connect must not dial")
}

func TestConcurrentLimit(t *testing.T) {
	t.Parallel()
	limits := newIPLimits()
	var releases []func()
	for i := 0; i < ipConnMaxConcurrent; i++ {
		release, err := limits.acquire("grain123")
		require.NoError(t, err, "connection %d", i+1)
		releases = append(releases, release)
	}
	_, err := limits.acquire("grain123")
	require.ErrorIs(t, err, errIPTooManyConnections)

	// Releasing one slot admits the next connection.
	releases[0]()
	release, err := limits.acquire("grain123")
	require.NoError(t, err)
	release()
	// Releasing twice is a no-op rather than underflowing the counter.
	releases[0]()
	release, err = limits.acquire("grain123")
	require.NoError(t, err)
	release()
	for _, r := range releases[1:] {
		r()
	}

	// The capability refuses rather than exceeding the limit.
	limits = newIPLimits()
	for i := 0; i < ipConnMaxConcurrent; i++ {
		release, err := limits.acquire("grain123")
		require.NoError(t, err)
		t.Cleanup(release)
	}
	srv, dialer := ipTestServer(t, ipTestDB(t), map[string][]string{"example.com": {"93.184.216.34"}})
	srv.ipLimits = limits
	netClient := testNetwork(t, srv, "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := tcpPort(t, hostClient, 443)
	require.NoError(t, err)
	defer portClient.Release()

	_, err = connectPort(context.Background(), portClient, util.ByteStream_ServerToClient(newRecordStream()))
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "too many open connections")
	assert.Zero(t, dialer.callCount(), "a refused connect must not dial")
}

func TestAuditRowOnConnectFailure(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, dialer := ipTestServer(t, db, map[string][]string{"example.com": {"93.184.216.34"}})
	dialer.err = errors.New("connection refused")

	netClient := testNetwork(t, srv, "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := tcpPort(t, hostClient, 443)
	require.NoError(t, err)
	defer portClient.Release()

	_, err = connectPort(context.Background(), portClient, util.ByteStream_ServerToClient(newRecordStream()))
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))

	entry := waitAudit(t, db, auditActionNetworkConnect)
	assert.Equal(t, "grain123", entry.Target)
	assert.Equal(t, types.AccountID("id_alice"), entry.Actor)
	assert.Contains(t, entry.Detail, "host=example.com")
	assert.Contains(t, entry.Detail, "port=443")
	assert.Contains(t, entry.Detail, "error=connection refused")
	assert.NotContains(t, entry.Detail, "up=", "a connection that never opened has no byte counts")
}

func TestAuditRowOnClose(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, dialer := ipTestServer(t, db, map[string][]string{"example.com": {"93.184.216.34"}})
	serverSide, peer := net.Pipe()
	dialer.conn = serverSide

	netClient := testNetwork(t, srv, "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := tcpPort(t, hostClient, 443)
	require.NoError(t, err)
	defer portClient.Release()

	downstream := newRecordStream()
	upstream, err := connectPort(context.Background(), portClient, util.ByteStream_ServerToClient(downstream))
	require.NoError(t, err)
	defer upstream.Release()

	// app -> remote
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 5)
		_, err := io.ReadFull(peer, buf)
		if err != nil {
			got <- nil
			return
		}
		got <- buf
	}()
	require.NoError(t, upstream.Write(context.Background(), func(p util.ByteStream_write_Params) error {
		return p.SetData([]byte("hello"))
	}))
	require.Equal(t, []byte("hello"), <-got)

	// remote -> app
	go func() { _, _ = peer.Write([]byte("world")) }()
	require.Eventually(t, func() bool {
		return string(downstream.bytes()) == "world"
	}, 5*time.Second, 10*time.Millisecond)

	// Closing the remote end ends the connection: the app sees done and the
	// audit row carries the final counts.
	require.NoError(t, peer.Close())

	entry := waitAudit(t, db, auditActionNetworkConnect)
	assert.Contains(t, entry.Detail, "host=example.com")
	assert.Contains(t, entry.Detail, "port=443")
	assert.Contains(t, entry.Detail, "resolved=93.184.216.34")
	assert.Contains(t, entry.Detail, "up=5")
	assert.Contains(t, entry.Detail, "down=5")
	downstream.waitDone(t)
}

func TestAuditOnServerShutdown(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, dialer := ipTestServer(t, db, map[string][]string{"example.com": {"93.184.216.34"}})
	serverSide, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	dialer.conn = serverSide

	netClient := testNetwork(t, srv, "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := tcpPort(t, hostClient, 443)
	require.NoError(t, err)
	defer portClient.Release()

	upstream, err := connectPort(context.Background(), portClient, util.ByteStream_ServerToClient(newRecordStream()))
	require.NoError(t, err)
	defer upstream.Release()

	// The peer is not closed: only the shutdown path can finish this
	// connection (Pitfall: never leak the open state).
	srv.ipConns.closeAll()

	entry := waitAudit(t, db, auditActionNetworkConnect)
	assert.Contains(t, entry.Detail, "error=server shut down before the connection closed")
}

func TestBeginNetworkCapabilityRequestRefusesDeniedHost(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrainWithCredential(t, db, "id_alice", devCred("alice"))

	srv, _ := ipTestServer(t, db, map[string][]string{
		"blocked.example": {"127.0.0.1"},
		"example.com":     {"93.184.216.34"},
	})

	api := external.ExternalApi_ServerToClient(externalApiImpl{
		server: srv,
		userSession: session.UserSession{
			Credential: devCred("alice"),
			SessionID:  []byte("sid"),
		},
	})
	defer api.Release()

	for _, tc := range []struct {
		name  string
		hosts []string
		want  string
	}{
		{"no hosts", nil, "no host was approved"},
		{"blank host", []string{"   "}, "no host was approved"},
		{"loopback", []string{"127.0.0.1"}, "network policy"},
		{"private", []string{"10.0.0.1"}, "network policy"},
		{"name resolving to loopback", []string{"blocked.example"}, "network policy"},
		{"malformed", []string{"http://example.com/path"}, "not a host name or IP address"},
	} {
		_, err := beginNetworkRequest(context.Background(), api, "grain123", tc.hosts)
		require.Error(t, err, tc.name)
		assert.Equal(t, exc.Failed, exc.TypeOf(err), tc.name)
		assert.Contains(t, err.Error(), tc.want, tc.name)
	}

	// The approved host is accepted.
	token, err := beginNetworkRequest(context.Background(), api, "grain123", []string{"example.com", "EXAMPLE.com."})
	require.NoError(t, err)
	require.NotEmpty(t, token)
}

func TestIpNetworkRequiresPowerboxGrant(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrainWithCredential(t, db, "id_alice", devCred("alice"))
	grantGrain(t, db, "id_alice", nil)

	srv, _ := ipTestServer(t, db, map[string][]string{"example.com": {"93.184.216.34"}})

	api := external.ExternalApi_ServerToClient(externalApiImpl{server: srv})
	defer api.Release()

	// No credential at all: the shell must be logged in to approve anything.
	_, err := beginNetworkRequest(context.Background(), api, "grain123", []string{"example.com"})
	require.ErrorIs(t, err, ErrNotLoggedIn)

	// A grain the caller cannot reach is refused, so a shell cannot grant
	// network access on behalf of someone else's app.
	loggedIn := external.ExternalApi_ServerToClient(externalApiImpl{
		server: srv,
		userSession: session.UserSession{
			Credential: devCred("alice"),
			SessionID:  []byte("sid"),
		},
	})
	defer loggedIn.Release()
	_, err = beginNetworkRequest(context.Background(), loggedIn, "grain_other", []string{"example.com"})
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "no longer have access")

	// An approved grant reaches the app as a real IpNetwork after claimRequest.
	token, err := beginNetworkRequest(context.Background(), loggedIn, "grain123", []string{"example.com"})
	require.NoError(t, err)

	grainSession := newClaimSession(t, srv, "id_alice", "grain123", []byte("sid"), nil)
	claimed, err := callClaimRequest(t, grainSession, token, nil)
	require.NoError(t, err)
	defer claimed.Release()

	netClient := ip.IpNetwork(claimed)
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()

	// The grant is the host list, not "the network".
	_, err = remoteHost(t, netClient, "other.example")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "approved")

	// The token is single use.
	_, err = callClaimRequest(t, grainSession, token, nil)
	require.Error(t, err)
}

// beginNetworkRequest drives ExternalApi.beginNetworkCapabilityRequest.
func beginNetworkRequest(ctx context.Context, api external.ExternalApi, grainID string, hosts []string) (string, error) {
	fut, rel := api.BeginNetworkCapabilityRequest(ctx, func(p external.ExternalApi_beginNetworkCapabilityRequest_Params) error {
		if err := p.SetGrainId(grainID); err != nil {
			return err
		}
		list, err := p.NewHosts(int32(len(hosts)))
		if err != nil {
			return err
		}
		for i, host := range hosts {
			if err := list.Set(i, host); err != nil {
				return err
			}
		}
		return nil
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return "", err
	}
	return res.Token()
}

func TestIPHostAllowlist(t *testing.T) {
	t.Parallel()
	list := testAllowlist(t, "example.com", "EXAMPLE.com.", " 2001:db8::1 ", "[::1]")
	assert.True(t, list.permits("example.com"))
	assert.True(t, list.permits("Example.COM."))
	assert.True(t, list.permits("2001:db8::1"))
	assert.True(t, list.permits("::1"))
	assert.False(t, list.permits("sub.example.com"))
	assert.False(t, list.permits(""))
	// A name grant does not imply its addresses, and vice versa.
	assert.False(t, list.permits("93.184.216.34"))
	assert.False(t, testAllowlist(t, "93.184.216.34").permits("example.com"))

	_, err := newIPHostAllowlist(nil)
	require.Error(t, err)
	tooMany := make([]string, maxIPNetworkHosts+1)
	for i := range tooMany {
		tooMany[i] = "host" + string(rune('a'+i)) + ".example"
	}
	_, err = newIPHostAllowlist(tooMany)
	require.Error(t, err, "more than %d hosts must be refused", maxIPNetworkHosts)
}

// TestConnectProxiesBytes is the end-to-end shape of R1: app bytes reach the
// socket and socket bytes reach the app, and done on the upstream half-closes
// instead of killing the connection.
func TestConnectProxiesBytes(t *testing.T) {
	t.Parallel()
	srv, dialer := ipTestServer(t, ipTestDB(t), map[string][]string{"example.com": {"93.184.216.34"}})
	serverSide, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	dialer.conn = serverSide

	netClient := testNetwork(t, srv, "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := tcpPort(t, hostClient, 8443)
	require.NoError(t, err)
	defer portClient.Release()

	downstream := newRecordStream()
	upstream, err := connectPort(context.Background(), portClient, util.ByteStream_ServerToClient(downstream))
	require.NoError(t, err)
	defer upstream.Release()

	require.Equal(t, 1, dialer.callCount())
	require.Equal(t, []string{"example.com"}, dialer.hosts)
	require.Equal(t, []uint16{8443}, dialer.ports)

	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 4)
		if _, err := io.ReadFull(peer, buf); err != nil {
			got <- ""
			return
		}
		got <- string(buf)
	}()
	require.NoError(t, upstream.Write(context.Background(), func(p util.ByteStream_write_Params) error {
		return p.SetData([]byte("ping"))
	}))
	require.Equal(t, "ping", <-got)

	// net.Pipe has no CloseWrite, so done is a no-op here; the connection
	// stays open, which is what an HTTP client needs.
	doneFut, doneRel := upstream.Done(context.Background(), func(util.ByteStream_done_Params) error { return nil })
	doneRel()
	_, err = doneFut.Struct()
	require.NoError(t, err)
	select {
	case <-downstream.done:
		t.Fatal("done on the upstream must not end the downstream stream")
	default:
	}
}

// TestUpstreamShutdownEndsConnection covers the app dropping the stream without
// calling done: the socket must close and the audit row must be written.
func TestUpstreamShutdownEndsConnection(t *testing.T) {
	t.Parallel()
	db := ipTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, dialer := ipTestServer(t, db, map[string][]string{"example.com": {"93.184.216.34"}})
	serverSide, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	dialer.conn = serverSide

	netClient := testNetwork(t, srv, "example.com")
	hostClient, err := remoteHost(t, netClient, "example.com")
	require.NoError(t, err)
	defer hostClient.Release()
	portClient, err := tcpPort(t, hostClient, 443)
	require.NoError(t, err)
	defer portClient.Release()

	upstream, err := connectPort(context.Background(), portClient, util.ByteStream_ServerToClient(newRecordStream()))
	require.NoError(t, err)
	upstream.Release()

	entry := waitAudit(t, db, auditActionNetworkConnect)
	assert.Contains(t, entry.Detail, "error=the app dropped the connection")
}

// TestIPAuditHostFolding keeps one audit row on one line even when an app puts
// a newline in the host it asks for.
func TestIPAuditHostFolding(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "a b", auditHost("a\nb"))
	long := strings.Repeat("a", maxAuditHostLen+10)
	folded := auditHost(long)
	assert.LessOrEqual(t, len(folded), maxAuditHostLen+len("…"))
	assert.True(t, strings.HasSuffix(folded, "…"))
	assert.Equal(t, "none", auditError(nil))
}
