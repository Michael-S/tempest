package servermain

// Tests for M15-01: the opt-in HTTP/3 (QUIC) listener. The listener specs and
// TLS clone are pure unit tests; bind/shutdown tests use real loopback UDP
// sockets and a real HTTP/3 client.

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTP3ListenerSpecs(t *testing.T) {
	t.Parallel()

	t.Run("disabled keeps the exact TCP specs", func(t *testing.T) {
		t.Parallel()
		cfg := HTTPConfig{
			BindAddress: "127.0.0.1", Port: "6080", TLSPort: "6443",
			CertFile: "cert.pem", KeyFile: "key.pem",
		}
		specs, err := listenerSpecs(cfg)
		require.NoError(t, err)
		assert.Equal(t, []listenerSpec{
			{Network: "tcp4", Addr: "127.0.0.1:6080"},
			{Network: "tcp4", Addr: "127.0.0.1:6443", TLS: true},
		}, specs)
	})

	t.Run("enabled adds a UDP spec only for HTTPS", func(t *testing.T) {
		t.Parallel()
		cfg := HTTPConfig{
			BindAddress: "127.0.0.1", Port: "6080", TLSPort: "6443",
			CertFile: "cert.pem", KeyFile: "key.pem", HTTP3: true,
		}
		specs, err := listenerSpecs(cfg)
		require.NoError(t, err)
		assert.Equal(t, []listenerSpec{
			{Network: "tcp4", Addr: "127.0.0.1:6080"},
			{Network: "tcp4", Addr: "127.0.0.1:6443", TLS: true},
			{Network: "udp4", Addr: "127.0.0.1:6443", TLS: true, UDP: true},
		}, specs)
	})

	t.Run("multiple binds and both families stay single family", func(t *testing.T) {
		t.Parallel()
		cfg := HTTPConfig{
			BindAddress: "0.0.0.0,::", Port: "6080", TLSPort: "6443",
			TLS: true, HTTP3: true,
		}
		specs, err := listenerSpecs(cfg)
		require.NoError(t, err)
		assert.Equal(t, []listenerSpec{
			{Network: "tcp4", Addr: "0.0.0.0:6080"},
			{Network: "tcp4", Addr: "0.0.0.0:6443", TLS: true},
			{Network: "udp4", Addr: "0.0.0.0:6443", TLS: true, UDP: true},
			{Network: "tcp6", Addr: "[::]:6080"},
			{Network: "tcp6", Addr: "[::]:6443", TLS: true},
			{Network: "udp6", Addr: "[::]:6443", TLS: true, UDP: true},
		}, specs)
	})

	t.Run("lone IPv6 wildcard is dual stack for UDP too", func(t *testing.T) {
		t.Parallel()
		cfg := HTTPConfig{
			BindAddress: "::", Port: "6080", TLSPort: "6443",
			TLS: true, HTTP3: true,
		}
		specs, err := listenerSpecs(cfg)
		require.NoError(t, err)
		assert.Equal(t, []listenerSpec{
			{Network: "tcp6", Addr: "[::]:6080", DualStack: true},
			{Network: "tcp6", Addr: "[::]:6443", TLS: true, DualStack: true},
			{Network: "udp6", Addr: "[::]:6443", TLS: true, DualStack: true, UDP: true},
		}, specs)
	})

	t.Run("hostname uses udp", func(t *testing.T) {
		t.Parallel()
		cfg := HTTPConfig{
			BindAddress: "example.test", Port: "6080", TLSPort: "6443",
			TLS: true, HTTP3: true,
		}
		specs, err := listenerSpecs(cfg)
		require.NoError(t, err)
		assert.Equal(t, []listenerSpec{
			{Network: "tcp", Addr: "example.test:6080"},
			{Network: "tcp", Addr: "example.test:6443", TLS: true},
			{Network: "udp", Addr: "example.test:6443", TLS: true, UDP: true},
		}, specs)
	})

	t.Run("plain HTTP listener has no UDP pair", func(t *testing.T) {
		t.Parallel()
		cfg := HTTPConfig{
			BindAddress: "127.0.0.1", Port: "6080", TLSPort: "6443",
			TLS: true, HTTP3: true,
		}
		specs, err := listenerSpecs(cfg)
		require.NoError(t, err)
		for _, s := range specs {
			if s.UDP {
				assert.True(t, s.TLS, "UDP specs exist only for HTTPS")
				assert.NotEqual(t, "6080", s.Addr[strings.LastIndex(s.Addr, ":")+1:])
			}
		}
	})

	t.Run("same HTTP and HTTPS port still rejected", func(t *testing.T) {
		t.Parallel()
		cfg := HTTPConfig{
			BindAddress: "127.0.0.1", Port: "6080", TLSPort: "6080",
			TLS: true, HTTP3: true,
		}
		_, err := listenerSpecs(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot listen twice")
	})
}

func TestHTTP3RequiresTLS(t *testing.T) {
	t.Parallel()

	cfg := HTTPConfig{
		BindAddress: "127.0.0.1", Port: "6080", TLSPort: "6443", HTTP3: true,
	}
	specs, err := listenerSpecs(cfg)
	require.NoError(t, err)
	assert.Equal(t, []listenerSpec{{Network: "tcp4", Addr: "127.0.0.1:6080"}}, specs)

	var buf bytes.Buffer
	lg := slog.New(slog.NewTextHandler(&buf, nil))
	assert.True(t, warnHTTP3WithoutTLS(lg, cfg), "HTTP3_ENABLED without HTTPS must warn")
	assert.Contains(t, buf.String(), "HTTP3_ENABLED requires HTTPS")

	// With a certificate manager (TLS true) there is nothing to warn about.
	cfg.TLS = true
	buf.Reset()
	assert.False(t, warnHTTP3WithoutTLS(lg, cfg))
	assert.Empty(t, buf.String())

	// An explicit certificate pair also satisfies HTTPS.
	cfg.TLS = false
	cfg.CertFile, cfg.KeyFile = "cert.pem", "key.pem"
	assert.False(t, warnHTTP3WithoutTLS(lg, cfg))
}

func TestHTTP3TLSConfig(t *testing.T) {
	t.Parallel()

	certFile, keyFile := writeTestCert(t, t.TempDir())
	base, err := tlsConfig(certFile, keyFile)
	require.NoError(t, err)

	conf := http3TLSConfig(base)
	require.NotNil(t, conf)
	assert.Equal(t, []string{"h3"}, conf.NextProtos)
	assert.Equal(t, uint16(tls.VersionTLS12), conf.MinVersion)

	cert, err := conf.GetCertificate(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	assert.NotNil(t, cert)

	// The shared TCP config must not be mutated: it still advertises h2/http1.1.
	assert.Equal(t, []string{"h2", "http/1.1"}, base.NextProtos)
	baseCert, err := base.GetCertificate(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	assert.Same(t, cert, baseCert)

	// A nil base yields nil (no HTTPS listener means no h3 listener).
	assert.Nil(t, http3TLSConfig(nil))
}

func TestBindUDPListener(t *testing.T) {
	t.Parallel()

	t.Run("ephemeral IPv4 socket", func(t *testing.T) {
		t.Parallel()
		conn, err := bindUDPListener(context.Background(), listenerSpec{
			Network: "udp4", Addr: "127.0.0.1:0", TLS: true, UDP: true,
		})
		require.NoError(t, err)
		addr, ok := conn.LocalAddr().(*net.UDPAddr)
		require.True(t, ok)
		assert.Equal(t, "127.0.0.1", addr.IP.String())
		require.NoError(t, conn.Close())
	})

	t.Run("dual-stack unspecified IPv6 accepts IPv4", func(t *testing.T) {
		t.Parallel()
		conn, err := bindUDPListener(context.Background(), listenerSpec{
			Network: "udp6", Addr: "[::]:0", TLS: true, DualStack: true, UDP: true,
		})
		if err != nil {
			t.Skipf("kernel has no usable IPv6: %v", err)
		}
		port := conn.LocalAddr().(*net.UDPAddr).Port
		c, err := net.Dial("udp4", fmt.Sprintf("127.0.0.1:%d", port))
		require.NoError(t, err)
		_, err = c.Write([]byte("hi"))
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
		buf := make([]byte, 16)
		n, _, err := conn.ReadFrom(buf)
		require.NoError(t, err, "an IPv4 client must reach a dual-stack IPv6 UDP socket")
		assert.Equal(t, "hi", string(buf[:n]))
		_ = c.Close()
		require.NoError(t, conn.Close())
	})
}

// startTestHTTP3Server binds a UDP HTTP/3 listener on loopback and serves it.
func startTestHTTP3Server(t *testing.T, handler http.Handler, onShutdown ...func()) (*http3Server, int) {
	t.Helper()
	certFile, keyFile := writeTestCert(t, t.TempDir())
	base, err := tlsConfig(certFile, keyFile)
	require.NoError(t, err)
	conn, err := bindUDPListener(context.Background(), listenerSpec{
		Network: "udp4", Addr: "127.0.0.1:0", TLS: true, UDP: true,
	})
	require.NoError(t, err)
	h3 := newHTTP3Server(handler, http3TLSConfig(base), conn, onShutdown...)
	go func() { _ = serveHTTP3(context.Background(), testLogger(), h3) }()
	return h3, conn.LocalAddr().(*net.UDPAddr).Port
}

func http3TestClient() (*http.Client, *http3.Transport) {
	tr := &http3.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // test client connects to the test server's self-signed cert
		},
	}
	return &http.Client{Transport: tr}, tr
}

func TestHTTP3GracefulShutdown(t *testing.T) {
	t.Parallel()

	t.Run("drains an in-flight request promptly", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		shutdownSeen := make(chan struct{})
		var once sync.Once
		onShutdown := func() { once.Do(func() { close(shutdownSeen) }) }

		h3, port := startTestHTTP3Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			// Hold the request until the shutdown hook fires, then finish:
			// this is the SSE-like stream that would otherwise hold the
			// grace period.
			<-shutdownSeen
			_, _ = w.Write([]byte("drained"))
		}), onShutdown)

		client, tr := http3TestClient()
		defer func() { _ = tr.Close() }()
		type result struct {
			body string
			err  error
		}
		got := make(chan result, 1)
		go func() {
			resp, err := client.Get(fmt.Sprintf("https://127.0.0.1:%d/", port))
			if err != nil {
				got <- result{err: err}
				return
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			got <- result{body: string(body), err: err}
		}()

		<-started
		sigs := make(chan os.Signal, 2)
		sigs <- syscall.SIGTERM
		done := make(chan error, 1)
		go func() { done <- awaitShutdown(testLogger(), sigs, []drainServer{h3}, &hijackTracker{}) }()

		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("awaitShutdown did not return promptly after the event-stream hook closed")
		}
		select {
		case res := <-got:
			require.NoError(t, res.err)
			assert.Equal(t, "drained", res.body)
		case <-time.After(5 * time.Second):
			t.Fatal("in-flight HTTP/3 request did not complete")
		}
	})

	t.Run("second signal closes immediately", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		h3, port := startTestHTTP3Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-r.Context().Done()
		}))

		client, tr := http3TestClient()
		defer func() { _ = tr.Close() }()
		got := make(chan error, 1)
		go func() {
			resp, err := client.Get(fmt.Sprintf("https://127.0.0.1:%d/", port))
			if err == nil {
				_, err = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err == nil {
					err = fmt.Errorf("request unexpectedly completed")
				}
			}
			got <- err
		}()

		<-started
		sigs := make(chan os.Signal, 2)
		sigs <- syscall.SIGTERM
		sigs <- syscall.SIGTERM
		done := make(chan error, 1)
		go func() { done <- awaitShutdown(testLogger(), sigs, []drainServer{h3}, &hijackTracker{}) }()

		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("a second signal did not abort the HTTP/3 drain")
		}
		select {
		case err := <-got:
			require.Error(t, err, "the connection was closed mid-request")
		case <-time.After(5 * time.Second):
			t.Fatal("HTTP/3 request neither completed nor failed")
		}
	})
}
