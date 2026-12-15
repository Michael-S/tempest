# M5-01 - Listener refactor and bind addresses

Milestone: M5 - Deployment and operations
Plan item: M5.1
Depends on: nothing (M0-07 adds `externalRequest`)
Blocks: M5-02, M5-06
Size: 2 days
Status: implemented (2026-12-14, commit `012f1da`)

## Context

`internal/server/main/main.go` does:

```go
httpAddr  := listenAddress(cfg.HTTP.BindAddress, cfg.HTTP.Port)
httpsAddr := listenAddress(cfg.HTTP.BindAddress, cfg.HTTP.TLSPort)
http.Handle("/", srv.Handler())
httpSrv := &http.Server{Addr: httpAddr}
go monitorSignals(httpSrv)
if cert && key { l, _ := net.Listen("tcp", httpsAddr); go httpSrv.ServeTLS(l, cert, key) }
checkServerError(httpSrv.ListenAndServe())
```

Problems:

- The HTTP and HTTPS listeners share one `http.Server`. `ServeTLS` and
  `ListenAndServe` both mutate `srv.Addr`/TLS config; closing one closes the
  other. Shutdown is a `Close()` in `monitorSignals`, which aborts in-flight
  requests.
- One bind address only, one port each. `listenAddress` handles bracketed IPv6
  literals (`config.go:36-46`), but there is no dual-stack control: on Linux,
  listening on `::` may or may not accept IPv4 depending on
  `net.ipv6.bindv6only`.
- No `ReadHeaderTimeout`/`IdleTimeout`: slowloris exposure.
- `monitorSignals` returns on the first signal, then `main` returns and defers
  run; there is no graceful drain.

## Goal

Listeners are created explicitly, one `http.Server` per address, IPv4/IPv6
behaviour is deliberate, timeouts are set, and shutdown drains in-flight
requests with a deadline. `BIND_ADDRESS` accepts a comma-separated list.

## Requirements

R1. New `internal/server/main/listeners.go`:

```go
type listenerSpec struct{ Network, Addr string; TLS bool }
func (s *server) listeners() ([]listenerSpec, error)
func serve(ctx context.Context, lg *slog.Logger, srv *http.Server, l net.Listener, tlsConf *tls.Config) error
```

R2. `BIND_ADDRESS` is split on commas; each entry is trimmed and may be empty
   (meaning `:port`). Each entry yields one plain listener and, if TLS is
   configured, one TLS listener. Log every bound address with its family.
R3. Dual stack: when binding `::` or an unspecified IPv6 address, set
   `IPV6_V6ONLY=0` via `net.ListenConfig.Control` so IPv4 clients work, unless
   the operator lists both `0.0.0.0` and `::` explicitly (then keep v6only=1 to
   avoid `EADDRINUSE`). Document the rule in a comment.
R4. Timeouts on every `http.Server`: `ReadHeaderTimeout: 10s`,
   `IdleTimeout: 120s`, `ReadTimeout: 0` (streaming uploads must not be cut),
   `WriteTimeout: 0` (streaming downloads), `MaxHeaderBytes: 1<<20`.
R5. Graceful shutdown: on SIGINT/SIGTERM, `Shutdown(ctx)` with a 30s deadline
   across all servers, then `srv.Release()` (containers) and exit 0. Second
   signal -> immediate `Close()`.
R6. `TLSConfig`: minimum TLS 1.2, `NextProtos: ["h2","http/1.1"]`,
   `CurvePreferences` default, and `GetCertificate` (not `Certificates`) so
   `M5-06` can hot-reload ACME certs without a restart.
R7. The redirect from HTTP to HTTPS (`server.go:111-118` as of M0-02;
   `:108-115` on `54663de`) must not redirect
   `/health` (added by `M5-05a`), and must preserve the query string (it does).

## Design

```go
lc := net.ListenConfig{Control: func(network, address string, c syscall.RawConn) error {
    var serr error
    c.Control(func(fd uintptr) {
        if strings.HasPrefix(network, "tcp6") && dualStack {
            serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 0)
        }
    })
    return serr
}}
```

## Steps

1. `listeners.go` with specs, control, and `serve`.
2. `main.go`: build specs, create servers, run them in an errgroup, graceful
   shutdown.
3. `config.go`: `BindAddresses() []string` helper; keep `BindAddress` for
   compatibility.
4. `make build`.

## Tests

- `TestListenAddressIPv4`, `TestListenAddressIPv6Bracketed`,
  `TestListenAddressHostname` (unit, no sockets).
- `TestBindAddressListParsing` (`"127.0.0.1,::1"` -> two specs).
- `TestDualStackBinding`: bind `::` on a random port, connect over 127.0.0.1
  (skip if the kernel has v6 disabled).
- `TestGracefulShutdownDrains`: start a slow handler, send SIGTERM, assert the
  response completes.
- `TestTimeoutsSet`: assert the server struct fields (cheap regression).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: `BIND_ADDRESS='::' make dev`, then `curl -4` and `curl -6` both work;
  Ctrl-C drains a running upload.

## Pitfalls

- `http.Server.ServeTLS` clones the server's TLS config; using `Certificates`
  means ACME reload needs a restart. Use `GetCertificate`.
- Binding both `0.0.0.0:443` and `[::]:443` with v6only=0 fails with
  `EADDRINUSE`. Detect the combination and set v6only=1.
- `Shutdown` does not wait for hijacked connections (websockets!). Track
  websocket connections (`/_capnp-api`, grain websockets) and close them
  explicitly, or shutdown will hang for the full deadline.
- `monitorSignals` currently closes the server on SIGHUP; SIGHUP should mean
  "reload config" (at least re-read the DB settings, `M3-07`), not shutdown.

## Implementation notes

Implemented 2026-12-14 (commit `012f1da`). New `internal/server/main/listeners.go`
holds everything; `internal/server/main/main.go` builds and runs the listeners,
`internal/server/main/config.go` gained `HTTPConfig.BindAddresses()`,
`internal/server/main/server.go` carved `/health` out of the redirect, and the
`BIND_ADDRESS` comment in `capnp/settings.capnp`, `README.md` and
`env.sh.example` describes the list.

What exists now:

- `listenerSpec{Network, Addr, TLS, DualStack}`. `listenerSpecs(cfg)` is the
  pure builder (no server needed, so it is unit-tested directly) and
  `(s *server) listeners()` is the R1 wrapper. One spec per `BIND_ADDRESS`
  entry per port: entries are split on commas and trimmed, empty means all
  interfaces (`":port"`), IPv6 literals may be bracketed, and an entry that
  carries a port is refused because ports come from `HTTP_PORT`/`HTTPS_PORT`.
  A duplicate plain/TLS address (the usual cause: equal `HTTP_PORT` and
  `HTTPS_PORT`) is refused at startup rather than failing with EADDRINUSE.
- `bindListener` opens one socket, clearing `IPV6_V6ONLY` through
  `net.ListenConfig.Control` only for an unspecified IPv6 address that is not
  paired with an explicit IPv4 wildcard. `serve` wraps the listener in TLS when
  given a config and returns nil on `http.ErrServerClosed`. `tlsConfig` loads
  the pair once, sets TLS 1.2 / `h2`+`http/1.1`, and serves the certificate
  through `GetCertificate`.
- `newHTTPServer` carries the R4 timeouts (10 s header, 120 s idle, unbounded
  reads/writes, 1 MiB headers); `Main` builds one server per spec and passes
  the same handler to each.
- `awaitShutdown` drains on SIGINT/SIGTERM with one 30 s deadline shared by all
  servers, then `Main` returns and `srv.Release()` runs. A second signal closes
  the connections immediately. `hijackTracker` follows `ConnState` and closes
  hijacked connections (the `/_capnp-api` websocket) at the end of the drain:
  `http.Server.Shutdown` neither closes nor waits for them.

Deviations (numbered, as the skill asks):

1. `listenerSpec` gained a `DualStack` field. R1's `{Network, Addr, TLS}` cannot
   express the per-socket `IPV6_V6ONLY` decision, and the `Control` callback
   needs it at bind time.
2. SIGHUP is ignored with a warning ("configuration is read at startup, so
   restart to apply a stored setting") instead of reloading: the user was asked
   whether to log, implement a reload, or keep shutting down; the question timed
   out, so the recommended option (log) was taken. The admin settings page
   already marks restart-required settings (`M3-07a`).
3. R7's `/health` carve-out was implemented although the route arrives with
   `M5-05a` (its R4). The redirect matcher skips `/health`, and
   `TestHealthNotRedirected` asserts both that and that the query string is
   preserved. `M5-05a` now serves `/health` on the plain-HTTP listener (the
   redirect no longer swallows it).
4. The step's `TestListenAddressIPv4`, `TestListenAddressIPv6Bracketed` and
   `TestListenAddressHostname` already exist as one table-driven
   `TestListenAddress` in `config_test.go`; it was extended rather than
   duplicated.
5. `Main` no longer registers the handler on `http.DefaultServeMux`
   (`http.Handle` removed): every `http.Server` gets `Handler` directly.
6. The manual `BIND_ADDRESS='::' make dev` check was not run: `make dev` needs
   sudo and an installed layout, and sudo needs a password here.
   `TestDualStackBinding` binds `[::]` for real and does one IPv4 and one IPv6
   request; `TestGracefulShutdownDrains` asserts a slow in-flight response
   completes after SIGTERM (the Ctrl-C check).

Tests added, `internal/server/main/listeners_test.go`:
`TestBindAddressListParsing`, `TestListenerSpecs`, `TestListenerSpecsErrors`,
`TestDualStackBinding`, `TestTimeoutsSet`, `TestTLSConfig`,
`TestTLSConfigAbsent`, `TestServeTLS`, `TestHijackTracker`,
`TestGracefulShutdownDrains`, `TestSecondSignalClosesImmediately`,
`TestShutdownSignalIgnoredForSIGHUP`, `TestHealthNotRedirected`. RED proven by
mutation for the four guards that decide behaviour: `if false && spec.DualStack`
(IPv4 dial refused), `s.Close()` before `Shutdown` (drain aborts the request),
`&& false` on the second signal (the aborted request then completes), and
dropping `req.URL.Path != "/health"` (301 again).

Post-step line map for `internal/server/main/main.go` (old numbers are
`66942bc`): the `httpAddr`/`httpsAddr` block (28-29) is gone; the listener
region is `handler`/`specs`/`tlsConf` at 64-68, the bind loop at 74-103 and
`awaitShutdown` at 105-107. `backfillOrgMembership` call 39 -> 37,
`srv := newServer` 45 -> 43, `srv.authRegistry.Load` 52 -> 50.

`M5-06` used that seam through `configureTLS` in
`internal/server/main/certs.go`: an explicit certificate pair still goes
through `tlsConfig`, while the certificate manager's `TLSConfig()` sets
`GetCertificate: mgr.GetCertificate` (the listeners share one `tls.Config`
pointer, so a reload needs no rebind). The new `HTTPConfig.TLS` field makes
`listenerSpecs` bind the TLS port when the manager, rather than a cert pair,
is the certificate source.
