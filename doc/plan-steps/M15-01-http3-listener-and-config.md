# M15-01 - Add an opt-in HTTP/3 (QUIC) listener

Milestone: M15 - HTTP/3 and QUIC support
Plan item: M15.1 (HTTP/3 listener, settings and lifecycle)
Depends on: nothing
Blocks: M15-02
Size: 1.5-2 days
Status: implemented

## Context

Tempest serves HTTPS over TCP with HTTP/2 and HTTP/1.1 via Go's `net/http`.
The TLS config advertises ALPN `["h2", "http/1.1"]` (`tlsConfig` in
`internal/server/main/listeners.go:189-206`, and `Manager.TLSConfig` in
`internal/server/tls/certmanager.go:142-148`); a plaintext listener on
`HTTP_PORT` serves HTTP/1.1 only. There is no HTTP/3 or QUIC support and no
`quic-go` dependency (`go.mod` declares `go 1.27.5`; `golang.org/x/net` is the
closest networking dependency and is indirect).

The listener lifecycle lives in `internal/server/main/listeners.go`:

- `listenerSpec` (`:26-41`) describes one TCP listener (`Network`, `Addr`,
  `TLS`, `DualStack`); `classifyBind` (`:55-77`) classifies a `BIND_ADDRESS`
  entry as `tcp`, `tcp4` or `tcp6`; `listenerSpecs` (`:83-140`) expands every
  bind entry into one plain HTTP listener and, when TLS is configured, one
  HTTPS listener on `HTTPS_PORT`, rejecting duplicate `network + address`
  pairs.
- `bindListener` (`:149-163`) opens the socket with `net.ListenConfig`,
  clearing `IPV6_V6ONLY` for a dual-stack unspecified IPv6 bind.
- `newHTTPServer` (`:169-182`) builds the `*http.Server` with
  `ReadHeaderTimeout: 10s`, `IdleTimeout: 120s`, unlimited read/write timeouts
  and `MaxHeaderBytes: 1<<20`; it registers `onShutdown` callbacks through
  `RegisterOnShutdown` (the server passes `srv.closeEventStreams`).
- `serve` (`:211-231`) wraps the listener in `tls.NewListener` when a TLS
  config is given and calls `srv.Serve`.
- `hijackTracker` (`:237-266`) tracks connections hijacked by the capnp
  websocket so shutdown can close them.
- `awaitShutdown` (`:280-325`) handles SIGINT/SIGTERM/SIGHUP, drains every
  `*http.Server` in parallel against `shutdownGrace` (30 s) via `shutdownAll`
  (`:329-350`), aborts on a second signal, and then closes hijacked
  connections. SIGHUP is ignored (configuration is read at startup).

`internal/server/main/main.go:103-146` wires it together: `srv.listeners()`,
`bindListener`, `newHTTPServer(handler, srv.closeEventStreams)`, a goroutine
per listener calling `serve`, and `logging.Panic` if a listener dies for a
reason other than shutdown. `configureTLS` (`certs.go:44-64`) builds the
shared `*tls.Config` (explicit `HTTPS_CERT_FILE`/`HTTPS_KEY_FILE` pair or a
`certtls.Manager` whose `GetCertificate` serves stored/ACME certificates) and
returns it; `main.go` sets `cfg.HTTP.TLS = tlsConf != nil` so
`listenerSpecs` knows whether HTTPS listeners should exist.

Configuration plumbing:

- `HTTPConfig` (`config.go:44-58`) carries `Port`, `TLSPort`, `TLS`,
  `DefaultTLS`, `TrustProxy`, etc.; `HTTPConfigFromSettings`
  (`config.go:240-271`) fills it from a `settings.Source`.
- Admin settings are entries in the `adminSettings` list in
  `capnp/settings.capnp:29` (a `List(Setting)`; there are no field ordinals to
  allocate, entries are appended as new list items). `make build` regenerates
  the gitignored `capnp/settings/settings.capnp.go`,
  `internal/server/settings` reads every entry from the generated schema, and
  `restartRequiredSettings` (`internal/server/settings/store.go:205-211`)
  marks settings that only take effect on the next start.
- `doc/configure.md` (the "All settings" table around `:40-50`) and
  `env.sh.example` document every setting; `./scripts/doc-check.sh` fails if a
  schema setting has no `doc/configure.md` row.

Existing listener tests live in `internal/server/main/listeners_test.go`
(`TestListenerSpecs` around `:37`, `TestTLSConfig` `:220`,
`TestServeTLS` `:244`, `TestGracefulShutdownDrains` `:292`,
`TestHijackTracker` `:276`); `awaitShutdown` is called directly in three
tests around `:328-388`.

Line numbers are as of commit `100c495` (2026-12-23).

## Goal

When `HTTP3_ENABLED` is true and an HTTPS listener is configured, Tempest
also binds a QUIC/UDP listener on the same addresses and the same numeric
port as `HTTPS_PORT` and serves the existing HTTP handler over HTTP/3. With
the setting false (the default), every listener, log line, header and test
behaviour is unchanged. The HTTP/3 server gets the same TLS certificate
through the shared `GetCertificate` (so ACME/self-signed certificate rotation
needs no restart), joins the existing graceful-shutdown and fatal-listener
logic, and is controlled by an admin setting documented in
`doc/configure.md` and `env.sh.example`.

## Requirements

R1. Add the `github.com/quic-go/quic-go` module as a direct dependency of
   `go.mod` at a pinned release that supports the repository's Go toolchain
   (`go 1.27.5` today). Use only its `quic` and `http3` packages. Do not add
   any other new dependency. If no current release supports the toolchain,
   stop and record the blocker in `design_choices.md` rather than downgrading
   Go or vendoring the library.

R2. Add a boolean admin setting `HTTP3_ENABLED`, default `false`, to
   `capnp/settings.capnp` (append an entry to the `adminSettings` list; do not
   reorder existing entries) with a comment explaining that it adds a
   QUIC/UDP listener on `HTTPS_PORT`, requires HTTPS, is a public UDP port, and
   takes effect on restart. In the same change:
   - add `"HTTP3_ENABLED": true` to `restartRequiredSettings` in
     `internal/server/settings/store.go`;
   - add `HTTP3 bool` to `HTTPConfig` in `internal/server/main/config.go` and
     populate it from `src.GetBool("HTTP3_ENABLED")` in
     `HTTPConfigFromSettings`;
   - add a row to the `doc/configure.md` settings table (`HTTP3_ENABLED`,
     bool, `false`, restart `yes`, notes describing the UDP listener, the
     shared `HTTPS_PORT`, firewall requirement, and that WebSocket
     `/_capnp-api` still uses TCP);
   - add a commented default line to `env.sh.example` beside the other
     networking settings.

R3. Extend `listenerSpec` in `internal/server/main/listeners.go` to describe
   the transport as well as the address (for example a `Transport` field or
   `UDP bool`, plus the `net.Listen`/`ListenPacket` network strings `udp`,
   `udp4`, `udp6`). `listenerSpecs` keeps its existing TCP output byte-for-byte
   when `cfg.HTTP3` is false. When `cfg.HTTP3` is true:
   - for every `BIND_ADDRESS` entry that already yields an HTTPS TCP listener,
     also emit one UDP listener on the same host and `TLSPort`;
   - use the same address-family classification as `classifyBind` (`udp4`
     for an IPv4 literal, `udp6` for an IPv6 literal, `udp` for an empty
     entry or hostname) and the same dual-stack rule (`IPV6_V6ONLY=0` for an
     unspecified IPv6 address unless an explicit IPv4 wildcard is also
     present);
   - do not treat the UDP socket on `HTTPS_PORT` as a collision with the TCP
     HTTPS listener: the duplicate-address check is per transport. Keep the
     existing rejection of two TCP listeners on one address
     (`HTTP_PORT == HTTPS_PORT`).
   When `cfg.HTTP3` is true but no HTTPS listener exists (`tlsConf == nil`,
   i.e. `cfg.TLS` false and no cert files), log one warning at startup
   ("HTTP3_ENABLED requires HTTPS; not binding UDP listeners") and bind no
   UDP listeners; do not fail startup. Implement this check where the TLS
   availability is known (`main.go` and/or a helper in `listeners.go` that
   takes whether TLS is configured), and cover it with a test.

R4. Give the HTTP/3 server a TLS config derived for QUIC: clone the shared
   TLS config from `configureTLS`/`certtls.Manager.TLSConfig` (never mutate
   the shared config, which serves the TCP HTTPS listeners), set
   `NextProtos: []string{"h3"}`, keep `MinVersion: tls.VersionTLS12` and the
   same `GetCertificate` closure so certificate rotation and ACME updates are
   observed without rebuilding the server. QUIC negotiates TLS 1.3 regardless
   of the floor. Add a named helper (for example
   `http3TLSConfig(base *tls.Config) *tls.Config`) in `listeners.go` and test
   that it preserves `GetCertificate`, does not modify `base.NextProtos`, and
   advertises only `h3`.

R5. Bind and serve HTTP/3:

   - Add a UDP bind helper (for example `bindUDPListener(ctx, spec)`
     mirroring `bindListener`) using `net.ListenConfig.ListenPacket` (or the
     pinned quic-go API's UDP entry point) with the same dual-stack socket
     option as `bindListener`.
   - Build one `*http3.Server` per UDP spec in `main.go` using the same
     `handler := srv.Handler()` as the TCP servers, the R4 TLS config,
     `MaxHeaderBytes: 1<<20`, and the library's idle-timeout knob set to
     120 s (matching `http.Server.IdleTimeout`; confirm the exact field name
     against the pinned version with
     `go doc github.com/quic-go/quic-go/http3.Server` before coding).
     Whatever request-header/stream bounds the pinned `http3.Server` cannot
     express are documented in a comment beside the constructor, noting what
     protects against slow headers over QUIC.
   - Serve each QUIC server in its own goroutine, logging the same
     `Listening` message with an extra transport indicator and `tls=true`; a
     non-shutdown serve error remains fatal (`logging.Panic`), matching the
     TCP listeners. Register the listen log only after the bind succeeds.
   - Do not pass QUIC connections to `hijackTracker`/`ConnState`; HTTP/3 has
     no hijacked connections.

R6. Wire HTTP/3 servers into graceful shutdown. Introduce a small drainer
   abstraction (for example `type drainServer interface { Shutdown(context.Context) error; Close() error }`,
   which `*http.Server` already satisfies) and pass both TCP and QUIC
   servers to `awaitShutdown`/`shutdownAll` so they drain in parallel against
   the single 30 s `shutdownGrace` deadline, and a second signal aborts and
   closes both kinds immediately. Make sure `closeEventStreams` runs when the
   QUIC servers begin shutting down as well (it is idempotent via
   `eventsCloseOnce` in `server.go:1384-1389`; call it from the HTTP/3
   shutdown path or pass it as an `onShutdown` hook of the QUIC wrapper).
   Update the existing `awaitShutdown` call sites in `listeners_test.go`.
   Existing TCP behavior (SIGHUP ignored, hijacked connections closed after
   drain) stays unchanged.

R7. Tests (new `internal/server/main/listeners_http3_test.go` plus existing
   files where natural):

   - `TestHTTP3ListenerSpecs`: `HTTP3=false` yields the exact pre-change TCP
     specs; `HTTP3=true` adds one UDP spec per HTTPS bind on `HTTPS_PORT`
     with the right family and address, leaves the plain HTTP listener
     without a UDP pair, handles multiple `BIND_ADDRESS` entries, keeps
     dual-stack semantics, and still rejects `HTTP_PORT == HTTPS_PORT`.
   - `TestHTTP3RequiresTLS`: `HTTP3=true` with TLS off produces no UDP specs
     and logs a warning (assert via the returned specs and a captured logger
     if the helper has one; do not assert exact log wording beyond the
     warning being emitted).
   - `TestHTTP3TLSConfig`: cloned config has `NextProtos == []string{"h3"}`,
     `GetCertificate` still returns the certificate, and the base config is
     untouched.
   - `TestBindUDPListener`: binds an ephemeral `127.0.0.1:0` UDP socket and
     closes it; on an IPv6 host also covers an unspecified `::` bind with
     the dual-stack flag when available.
   - `TestHTTP3GracefulShutdown`: a real `http3.Server` serving a handler
     that holds a request (or an SSE-like stream that waits on the closed
     event-stream hook) returns from `awaitShutdown` promptly once the stream
     sees the shutdown signal, and a second signal closes it immediately.
   - `TestHTTP3Setting`: in the settings package/config tests, assert the
     schema default for `HTTP3_ENABLED` is false, env override to `true` is
     read into `HTTPConfig.HTTP3`, and the setting is in
     `restartRequiredSettings`.

R8. Documentation updates called out in R2 land in the same commit. Do not
   update `doc/plan-steps/` in this commit; the plan-doc commit is separate
   per the repository convention.

## Design

Keep the UDP listener as a sibling of the TCP listener, not a replacement:

```go
type drainServer interface {
    Shutdown(context.Context) error
    Close() error
}

// in listenerSpecs, for each HTTPS portSpec, when cfg.HTTP3:
//   append the existing TCP spec (Transport tcp) and a UDP spec
//   (Transport udp, same Addr, TLS true, same DualStack rule)
```

`main.go` builds `[]drainServer` from the TCP `*http.Server`s and the QUIC
servers and passes it to `awaitShutdown`. For the QUIC `http3.Server`, wrap
it so `Shutdown` invokes `srv.closeEventStreams` once (safe via `sync.Once`)
and then `Shutdown(ctx)`; `Close` delegates to the library's immediate close.
A server whose `Serve`/`Listen` returns `http.ErrServerClosed` (or the
library's equivalent) during cancellation is not a failure, mirroring
`serve`'s ctx check.

The handler stays `srv.Handler()` — no HTTP/3-specific router. M15-02 owns
making every handler and middleware behave correctly over HTTP/3 and adding
`Alt-Svc`; this step only needs the listener, TLS, setting and shutdown to
exist and be testable with a tiny handler.

QUIC requires TLS 1.3 and its own ALPN token, so the `h3` clone must be
separate from the `["h2", "http/1.1"]` config. Use `base.Clone()` before
touching `NextProtos`; do not reuse a config after passing it to a listener.

## Steps

1. Verify toolchain compatibility and pin `github.com/quic-go/quic-go`; run
   `go doc github.com/quic-go/quic-go/http3.Server` and note the exact
   listen/serve and config field names you will use.
2. Add the `HTTP3_ENABLED` schema entry, regenerate with `make build`, wire
   it into `settings/store.go`, `HTTPConfig`, `HTTPConfigFromSettings`,
   `doc/configure.md`, `env.sh.example`.
3. Extend `listenerSpec`/`listenerSpecs`, add the UDP bind helper and the
   `http3TLSConfig` helper in `listeners.go`.
4. Add the HTTP/3 server constructor(s) and the `drainServer` shutdown
   plumbing in `listeners.go`; wire them in `main.go` with logging and fatal
   error handling.
5. Write the R7 tests; run the focused package tests, then `./scripts/run-tests.sh`.
6. Update docs if any behavior detail differed from R2/R5 (record any
   deviation in the step's Implementation notes at completion).

## Tests

- `TestHTTP3ListenerSpecs` (new, `listeners_http3_test.go`)
- `TestHTTP3RequiresTLS` (new, `listeners_http3_test.go`)
- `TestHTTP3TLSConfig` (new, `listeners_http3_test.go`)
- `TestBindUDPListener` (new, `listeners_http3_test.go`)
- `TestHTTP3GracefulShutdown` (new, `listeners_http3_test.go`)
- `TestHTTP3Setting` (new or extended in `internal/server/main/config_test.go` and the settings tests)
- Existing `TestListenerSpecs`, `TestTLSConfig`, `TestServeTLS`,
  `TestGracefulShutdownDrains`, `TestHijackTracker` continue to pass.

## Legacy import parity

No database schema change and no change to the meaning of any stored column;
the new setting lives only in `capnp/settings.capnp` (not in SQLite), so
`internal/server/database/legacy/import.go` and the `M7-05a` parity table need
no new mapping. State this explicitly in the completion notes.

## Definition of done

```sh
go test ./internal/server/main -run 'TestHTTP3|TestBindUDP|TestListenerSpecs|TestTLSConfig|TestServeTLS|TestGracefulShutdownDrains|TestHijackTracker' -count=1
go test ./internal/server/settings ./internal/server/main -run 'TestHTTP3Setting' -count=1
./scripts/run-tests.sh -count=1
make build
./scripts/doc-check.sh
make check
```

- `go.mod`/`go.sum` contain the pinned quic-go dependency.
- `HTTP3_ENABLED` appears in the schema, `doc/configure.md` and
  `env.sh.example`, and `./scripts/doc-check.sh` passes.
- With `HTTP3_ENABLED=false` all existing listener tests pass unchanged.
- A manual smoke check (`HTTP3_ENABLED=true`, a TLS cert, `go run`/built
  binary) logs one extra UDP listener on `HTTPS_PORT` and a QUIC client
  completes a request; note if this was not run.
- `make check` may exceed the default Go test timeout on this host; run it
  with `GOFLAGS=-timeout=30m` if needed and report the real exit status.

## Pitfalls

- `http3.Server` API changed across quic-go releases (serve entry points,
  config fields, `Close`/`Shutdown` signatures). Read `go doc` for the pinned
  version before writing helpers; do not code from memory.
- The UDP socket uses the same numeric port as `HTTPS_PORT` but a separate
  transport; do not include UDP specs in the TCP duplicate-address set or a
  normal HTTPS + HTTP/3 configuration fails as "cannot listen twice".
- HTTP/3 only exists over TLS. `HTTP3_ENABLED=true` without a certificate
  pair/manager must warn and skip, not panic and not stop plain HTTP from
  serving.
- Never mutate the shared `tls.Config` given to TCP listeners; clone it for
  `h3`. Reusing a used `tls.Config` or its `GetCertificate` state across
  listeners is fine only because the function is concurrency-safe; the ALPN
  list itself must differ per listener.
- `hijackTracker` only receives `http.Server.ConnState` events; there is no
  hijacking on QUIC. Do not try to register QUIC connections with it.
- Call `closeEventStreams` on the QUIC shutdown path too, or an open
  `/shell/api/events` SSE tab over HTTP/3 will hold the 30 s grace period.
  It uses `sync.Once`, so calling it twice is safe.
- Do not change `newHTTPServer`'s existing timeouts for TCP listeners.
- Keep generated `*.capnp.go` files out of the commit (gitignored); run
  `make build` to regenerate them locally.

## Implementation notes

Implemented on `step/M15-01-http3-listener` (2026-12-23).

- Dependency: `github.com/quic-go/quic-go v0.67.0` is a direct dependency in
  `go.mod` (its `go.mod` declares `go 1.26.0`, which the repository's
  `go 1.27.5` toolchain supports; no Go downgrade or vendoring was needed).
  `github.com/quic-go/qpack` appears only as an indirect entry. The code
  imports only `github.com/quic-go/quic-go/http3` (no `quic` import is needed;
  its types appear only through `http3.Transport` in the test client).
- API used from the pinned release: `http3.Server{Handler, TLSConfig,
  MaxHeaderBytes, ReadHeaderTimeout, IdleTimeout}`, `Serve(net.PacketConn)`,
  `Shutdown(context.Context) error`, `Close() error`, and the
  `http3.NextProtoH3` (`"h3"`) constant.
- R2: `HTTP3_ENABLED` is appended as the last `adminSettings` entry in
  `capnp/settings.capnp`; `restartRequiredSettings` has `"HTTP3_ENABLED": true`;
  `HTTPConfig` gained `HTTP3 bool`, filled from `src.GetBool("HTTP3_ENABLED")`
  in `HTTPConfigFromSettings`; `doc/configure.md` has the settings row and
  `env.sh.example` has the commented default line.
- R3: `listenerSpec` gained `UDP bool` (the TCP fields are unchanged, so the
  existing `TestListenerSpecs` literals still match). For a UDP spec `Network`
  holds `udp`/`udp4`/`udp6` and the socket is opened with
  `net.ListenConfig.ListenPacket`; TCP specs keep `tcp`/`tcp4`/`tcp6` and
  `bindListener`. `listenerSpecs` emits one UDP spec per HTTPS bind when
  `cfg.HTTP3` is true, with the same `DualStack` rule; the duplicate-address
  key includes the network, so UDP and TCP on `HTTPS_PORT` do not collide while
  `HTTP_PORT == HTTPS_PORT` is still rejected. `warnHTTP3WithoutTLS(lg, cfg)`
  in `listeners.go` logs the startup warning and `main.go` calls it once after
  `cfg.HTTP.TLS = tlsConf != nil`; no UDP specs are emitted without an HTTPS
  listener either way.
- R4: `http3TLSConfig(base)` clones `base`, sets `NextProtos` to
  `[]string{"h3"}`, and leaves `base` (and its `GetCertificate`) untouched.
- R5: `bindUDPListener(ctx, spec)` mirrors `bindListener` using the shared
  `dualStackControl` socket option. `newHTTP3Server(handler, tlsConf, conn,
  onShutdown...)` builds an `*http3.Server` with `MaxHeaderBytes: 1<<20`,
  `ReadHeaderTimeout: 10s` (matching TCP's slowloris bound; the pinned library
  exposes it) and `IdleTimeout: 120s`, wrapped in `http3Server`. `serveHTTP3`
  mirrors `serve` (context cancellation closes the socket; shutdown closes are
  not errors). `main.go` binds, logs the existing `Listening` message after a
  successful bind with `network` `udp*` and `tls=true`, and panics through
  `logging.Panic("HTTP/3 listener failed", ...)` on a non-shutdown error. QUIC
  connections are not given to `hijackTracker`.
- R6: `drainServer` (`Shutdown(context.Context) error`, `Close() error`) is
  implemented by `*http.Server` and `*http3Server`; `awaitShutdown` and
  `shutdownAll` take `[]drainServer`, so TCP and QUIC listeners drain in
  parallel against the one 30 s `shutdownGrace` and a second signal `Close`s
  both kinds. `http3Server.Shutdown`/`Close` call the `onShutdown` hooks
  (`srv.closeEventStreams`, idempotent via its own `sync.Once`) before the
  library shutdown/close, then close the UDP socket. The three existing
  `awaitShutdown` call sites in `listeners_test.go` now pass `[]drainServer`.
- Tests: `internal/server/main/listeners_http3_test.go` adds
  `TestHTTP3ListenerSpecs`, `TestHTTP3RequiresTLS`, `TestHTTP3TLSConfig`,
  `TestBindUDPListener`, `TestHTTP3GracefulShutdown`; `TestHTTP3Setting` is in
  `internal/server/main/config_test.go` and
  `internal/server/settings/store_test.go`. RED was proven by eight mutations
  (UDP specs disabled, warning disabled, `h3` ALPN not set, UDP family mapped
  wrong, UDP dual-stack dropped, shutdown hook not called, `HTTPConfig.HTTP3`
  hardcoded false, `HTTP3_ENABLED` removed from `restartRequiredSettings`).
- Deviations:
  1. `listenerSpec` uses `UDP bool` with `udp`/`udp4`/`udp6` in `Network`
     instead of the sketch's `Transport` field; `M15-03`'s design snippet was
     corrected to `UDP: true`.
  2. `newHTTP3Server` sets `ReadHeaderTimeout: 10s` as well as the required
     `IdleTimeout: 120s` and `MaxHeaderBytes: 1<<20`; nothing is left
     unexpressed, and the comment beside the constructor records the bounds.
  3. The wrapper closes the UDP `net.PacketConn` in `Shutdown` and `Close`
     because `http3.Server.Serve` does not close a caller-provided socket.
  4. The manual smoke check was not run against an installed layout; it is
     replaced by `TestHTTP3GracefulShutdown`, which performs a real HTTP/3
     request through `bindUDPListener` + `http3TLSConfig` + `newHTTP3Server`
     over a loopback UDP socket with `writeTestCert`'s self-signed cert.
- Legacy import parity: no database schema or column change. `HTTP3_ENABLED`
  lives only in `capnp/settings.capnp` (not in SQLite), so
  `internal/server/database/legacy/import.go` and the `M7-05a` parity table
  are unchanged.
- Series completion: `M15-03` added the end-to-end integration journey,
  certificate-rotation test, config coverage and operator docs; this step's
  listener/TLS/shutdown design needed no change.
