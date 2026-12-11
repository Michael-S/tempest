# M5-01 - Listener refactor and bind addresses

Milestone: M5 - Deployment and operations
Plan item: M5.1
Depends on: nothing (M0-07 adds `externalRequest`)
Blocks: M5-02, M5-06
Size: 2 days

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
   `/health` if `M5-08` adds one, and must preserve the query string (it does).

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
