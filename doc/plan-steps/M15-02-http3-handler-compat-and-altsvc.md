# M15-02 - Make the HTTP handler chain work over HTTP/3 and advertise Alt-Svc

Milestone: M15 - HTTP/3 and QUIC support
Plan item: M15.2 (handler compatibility and Alt-Svc advertisement)
Depends on: M15-01
Blocks: M15-03
Size: 0.5-1 day
Status: implemented

## Context

M15-01 adds an opt-in HTTP/3 (QUIC) listener that serves the same
`srv.Handler()` as the TCP listeners, plus the `HTTP3_ENABLED` setting, TLS
config and shutdown wiring. This step makes the handler stack behave the same
over HTTP/3 and advertises the HTTP/3 endpoint to browsers.

The handler chain is assembled in one line at
`internal/server/main/server.go:955`:

```go
return s.securityHeaders(
    s.observeInterfaces(
        s.checkExternalHost(
            s.bodyReadDeadline(
                s.rootOriginGate(s.languageOverride(s.dispatchBearerToken(r)))))))
```

Relevant seams in that chain and their HTTP/3 behaviour:

- **Security headers / HSTS** (`securityHeaders`, `headers.go:17-49`) uses
  `s.cfg.HTTP.isHTTPS(req)` (`config.go:116-121`), which treats a request as
  HTTPS when `req.TLS != nil` (or `X-Forwarded-Proto: https` with
  `TRUST_PROXY`). QUIC requests have `req.TLS` set, so HSTS and cookie
  `Secure` flags should work; this needs a test, not a code change. The same
  function is the natural place for `Alt-Svc`. It already documents the
  pattern that a handler setting the same header later overrides the default.
- **Cap'n Proto WebSocket** (`/_capnp-api`, `server.go:679-...`): the handler
  authenticates/creates the session, then upgrades with `gobwas/ws`
  (`http.Hijacker`) and `capnplimit.UpgradeWebsocketHTTP`
  (`internal/common/capnplimit/websocket.go:155-171`). HTTP/3's
  `ResponseWriter` does not implement `http.Hijacker`; the upgrade fails and
  the handler currently just logs "Failed to upgrade http connection" and
  returns. Browsers open WebSocket connections over TCP (HTTP/1.1 or HTTP/2),
  not over HTTP/3, so the normal shell keeps working on the TCP listeners;
  an explicit HTTP/3 upgrade request deserves a clear client error instead of
  a logged-and-dropped connection. The check should happen before
  `shellSessionForRequest` so a rejected request cannot mint a guest session
  or write a cookie.
- **SSE event stream** (`handleShellEvents`,
  `shell_bridge_powerbox.go:236-280`) requires `http.Flusher`, writes
  immediately with `Flush()`, and exits on `req.Context().Done()` or
  `s.eventStreamsClosed` (`server.go:247-251`, closed by
  `closeEventStreams` at `server.go:1384-1389`). It must keep streaming over
  HTTP/3 and terminate promptly on shutdown.
- **Body read deadline** (`bodyReadDeadline`, `bodytimeout.go:109-127`, and
  `setBodyReadDeadline` `:138-...`) uses
  `http.NewResponseController(w).SetReadDeadline`. The middleware already
  ignores `http.ErrNotSupported` (as `httptest.ResponseRecorder` exercises),
  but the HTTP/3 response writer likely does not support setting read
  deadlines. Verify what happens over real HTTP/3 (no panic, debug log only,
  handlers still enforce their own `MaxBytesReader`/size caps) and decide the
  bound for slow request bodies over QUIC; do not pretend a deadline was set
  when it was not. Record the finding in the code comment beside the existing
  `ErrNotSupported` branch and in the M15-03 operator docs.
- **Interface-cost wrapper** (`interfaceResponseWriter`,
  `interfacemetrics.go:332-362`) embeds `http.ResponseWriter`, adds `Unwrap`,
  `Flush` (forwards to `http.Flusher` when present) and `Hijack` (always
  present on the wrapper; delegates or returns an error). Verify `Flush`,
  `Unwrap` and `Hijack` behaviour with a real HTTP/3 response writer: SSE
  must flush, `Hijack` must return an error not panic, and the wrapper must
  not hide a capability the HTTP/3 writer does provide.
- **API-token Set-Cookie stripper** (`stripSetCookieWriter`,
  `apitoken.go:335-372`) forwards `Flush`/`Hijack` and implements `Unwrap`.
  Check it over HTTP/3 (token-host route): headers commit correctly, `Flush`
  works, `Hijack` returns the existing error.
- **Origin/Host gates and scheme**: `allowedCapnpOrigin` (used at
  `server.go:686`), `rootOriginGate` and `checkExternalHost` see the same
  `Host`, `Origin`, `TLS` and `RemoteAddr` values over HTTP/3 (`RemoteAddr`
  is set by quic-go as `host:port`); cover one rejection and one accepted
  request in the HTTP/3 tests. Rate limiting and session audit rows read
  `RemoteAddr` via `SplitHostPort` (`anonymous.go:59-66`, `sessions.go:157`),
  so confirm a session row records a usable address.

`doc/tls.md:169-190` documents the reverse-proxy mode and notes WebSocket
upgrades on `/_capnp-api`; keep it accurate.

Line numbers are as of commit `100c495` (2026-12-23).

## Goal

A browser or client connecting to the HTTP/3 listener gets the same
application behaviour as over HTTPS/h2 except for the one thing HTTP/3
cannot do (a hijacked WebSocket), which fails with a clear 4xx before any
side effects. HTTPS responses on a direct TLS connection advertise the HTTP/3
endpoint with `Alt-Svc` only while HTTP/3 is enabled. SSE streams, security
headers, cookies, Origin/Host gates, request body limits and response-writer
wrappers are all exercised over real HTTP/3 in tests.

## Requirements

R1. `Alt-Svc` advertisement in `securityHeaders` (`headers.go`):

   - When `s.cfg.HTTP.HTTP3` is true and the request reached Tempest over a
     real TLS connection (`req.TLS != nil`), set
     `Alt-Svc: h3=":<HTTPS_PORT>"; ma=86400` (for example
     `h3=":443"; ma=86400`). Set it before `next.ServeHTTP` as a default, like
     the other headers, so a handler can override it.
   - Gate on `req.TLS != nil`, not on `isHTTPS(req)`: with `TRUST_PROXY=true`,
     `X-Forwarded-Proto: https` means a proxy terminated TLS and owns HTTP/3
     discovery; the proxy, not Tempest's local response, must advertise its
     own `Alt-Svc`. Plain HTTP responses never carry it.
   - If `HTTPS_PORT` is not a numeric port (`strconv.Atoi` fails, or is out of
     `1-65535`), omit the header rather than emit an invalid value, and log a
     warning once at startup (or document that `listenerSpecs` would have
     failed to bind first; pick one and test it).
   - When `HTTP3_ENABLED` is false the header is absent on every response.

R2. Reject WebSocket upgrade attempts over HTTP/3 with a clear error: at the
   start of the `/_capnp-api` handler (`server.go:679`), before the Origin
   check and before `shellSessionForRequest`, return
   `http.Error(w, "the capnp API websocket requires HTTP/1.1 or HTTP/2 over TCP; do not use HTTP/3 for /_capnp-api", http.StatusBadRequest)`
   when `req.ProtoMajor >= 3`. Do not attempt the upgrade, log an error, mint
   a guest session, or write a `Set-Cookie`. Keep the HTTP/1.1 and HTTP/2
   listener behaviour unchanged (browsers use TCP for WebSocket; document this
   in the handler comment). Do not implement WebTransport.

R3. Verify and fix wrapper/middleware behaviour over HTTP/3 with real
   requests (not just `ResponseRecorder`):

   - `interfaceResponseWriter` and `stripSetCookieWriter` preserve `Flush`,
     `Unwrap` and safe `Hijack` behaviour with the `quic-go` HTTP/3 response
     writer; fix any delegation bug in the wrappers in this step if the test
     exposes one.
   - `bodyReadDeadline` over HTTP/3 does not fail the request and does not
     panic when `SetReadDeadline` is unsupported. Record the observed
     behaviour in the comment at `bodytimeout.go:102-107`/`:119-126`.
     If the pinned `quic-go` exposes a request-body read deadline or stream
     cancellation knob, set a 60 s bound analogous to
     `requestBodyReadTimeout` (and keep the longer restore/package-upload
     override working via `setBodyReadDeadline`); if it does not, leave the
     QUIC idle/stream flow-control timeout as the bound and say so in the
     comment and in the M15-03 docs. Do not make the middleware report
     success when no deadline was set.
   - The composed handler chain produces the same status/headers over HTTP/3
     as over TLS/HTTP-2 for: root shell page, HSTS, `Alt-Svc`, a rejected
     foreign `Host`, a rejected foreign `Origin` on `/_capnp-api` (still 403
     if the request is HTTP/1.1-style; note HTTP/3 hits the R2 400 first), a
     `Secure` session cookie, an upload with a body, and the SSE stream.

R4. Tests (new `internal/server/main/http3_handler_test.go`, plus additions
   to `headers_test.go`/`interfacemetrics_test.go`):

   - `TestAltSvcHeader`: table covering HTTP3 on/off, direct TLS (`req.TLS`
     set), plain HTTP, `X-Forwarded-Proto: https` with `TRUST_PROXY`,
     non-numeric `HTTPS_PORT`, and handler override of the header.
   - `TestHTTP3RejectsCapnpWebsocket`: over a real HTTP/3 client against the
     composed handler (or a test listener built like M15-01's), request
     `/_capnp-api` and assert a 400 with the message, no `Set-Cookie` header,
     and no guest session/account row was created.
   - `TestHTTP3SSEStream`: connect to `/shell/api/events` over HTTP/3 with a
     valid session fixture, assert `text/event-stream` headers arrive after the
     initial flush, push/observe a keepalive or event, then close
     `eventStreamsClosed` and assert the handler returns promptly.
   - `TestHTTP3MiddlewareCompatibility`: over real HTTP/3 requests assert
     HSTS, `Alt-Svc`, `Secure` cookie behaviour, host/origin rejection,
     `interfaceResponseWriter` metrics incrementing, token-host response
     without `Set-Cookie`, `Flush` working, `Hijack` returning an error, and
     a `POST` body read through `bodyReadDeadline` succeeding with the
     documented deadline behaviour.
   - Existing TCP tests (`headers_test.go`, `interfacemetrics_test.go`,
     `apitoken_serving_test.go`, `shell_bridge_powerbox_test.go`) keep
     passing.

R5. Keep this step free of operator documentation except code comments and
   any test-helper comments; the full operator docs and troubleshooting guide
   are M15-03.

## Design

Add one helper for the header so the formatting and gating live in one place:

```go
func (s *server) altSvcHeader(req *http.Request) string {
    if !s.cfg.HTTP.HTTP3 || req.TLS == nil {
        return ""
    }
    port, err := strconv.Atoi(s.cfg.HTTP.TLSPort)
    if err != nil || port < 1 || port > 65535 {
        return ""
    }
    return fmt.Sprintf(`h3=":%d"; ma=86400`, port)
}
```

Call it from `securityHeaders` before `next.ServeHTTP` and
`h.Set("Alt-Svc", v)` when non-empty. A handler that later calls
`Header().Set("Alt-Svc", ...)` or `Del` wins, matching the HSTS comment.

The WebSocket guard is a three-line prefix in the route handler; keeping the
check before session creation means the failure has no database/cookie side
effects, which the test asserts.

For the integration-style checks, build a tiny HTTP/3 server in the test
using M15-01's `http3TLSConfig`/bind helpers and a self-signed certificate
(the `writeTestCert` helper in `listeners_test.go:180-218`) with a
`quic-go` `http3.Transport` client, so the tests exercise real ALPN `h3` and
real response-writer types. `httptest.NewRecorder` cannot represent an HTTP/3
writer, so unit tests of wrappers built on recorders are not sufficient for
R3.

## Steps

1. Add the `Alt-Svc` helper and wire it into `securityHeaders`; extend
   `headers_test.go` with `TestAltSvcHeader`.
2. Add the HTTP/3 guard at the top of the `/_capnp-api` handler and its test.
3. Add the real-HTTP/3 test fixture (server + client) in a shared test helper
   in `internal/server/main`, then add the SSE, middleware/wrapper, host/origin
   and cookie tests; fix any wrapper bug the tests expose.
4. Confirm `bodyReadDeadline` behaviour over HTTP/3 and update the comment
   (and the middleware if the library supports deadlines).
5. Run focused package tests and `./scripts/run-tests.sh`.

## Tests

- `TestAltSvcHeader`
- `TestHTTP3RejectsCapnpWebsocket`
- `TestHTTP3SSEStream`
- `TestHTTP3MiddlewareCompatibility`
- existing header, interface-metrics, API-token and shell-event tests

## Legacy import parity

No database schema or column change; no legacy importer or parity-table
update needed. State this in the completion notes.

## Definition of done

```sh
go test ./internal/server/main -run 'TestAltSvcHeader|TestHTTP3|TestHeaders|TestInterface' -count=1
./scripts/run-tests.sh -count=1
make build
./scripts/doc-check.sh
make check
```

- Over a real HTTP/3 request: HSTS present, `Alt-Svc: h3=":<port>"; ma=86400`
  present only with HTTP/3 enabled on a direct TLS connection, guest/session
  cookies `Secure`, SSE flushes and terminates on shutdown, `/_capnp-api`
  returns 400 with no session side effect, and wrapper `Flush`/`Hijack`
  behaviour is asserted.
- Existing TCP HTTPS behaviour and headers are unchanged when
  `HTTP3_ENABLED=false`.
- `make check` may exceed the default Go timeout; run with
  `GOFLAGS=-timeout=30m` when needed and report the real status.

## Pitfalls

- Do not gate `Alt-Svc` on `isHTTPS(req)`: with `TRUST_PROXY=true` that turns
  on for proxied plain-HTTP requests too, advertising Tempest's local port as
  an HTTP/3 endpoint behind a TLS-terminating proxy. Use `req.TLS != nil`.
- quic-go's HTTP/3 `ResponseWriter` does not implement `http.Hijacker`, so
  `gobwas/ws`/`capnplimit.UpgradeWebsocketHTTP` fails there. Do not "fix" it
  by faking a hijack or buffering; reject cleanly before any side effects.
- `stripSetCookieWriter.WriteHeader` deletes `Set-Cookie` before forwarding;
  if it is used around an HTTP/3 writer, keep its `Unwrap` so
  `http.ResponseController` and `Flusher` assertions keep working.
- `handleShellEvents` requires `http.Flusher`; if the interface metrics
  wrapper ever stops forwarding `Flush`, SSE breaks over every protocol, not
  just HTTP/3.
- `bodyReadDeadline`'s `ErrNotSupported` path is already tolerated for
  `ResponseRecorder`; do not turn an unsupported deadline over HTTP/3 into a
  500, and do not log it at error level on every POST.
- `req.RemoteAddr` over QUIC is still `host:port`; tests that fabricate a
  session/rate-limit address should use that shape, not a bare IP.

## Implementation notes

Implemented on `step/M15-02-http3-handler-compat-and-altsvc` (2026-12-23).

- R1: `altSvcHeader(req)` in `internal/server/main/headers.go` returns
  `h3=":<HTTPS_PORT>"; ma=86400` only when `s.cfg.HTTP.HTTP3` is true and
  `req.TLS != nil`; `securityHeaders` sets it before `next.ServeHTTP` as a
  default, so a handler `Set`/`Del` wins. A non-numeric or out-of-range
  `HTTPS_PORT` is omitted.
- R2: the `/_capnp-api` handler rejects `req.ProtoMajor >= 3` with the exact
  400 message before the Origin check and `shellSessionForRequest`, so no
  cookie is written and no guest account/session is created. HTTP/1.1 and
  HTTP/2 paths are unchanged.
- R3/R4: new `internal/server/main/http3_handler_test.go` adds
  `newHTTP3HandlerFixture`, which binds a loopback UDP socket first, builds a
  server with `RootDomain` `localhost:<port>`, `TLSPort` `<port>`, `TLS`,
  `DefaultTLS` and `HTTP3` all true, serves the real `srv.Handler()` through
  `http3TLSConfig` + `newHTTP3Server`, and drives it with `http3.Transport`:
  - `TestHTTP3RejectsCapnpWebsocket` asserts 400, the message, no
    `Set-Cookie`, and zero account rows.
  - `TestHTTP3SSEStream` asserts `text/event-stream` headers over HTTP/3,
    delivers an offer frame, then calls `closeEventStreams` and asserts the
    stream ends promptly.
  - `TestHTTP3MiddlewareCompatibility` covers the composed chain (root page
    200 HTML, HSTS, `Alt-Svc`, `nosniff`, interface-metrics request and
    response-byte counters), foreign Host 403 with security headers, foreign
    Origin on a root POST 403, `Secure` login cookie with a request body, a
    stalled body bounded by `requestBodyReadTimeout`, and wrapper checks over
    a real HTTP/3 writer (`Unwrap` reaches `SetReadDeadline`, `Flush` works,
    `Hijack` returns an error, `stripSetCookieWriter` removes `Set-Cookie`
    before headers commit, `interfaceResponseWriter` counts bytes).
  - `TestAltSvcHeader` in `headers_test.go` is the table covering HTTP3
    on/off, direct TLS, plain HTTP, `TRUST_PROXY` + `X-Forwarded-Proto`,
    invalid `HTTPS_PORT`, and handler override/delete.
  No wrapper delegation bug was found; `interfaceResponseWriter.Flush` and
  `stripSetCookieWriter.Unwrap` were already correct.
- Body deadline finding: quic-go v0.67's HTTP/3 response writer implements
  `SetReadDeadline` (and `SetWriteDeadline`) by forwarding to the QUIC
  stream. `http.ResponseController` reaches it through the wrappers'
  `Unwrap`, so the existing 60 s `requestBodyReadTimeout` and the longer
  `setBodyReadDeadline` overrides apply over HTTP/3 with no code change. The
  comment on `bodyReadDeadline` in `bodytimeout.go` (and
  `setBodyReadDeadline`'s comment) records this; `TestHTTP3MiddlewareCompatibility/stalled_body_is_bounded_over_HTTP/3`
  proves a stalled HTTP/3 body hits the short test deadline.
- Tests: RED proven by six mutations (disable the Alt-Svc helper, gate it on
  `isHTTPS` instead of `req.TLS`, disable the `ProtoMajor >= 3` guard, make
  `interfaceResponseWriter.Flush` a no-op, drop `stripSetCookieWriter`'s
  `Set-Cookie` deletion, and extend the body deadline to 24 h).
- Verification: focused `go test ./internal/server/main -run
  'TestAltSvcHeader|TestHTTP3|TestSecurityHeaders|TestHeaders|TestInterface'
  -count=1` passed; `./scripts/run-tests.sh -count=1` exited 0
  (`internal/server/main` 296.8 s); `make build` exited 0;
  `./scripts/doc-check.sh` passed; `GOFLAGS=-timeout=30m make check` exited 0.
  The live-browser/installed-layout check was not run (no installed launcher
  on this host); the real HTTP/3 handler tests above replace it.
- Deviations:
  1. For an invalid `HTTPS_PORT`, R1 offered a startup warning or a comment
     that `listenerSpecs` would have failed first; the comment option was
     taken (the helper comment in `headers.go` says so) and the omit path is
     covered by `TestAltSvcHeader`.
  2. No `bodyReadDeadline` code change was needed because the pinned quic-go
     supports stream read deadlines (the step's "if the library exposes a
     knob" branch); the 60 s bound and longer overrides are enforced and
     documented in the code comment.
  3. A foreign `Origin` on `/_capnp-api` over HTTP/3 gets the R2 400 rather
     than the TCP path's 403 because the R2 guard runs first, which R3
     already anticipated.
- Legacy import parity: no database schema or stored-column meaning changed,
  so `internal/server/database/legacy/import.go` and the `M7-05a` parity
  table are unchanged.
- Series completion: `M15-03` added the end-to-end integration journey,
  certificate-rotation test, config coverage and operator docs; this step's
  handler/Alt-Svc design needed no change.
