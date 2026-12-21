package servermain

// HTTP listeners (M5-01): BIND_ADDRESS parsing, one http.Server per bound
// address, dual-stack sockets, the shared TLS configuration, and graceful
// shutdown.  main.go wires these together; everything here is testable
// without a running server.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// listenerSpec is one listener to bind.
type listenerSpec struct {
	// Network is the net.Listen network string: "tcp4" for an IPv4 literal,
	// "tcp6" for an IPv6 literal, and "tcp" for an empty BIND_ADDRESS entry
	// or a hostname, where the kernel picks the family.
	Network string
	// Addr is the host:port handed to net.Listen, in listenAddress's form.
	Addr string
	// TLS wraps the listener in the shared HTTPS tls.Config.
	TLS bool
	// DualStack clears IPV6_V6ONLY on a "tcp6" socket so IPv4 clients reach
	// the same listener (R3). It is set only for an unspecified IPv6 address
	// that is not paired with an explicit IPv4 wildcard in BIND_ADDRESS: two
	// wildcard sockets on one port collide (EADDRINUSE), so an operator who
	// lists both families gets one socket per family.
	DualStack bool
}

// bindEntry is one classified BIND_ADDRESS entry.
type bindEntry struct {
	network string // net.Listen network string
	host    string // address without brackets; "" for an empty entry
	ip      net.IP // nil for an empty entry or a hostname
}

// classifyBind classifies one BIND_ADDRESS entry. An IPv6 literal may be
// written with or without brackets ("::1" or "[::1]"). An entry that carries
// its own port is refused: the ports come from HTTP_PORT and HTTPS_PORT, and
// "127.0.0.1:80" would otherwise be taken for a hostname and fail at bind time
// with a confusing message.
func classifyBind(bind string) (bindEntry, error) {
	bind = strings.TrimSpace(bind)
	if bind == "" {
		return bindEntry{network: "tcp"}, nil
	}
	host := bind
	if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
		host = host[1 : len(host)-1]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		if strings.Contains(bind, ":") {
			return bindEntry{}, fmt.Errorf(
				"BIND_ADDRESS: %q contains a port; ports come from HTTP_PORT and HTTPS_PORT", bind)
		}
		return bindEntry{network: "tcp", host: host}, nil
	}
	network := "tcp4"
	if ip.To4() == nil {
		network = "tcp6"
	}
	return bindEntry{network: network, host: host, ip: ip}, nil
}

// listenerSpecs builds the listeners to bind from the HTTP configuration (R2,
// R3). Each BIND_ADDRESS entry yields one plain listener and, when a
// certificate pair is configured, one TLS listener on HTTPS_PORT. Every entry
// is trimmed and may be empty, which means all interfaces.
func listenerSpecs(cfg HTTPConfig) ([]listenerSpec, error) {
	binds := cfg.BindAddresses()
	entries := make([]bindEntry, 0, len(binds))
	for _, bind := range binds {
		e, err := classifyBind(bind)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}

	// An explicit IPv4 wildcard means the IPv6 socket must stay single-family;
	// see listenerSpec.DualStack.
	ipv4Wildcard := false
	for _, e := range entries {
		if e.ip != nil && e.ip.To4() != nil && e.ip.IsUnspecified() {
			ipv4Wildcard = true
		}
	}

	tls := cfg.TLS || (cfg.CertFile != "" && cfg.KeyFile != "")
	type portSpec struct {
		name, port string
		tls        bool
	}
	ports := []portSpec{{"HTTP_PORT", cfg.Port, false}}
	if tls {
		ports = append(ports, portSpec{"HTTPS_PORT", cfg.TLSPort, true})
	}

	specs := make([]listenerSpec, 0, len(entries)*len(ports))
	seen := map[string]bool{}
	for _, e := range entries {
		for _, p := range ports {
			if p.port == "" {
				return nil, fmt.Errorf("%s: must not be empty", p.name)
			}
			spec := listenerSpec{
				Network: e.network,
				Addr:    listenAddress(e.host, p.port),
				TLS:     p.tls,
				DualStack: !ipv4Wildcard && e.network == "tcp6" && e.ip != nil &&
					e.ip.IsUnspecified(),
			}
			// Two listeners on one address make the second bind fail with
			// EADDRINUSE; the usual cause is HTTP_PORT == HTTPS_PORT.
			key := spec.Network + " " + spec.Addr
			if seen[key] {
				return nil, fmt.Errorf(
					"cannot listen twice on %s (%s): check HTTP_PORT and HTTPS_PORT",
					spec.Addr, spec.Network)
			}
			seen[key] = true
			specs = append(specs, spec)
		}
	}
	return specs, nil
}

// listeners returns the listeners this server should bind.
func (s *server) listeners() ([]listenerSpec, error) {
	return listenerSpecs(s.cfg.HTTP)
}

// bindListener opens the socket for one spec. The only socket option set here
// is the dual-stack behaviour; everything else uses the net package defaults.
func bindListener(ctx context.Context, spec listenerSpec) (net.Listener, error) {
	lc := net.ListenConfig{}
	if spec.DualStack {
		lc.Control = func(network, address string, c syscall.RawConn) error {
			var serr error
			if err := c.Control(func(fd uintptr) {
				serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 0)
			}); err != nil {
				return err
			}
			return serr
		}
	}
	return lc.Listen(ctx, spec.Network, spec.Addr)
}

// newHTTPServer builds the http.Server for one listener. The timeouts are the
// slowloris and streaming bounds of R4: request headers must arrive within 10s,
// an idle keep-alive connection is dropped after 120s, and reads and writes are
// unbounded because uploads and downloads stream for as long as the app needs.
func newHTTPServer(handler http.Handler, onShutdown ...func()) *http.Server {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		ReadTimeout:       0,
		WriteTimeout:      0,
		MaxHeaderBytes:    1 << 20,
	}
	for _, fn := range onShutdown {
		srv.RegisterOnShutdown(fn)
	}
	return srv
}

// tlsConfig builds the HTTPS configuration shared by every TLS listener, or
// nil when no certificate pair is configured. The certificate is served through
// GetCertificate rather than Certificates so M5-06 can replace it in place when
// ACME issues a new one, without rebuilding the listeners: net/http's ServeTLS
// clones the config, GetCertificate does not.
func tlsConfig(certFile, keyFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" {
		return nil, nil
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
		// CurvePreferences keeps Go's defaults; TLS 1.2 is the floor because
		// older versions are not acceptable for a public server.
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return &cert, nil
		},
	}, nil
}

// serve runs srv on l, wrapping the listener in TLS when tlsConf is set. It
// returns nil when the listener was shut down. Cancelling ctx unbinds the
// socket even if Serve is still blocked.
func serve(ctx context.Context, lg *slog.Logger, srv *http.Server, l net.Listener, tlsConf *tls.Config) error {
	if tlsConf != nil {
		l = tls.NewListener(l, tlsConf)
	}
	addr := l.Addr().String()
	if ctx != nil {
		go func() {
			<-ctx.Done()
			_ = l.Close()
		}()
	}
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		// A socket closed under us during shutdown is not a failure.
		if ctx != nil && ctx.Err() != nil {
			return nil
		}
		lg.Error("listener stopped", "addr", addr, "error", err)
		return err
	}
	return nil
}

// hijackTracker records the connections a listener handed to a hijacking
// handler (the capnp websocket on /_capnp-api). http.Server.Shutdown neither
// closes nor waits for those, so shutdown closes them explicitly instead of
// waiting out the grace period or exiting with live websockets.
type hijackTracker struct {
	mu    sync.Mutex
	conns map[net.Conn]bool
}

func (h *hijackTracker) connState(c net.Conn, state http.ConnState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch state {
	case http.StateHijacked:
		if h.conns == nil {
			h.conns = map[net.Conn]bool{}
		}
		h.conns[c] = true
	case http.StateClosed:
		delete(h.conns, c)
	}
}

// closeAll closes every hijacked connection and returns how many there were.
func (h *hijackTracker) closeAll() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.conns {
		_ = c.Close()
	}
	n := len(h.conns)
	h.conns = nil
	return n
}

// shutdownGrace bounds one graceful shutdown: how long in-flight requests may
// keep running after the signal (R5).
const shutdownGrace = 30 * time.Second

// awaitShutdown waits for SIGINT/SIGTERM and then drains the servers: each
// http.Server.Shutdown stops accepting connections and waits for the requests
// in flight, up to shutdownGrace, after which hijacked connections are closed.
// A second signal aborts the drain and closes the connections immediately.
//
// SIGHUP is not a shutdown. Configuration is read at startup (M3-07a), so a
// change to a stored setting applies on the next start; the admin settings page
// marks the settings that need one. A reload is not implemented here.
func awaitShutdown(lg *slog.Logger, sigs <-chan os.Signal, servers []*http.Server, hijacked *hijackTracker) error {
	for {
		sig, ok := <-sigs
		if !ok {
			return nil
		}
		if sig == syscall.SIGHUP {
			lg.Warn("ignoring SIGHUP: configuration is read at startup, so restart to apply a stored setting")
			continue
		}
		lg.Info("shutting down", "signal", sig.String())
		break
	}

	// A second signal while the drain runs closes the connections at once.
	abort := make(chan struct{})
	go func() {
		if _, ok := <-sigs; ok {
			close(abort)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := shutdownAll(ctx, servers)
		done <- err
	}()
	var err error
	select {
	case <-abort:
		lg.Warn("second signal: closing connections without draining")
		for _, s := range servers {
			_ = s.Close()
		}
	case err = <-done:
		if err != nil {
			lg.Warn("graceful shutdown incomplete", "error", err)
		}
	}
	if n := hijacked.closeAll(); n > 0 {
		lg.Info("closed hijacked connections", "count", n)
	}
	return nil
}

// shutdownAll shuts every server down in parallel against one deadline, so the
// grace period is not multiplied by the number of listeners.
func shutdownAll(ctx context.Context, servers []*http.Server) error {
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
	)
	for _, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Shutdown(ctx); err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return first
}
