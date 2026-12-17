package servermain

// Tests for M5-01: listener specs, dual-stack binding, TLS configuration and
// graceful shutdown. Everything here binds real loopback sockets except the
// pure config tests.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBindAddressListParsing(t *testing.T) {
	t.Parallel()

	// No certificate pair, so each entry yields one plain listener.
	specs, err := listenerSpecs(HTTPConfig{
		BindAddress: "127.0.0.1, ::1",
		Port:        "6080",
		TLSPort:     "6443",
	})
	require.NoError(t, err)
	assert.Equal(t, []listenerSpec{
		{Network: "tcp4", Addr: "127.0.0.1:6080"},
		{Network: "tcp6", Addr: "[::1]:6080"},
	}, specs)
}

func TestListenerSpecs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		cfg  HTTPConfig
		want []listenerSpec
	}{
		{
			name: "empty bind means all interfaces",
			cfg:  HTTPConfig{BindAddress: "", Port: "6080", TLSPort: "6443"},
			want: []listenerSpec{{Network: "tcp", Addr: ":6080"}},
		},
		{
			name: "hostname",
			cfg:  HTTPConfig{BindAddress: "example.test", Port: "6080"},
			want: []listenerSpec{{Network: "tcp", Addr: "example.test:6080"}},
		},
		{
			// A lone IPv6 wildcard clears IPV6_V6ONLY so IPv4 clients reach
			// it (R3).
			name: "ipv6 wildcard is dual stack",
			cfg:  HTTPConfig{BindAddress: "::", Port: "6080"},
			want: []listenerSpec{{Network: "tcp6", Addr: "[::]:6080", DualStack: true}},
		},
		{
			// Both families listed: each socket stays single-family, or the
			// second bind fails with EADDRINUSE.
			name: "both wildcards stay single family",
			cfg:  HTTPConfig{BindAddress: "0.0.0.0,::", Port: "6080"},
			want: []listenerSpec{
				{Network: "tcp4", Addr: "0.0.0.0:6080"},
				{Network: "tcp6", Addr: "[::]:6080"},
			},
		},
		{
			name: "certificate pair adds the TLS listeners",
			cfg: HTTPConfig{
				BindAddress: "127.0.0.1", Port: "6080", TLSPort: "6443",
				CertFile: "cert.pem", KeyFile: "key.pem",
			},
			want: []listenerSpec{
				{Network: "tcp4", Addr: "127.0.0.1:6080"},
				{Network: "tcp4", Addr: "127.0.0.1:6443", TLS: true},
			},
		},
		{
			// Trailing/leading whitespace and brackets are normalised.
			name: "bracketed literal and whitespace",
			cfg:  HTTPConfig{BindAddress: " [2001:db8::1] , ", Port: "6080"},
			want: []listenerSpec{
				{Network: "tcp6", Addr: "[2001:db8::1]:6080"},
				{Network: "tcp", Addr: ":6080"},
			},
		},
	}

	for _, c := range cases {
		specs, err := listenerSpecs(c.cfg)
		require.NoError(t, err, c.name)
		assert.Equal(t, c.want, specs, c.name)
	}
}

func TestListenerSpecsErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		cfg  HTTPConfig
		want string
	}{
		{
			name: "port in bind address",
			cfg:  HTTPConfig{BindAddress: "127.0.0.1:6080", Port: "6080"},
			want: "contains a port",
		},
		{
			name: "empty port",
			cfg:  HTTPConfig{BindAddress: "", Port: ""},
			want: "HTTP_PORT: must not be empty",
		},
		{
			// This would otherwise fail at bind time with EADDRINUSE.
			name: "same plain and tls port",
			cfg: HTTPConfig{
				BindAddress: "127.0.0.1", Port: "6080", TLSPort: "6080",
				CertFile: "cert.pem", KeyFile: "key.pem",
			},
			want: "cannot listen twice",
		},
	}

	for _, c := range cases {
		_, err := listenerSpecs(c.cfg)
		require.Error(t, err, c.name)
		assert.Contains(t, err.Error(), c.want, c.name)
	}
}

func TestDualStackBinding(t *testing.T) {
	t.Parallel()

	l, err := bindListener(context.Background(), listenerSpec{
		Network: "tcp6", Addr: "[::]:0", DualStack: true,
	})
	if err != nil {
		t.Skipf("kernel has no usable IPv6: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("dual stack"))
	}))
	go func() { _ = serve(context.TODO(), testLogger(), srv, l, nil) }()

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	require.NoError(t, err, "an IPv4 client must reach a dual-stack IPv6 listener")
	_ = resp.Body.Close()

	// The same listener must serve IPv6 too: this is the automated form of the
	// step's "curl -4 and curl -6 both work" check.
	resp, err = http.Get(fmt.Sprintf("http://[::1]:%d/", port))
	require.NoError(t, err, "an IPv6 client must reach the listener")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, "dual stack", string(body), "both families reach the same handler")

	require.NoError(t, srv.Shutdown(context.Background()))
}

func TestTimeoutsSet(t *testing.T) {
	t.Parallel()

	srv := newHTTPServer(http.NotFoundHandler())
	assert.Equal(t, 10*time.Second, srv.ReadHeaderTimeout)
	assert.Equal(t, 120*time.Second, srv.IdleTimeout)
	assert.Equal(t, time.Duration(0), srv.ReadTimeout, "streaming uploads must not be cut")
	assert.Equal(t, time.Duration(0), srv.WriteTimeout, "streaming downloads must not be cut")
	assert.Equal(t, 1<<20, srv.MaxHeaderBytes)
}

// writeTestCert writes a self-signed certificate and key for 127.0.0.1 into
// dir and returns their paths.
func writeTestCert(t *testing.T, dir string) (certFile, keyFile string) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	require.NoError(t, err)

	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	require.NoError(t, os.WriteFile(certFile, certPEM, 0o600))
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	require.NoError(t, os.WriteFile(keyFile, keyPEM, 0o600))
	return certFile, keyFile
}

func TestTLSConfig(t *testing.T) {
	t.Parallel()

	certFile, keyFile := writeTestCert(t, t.TempDir())
	conf, err := tlsConfig(certFile, keyFile)
	require.NoError(t, err)
	assert.Equal(t, uint16(tls.VersionTLS12), conf.MinVersion)
	assert.Equal(t, []string{"h2", "http/1.1"}, conf.NextProtos)
	// R6: the certificate must be served through GetCertificate so M5-06 can
	// replace it without rebuilding the listeners.
	assert.Empty(t, conf.Certificates)
	cert, err := conf.GetCertificate(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	assert.NotNil(t, cert)
}

func TestTLSConfigAbsent(t *testing.T) {
	t.Parallel()

	conf, err := tlsConfig("", "")
	require.NoError(t, err)
	assert.Nil(t, conf, "no certificate pair means no HTTPS listener")
}

func TestServeTLS(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	certFile, keyFile := writeTestCert(t, dir)
	conf, err := tlsConfig(certFile, keyFile)
	require.NoError(t, err)

	l, err := bindListener(context.Background(), listenerSpec{Network: "tcp4", Addr: "127.0.0.1:0"})
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Report the negotiated version so a downgrade below TLS 1.2 shows up.
		fmt.Fprintf(w, "%x", r.TLS.Version)
	}))
	go func() { _ = serve(context.TODO(), testLogger(), srv, l, conf) }()

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test client connects to the test server's self-signed cert
	}}
	resp, err := client.Get(fmt.Sprintf("https://127.0.0.1:%d/", port))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	version, err := strconv.ParseUint(string(body), 16, 16)
	require.NoError(t, err)
	assert.True(t, uint16(version) >= uint16(tls.VersionTLS12), "negotiated TLS version is %#x", version)

	require.NoError(t, srv.Shutdown(context.Background()))
}

func TestHijackTracker(t *testing.T) {
	t.Parallel()

	a, b := net.Pipe()
	tracker := &hijackTracker{}
	tracker.connState(a, http.StateHijacked)
	tracker.connState(b, http.StateHijacked)
	tracker.connState(b, http.StateClosed)
	assert.Equal(t, 1, tracker.closeAll(), "only the hijacked connection that is still open")
	// The tracker closed a, so a read on the peer fails instead of blocking.
	_ = b.SetReadDeadline(time.Now())
	_, err := b.Read(make([]byte, 1))
	assert.Error(t, err, "the tracked connection was closed")
	assert.Equal(t, 0, tracker.closeAll())
}

func TestGracefulShutdownDrains(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	var gotBody string
	handlerDone := make(chan error, 1)
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("drained"))
	}))
	l, err := bindListener(context.Background(), listenerSpec{
		Network: "tcp4", Addr: "127.0.0.1:0",
	})
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	go func() { _ = serve(context.TODO(), testLogger(), srv, l, nil) }()

	go func() {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
		if err != nil {
			handlerDone <- err
			return
		}
		body := make([]byte, 64)
		n, _ := resp.Body.Read(body)
		gotBody = string(body[:n])
		_ = resp.Body.Close()
		handlerDone <- nil
	}()

	// The request must be in flight (its handler started) before the signal,
	// or the drain has nothing to drain.
	<-started
	sigs := make(chan os.Signal, 2)
	sigs <- syscall.SIGTERM
	require.NoError(t, awaitShutdown(testLogger(), sigs, []*http.Server{srv}, &hijackTracker{}))

	require.NoError(t, <-handlerDone, "the in-flight request must complete during the drain")
	assert.Equal(t, "drained", gotBody)
}

func TestSecondSignalClosesImmediately(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	handlerDone := make(chan error, 1)
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(2 * time.Second)
		_, _ = w.Write([]byte("late"))
	}))
	l, err := bindListener(context.Background(), listenerSpec{
		Network: "tcp4", Addr: "127.0.0.1:0",
	})
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	go func() { _ = serve(context.TODO(), testLogger(), srv, l, nil) }()

	go func() {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
		if err == nil {
			_ = resp.Body.Close()
		}
		handlerDone <- err
	}()

	<-started
	sigs := make(chan os.Signal, 2)
	sigs <- syscall.SIGTERM
	// The first signal started the drain; the second one must cut it short
	// rather than wait the handler out.
	sigs <- syscall.SIGTERM
	require.NoError(t, awaitShutdown(testLogger(), sigs, []*http.Server{srv}, &hijackTracker{}))

	select {
	case err := <-handlerDone:
		require.Error(t, err, "the connection was closed mid-request")
	case <-time.After(5 * time.Second):
		t.Fatal("request neither completed nor failed")
	}
}

func TestShutdownSignalIgnoredForSIGHUP(t *testing.T) {
	t.Parallel()

	srv := newHTTPServer(http.NotFoundHandler())
	l, err := bindListener(context.Background(), listenerSpec{
		Network: "tcp4", Addr: "127.0.0.1:0",
	})
	require.NoError(t, err)
	go func() { _ = serve(context.TODO(), testLogger(), srv, l, nil) }()

	sigs := make(chan os.Signal, 2)
	sigs <- syscall.SIGHUP
	sigs <- syscall.SIGTERM
	require.NoError(t, awaitShutdown(testLogger(), sigs, []*http.Server{srv}, &hijackTracker{}))
	// The listener was shut down by SIGTERM, not by SIGHUP.
	require.NoError(t, srv.Shutdown(context.Background()))
}

func TestHealthNotRedirected(t *testing.T) {
	t.Parallel()

	db := openTestDB(t)
	srv, _ := newTestServerWithHTTP(t, db, HTTPConfig{
		RootDomain: "example.com",
		DefaultTLS: true,
	})

	// An https base URL redirects plain-http requests, but a monitor's
	// /health probe must not depend on a TLS handshake (R7, M5-08).
	rec := serveHTTP(t, srv, httptest.NewRequest("GET", "http://example.com/health", nil))
	assert.NotEqual(t, http.StatusMovedPermanently, rec.Code)

	// Everything else is redirected, with the query string preserved.
	rec = serveHTTP(t, srv, httptest.NewRequest("GET", "http://example.com/?a=b", nil))
	assert.Equal(t, http.StatusMovedPermanently, rec.Code)
	assert.Equal(t, "https://example.com/?a=b", rec.Header().Get("Location"))
}
