# M15-03 - Prove the HTTP/3 path end to end and document operations

Milestone: M15 - HTTP/3 and QUIC support
Plan item: M15.3 (integration coverage, certificate rotation and operator docs)
Depends on: M15-02
Blocks: nothing
Size: 1-1.5 days
Status: implemented

## Context

M15-01 adds the opt-in UDP/QUIC listener, `HTTP3_ENABLED` and shutdown
wiring; M15-02 makes the handler chain behave over HTTP/3 and adds the
`Alt-Svc` header. Their tests cover individual helpers and middleware. What
is still missing is a realistic end-to-end HTTP/3 suite that goes through the
real listener setup with a real certificate, plus the operator docs a
self-hoster needs to open and troubleshoot UDP.

Existing test infrastructure:

- `internal/e2e/harness.go:252` starts an `httptest.NewServer(h.Server.Handler())`
  over TCP HTTP/1.1 for the journey suite; `httptest` cannot serve HTTP/3, and
  the e2e harness must stay TCP (the browser journey and websocket shell
  depend on it). HTTP/3 integration coverage belongs in
  `internal/server/main`, which `./scripts/run-tests.sh` runs.
- Self-signed test certificates: `writeTestCert(t, dir)` in
  `internal/server/main/listeners_test.go:180-218` writes a `cert.pem`/
  `key.pem` pair covering `127.0.0.1` and `localhost`; `tlsConfig` at
  `listeners.go:189-206` loads a pair into the shared config.
- Certificate rotation without restart is the `certtls.Manager` contract
  (`internal/server/tls/certmanager.go`): `Manager.TLSConfig()` serves through
  `GetCertificate` (`:142-148`) and `Manager.Ensure(ctx)` (`:155-...`) obtains
  and atomically installs a replacement when `opts.Obtain` returns a new
  pair. `internal/server/tls/certmanager_test.go` (for example around `:422`)
  shows the fake obtainer/time pattern to reuse.
- M15-01's HTTP/3 helpers (`listenerSpecs` UDP output, `bindUDPListener`,
  `http3TLSConfig`, `newHTTP3Server`) and M15-02's real-HTTP/3 test fixture
  `newHTTP3HandlerFixture` in `internal/server/main/http3_handler_test.go`
  (UDP socket bound first, `RootDomain` `localhost:<port>`, real `srv.Handler()`
  over `http3.Transport`) are the seams to drive; reuse or extend that fixture
  rather than duplicating a second HTTP/3 server implementation in the
  integration test.
- Operator docs: `doc/configure.md` has the settings table (the M15-01 row
  for `HTTP3_ENABLED`); `doc/tls.md:169-190` documents the reverse-proxy mode;
  `doc/troubleshoot.md` holds symptoms and diagnostics; `env.sh.example` is
  the source for the installed `tempest.conf` example.
  `./scripts/doc-check.sh` validates documented settings, commands and
  required pages; it excludes `doc/plan-steps/`.
- `go.mod` at this point has `github.com/quic-go/quic-go`; its `http3`
  package provides the client side (`http3.Transport` and friend) used by the
  tests.

Line numbers are as of commit `100c495` (2026-12-23).

## Goal

The HTTP/3 listener is covered by an end-to-end test over a real UDP socket
and a real TLS handshake that exercises an authenticated shell session,
streaming SSE, an upload/download, a rejected `/_capnp-api` upgrade, header
behaviour and graceful shutdown. Certificate rotation through the shared
manager is proven to apply to HTTP/3 connections without restarting the
server. An operator can enable HTTP/3 from the docs, knows the UDP firewall
requirement and the limits (no WebSocket/WebTransport over HTTP/3, reverse
proxy owns HTTP/3 when it terminates TLS), and can diagnose "Alt-Svc set but
still HTTP/2" from `doc/troubleshoot.md`.

## Requirements

R1. Add `internal/server/main/http3_integration_test.go` with
   `TestHTTP3IntegrationJourney`, building the server from the real handler
   and the M15-01/M15-02 helpers (`newHTTP3HandlerFixture` in
   `http3_handler_test.go` already binds a UDP listener on `127.0.0.1:0`,
   generates a self-signed cert, applies `http3TLSConfig` and serves
   `srv.Handler()`; reuse or extend it). Because the
   router matches `r.Host(cfg.HTTP.RootDomain)` and the URL carries the
   ephemeral port, bind the UDP socket first and build the config with
   `RootDomain` set to `localhost:<port>` (the test cert covers `localhost`);
   use a `quic-go` HTTP/3 client transport with `TLSClientConfig`
   `ServerName: "localhost"` and `InsecureSkipVerify: true` (test-only, with
   the same nolint comment style as `TestServeTLS`). Close the client
   transport in `t.Cleanup`. Assert over HTTP/3:

   - the response reports `HTTP/3.0` (`resp.Proto == "HTTP/3.0"`), proving the
     request really used QUIC;
   - the root shell page returns 200 with the expected HTML content type;
   - `Strict-Transport-Security` and `Alt-Svc: h3=":<port>"; ma=86400` are
     present;
   - a valid session cookie is `Secure` and authorizes an authenticated
     route (use the existing test helpers for sessions/cookies, e.g.
     `newTestServerWithHTTP` patterns);
   - `/shell/api/events` streams SSE over HTTP/3 (initial headers flush, a
     keepalive/event arrives) and ends promptly when `closeEventStreams` is
     called during shutdown;
   - an upload/POST with a request body succeeds and a moderately sized
     response streams back without buffering errors;
   - a `POST`/upgrade attempt to `/_capnp-api` over HTTP/3 returns the M15-02
     400 without creating a session;
   - a foreign `Host` or `Origin` is rejected as it is over TCP;
   - `awaitShutdown` with the QUIC server in the drain set returns promptly
     while the SSE stream is open (no 30 s wait).

R2. Add `TestHTTP3CertRotationWithoutRestart`: build a `certtls.Manager`
   with a temp `StoreDir` and an `Obtain` fake that returns a first
   certificate; call `Ensure`, start an HTTP/3 server with an `h3` clone of
   `mgr.TLSConfig()`, perform a handshake and record the served leaf serial.
   Then make `Obtain` return a second certificate with a different serial,
   call `Ensure` again, and perform a fresh HTTP/3 handshake with a new client
   transport (no TLS session cache) and assert the new serial is served. Do
   not restart the HTTP/3 server. If the pinned quic-go buffers the TLS
   config in a way that breaks this, fix the clone/setup in M15-01's helper
   as part of this step and record the finding; do not weaken the assertion.

R3. Configuration coverage:

   - `TestHTTP3SettingEnvOverride` (in `internal/server/main/config_test.go`
     or the settings package): `HTTP3_ENABLED` read through the real layered
     source (`env` > DB > default) reaches `HTTPConfig.HTTP3`, and a stored
     database value applies at startup (restart-required, not live).
   - `TestHTTP3SettingListed`: `./scripts/doc-check.sh` already checks schema
     settings against `doc/configure.md`; additionally assert in the settings
     package that `HTTP3_ENABLED` is in `Names()` (so it appears on the admin
     settings page through the generated schema) and that its default is
     `false`.

R4. Operator documentation (keep every claim verified against the code before
   writing it; `./scripts/doc-check.sh` must pass):

   - `doc/configure.md`: the `HTTP3_ENABLED` row added in M15-01 is complete:
     bool, default `false`, restart `yes`; notes state it binds UDP on the
     same numeric port as `HTTPS_PORT` on every `BIND_ADDRESS`, requires
     HTTPS, and is ignore-warned if HTTPS is off.
   - `doc/tls.md`: add an "HTTP/3 and QUIC" section after the reverse-proxy
     section covering: enabling via `HTTP3_ENABLED`; opening the same port
     on **UDP** (e.g. `ufw allow 443/udp`, an nftables rule for
     `udp dport 443`, and cloud security-group equivalents); clients discover
     HTTP/3 through `Alt-Svc` and fall back to HTTP/2 automatically when UDP
     is blocked; browsers may keep trying HTTP/2 until the cached `Alt-Svc`
     expires (use a fresh browser profile or developer tools protocol column
     to verify); `/_capnp-api` WebSocket stays on TCP HTTP/1.1/HTTP/2 (normal
     browsers do this automatically) and there is no WebTransport support;
     grain UIs/shell/SSE work over HTTP/3; behind a TLS-terminating reverse
     proxy Tempest does not advertise `Alt-Svc` and the proxy owns HTTP/3
     termination/discovery; certificate rotation applies without restart.
   - `doc/troubleshoot.md`: add a short HTTP/3 entry with symptoms and
     diagnostics: "server started but still HTTP/2/HTTP/1.1" — check the
     startup log line for the UDP listener and `ss -lunp` for the UDP bind,
     check host/cloud firewall UDP rules, check client support; note
     `curl --http3 -sI https://<root>/` requires a curl built with HTTP/3
     (Ubuntu's default curl often is not), and that `curl -sI` showing
     `alt-svc` alone does not prove a client used HTTP/3; note the WebSocket
     limitation message from M15-02; note request-body read deadlines over
     HTTP/3: M15-02 found that the pinned quic-go implements `SetReadDeadline`
     on the QUIC stream, so the 60 s request-body bound and the longer
     restore/package-upload overrides are enforced over HTTP/3 (do not claim a
     deadline that is not enforced).
   - `env.sh.example`: keep the commented `HTTP3_ENABLED` line in sync with
     the docs.
   - Do not document HTTP/3 as available for `/_capnp-api` or claim HTTP/3 is
     enabled by default.

R5. Record the completion in the plan docs in the separate doc commit per
   repository convention: flip each M15 row in the Progress table, add
   Implementation notes to each of M15-01..M15-03, and update
   `doc/roadmap.md` (replace the planned M15 sentence with implemented
   status).

## Design

Integration fixture, sketched:

```go
udpConn := bindUDPListener(t.Context(), listenerSpec{
    Network: "udp4", UDP: true, Addr: "127.0.0.1:0", TLS: true,
})
port := udpConn.LocalAddr().(*net.UDPAddr).Port
cfg := HTTPConfig{
    RootDomain: fmt.Sprintf("localhost:%d", port),
    TLSPort:    strconv.Itoa(port),
    DefaultTLS: true, TLS: true, HTTP3: true,
}
// build server with cfg + handler; http3TLSConfig(baseConf) on the h3 server
// client: http3.Transport{TLSClientConfig: &tls.Config{
//     ServerName: "localhost", InsecureSkipVerify: true,
// }}
// url: https://localhost:<port>/...
```

Use the real `srv.Handler()` so wrappers, gates, session code and SSE are all
in the path. The Host on the client URL is `localhost:<port>`, matching
`RootDomain`; the cert's `localhost` SAN satisfies SNI.

`TestHTTP3CertRotationWithoutRestart` reuses `certtls` test patterns rather
than hand-writing managers. Two different serials (fixed serials in the test
certificate templates) make the assertion unambiguous.

The docs section in `doc/tls.md` should sit beside the existing "Reverse
proxy" section and cross-link it: direct HTTP/3 vs proxied HTTP/3 are
different responsibilities.

## Steps

1. Extract/share the HTTP/3 test fixture from M15-02 if it is still private,
   then add `http3_integration_test.go` with the journey test.
2. Add the certificate-rotation test; fix the h3 TLS clone if it exposes a
   staleness bug.
3. Add the config/settings coverage tests.
4. Write the `doc/tls.md` section, `doc/troubleshoot.md` entry, and finalize
   the `doc/configure.md`/`env.sh.example` entries; run `./scripts/doc-check.sh`.
5. Run the full verification and, in a separate commit, update
   `doc/plan-steps/` implementation notes + `doc/roadmap.md`.

## Tests

- `TestHTTP3IntegrationJourney` (new, `http3_integration_test.go`)
- `TestHTTP3CertRotationWithoutRestart` (new, `http3_integration_test.go`)
- `TestHTTP3SettingEnvOverride` (config tests)
- `TestHTTP3SettingListed` (settings tests)
- `./scripts/doc-check.sh` as the documentation gate

## Legacy import parity

No database schema or column change and no change to the legacy importer;
the new setting is in `capnp/settings.capnp`, not SQLite. The `M7-05a` parity
table is untouched. State this in the completion notes.

## Definition of done

```sh
go test ./internal/server/main -run 'TestHTTP3' -count=1
go test ./internal/server/settings -run 'TestHTTP3' -count=1
./scripts/run-tests.sh -count=1
make build
./scripts/doc-check.sh
make check
```

- The journey test passes against a freshly generated self-signed cert over
  a real UDP socket and asserts `HTTP/3.0`.
- Certificate rotation serves the new leaf on a new HTTP/3 connection without
  restarting the server.
- `doc/configure.md`, `doc/tls.md`, `doc/troubleshoot.md`, and
  `env.sh.example` describe the implemented behavior (including the
  body-deadline and WebSocket limitations) and `./scripts/doc-check.sh`
  passes.
- A manual browser check on a live instance is recommended (Chrome DevTools
  Protocol column shows `h3`, `Alt-Svc` header present); if not run, say so
  in the completion report and name the automated coverage that replaces it.
- `make check` may need `GOFLAGS=-timeout=30m` and `spk` on `PATH`; report the
  real exit status.

## Pitfalls

- `httptest.NewServer`/`httptest.NewTLSServer` cannot serve HTTP/3; keep the
  e2e harness on TCP and do not try to swap it to a QUIC listener. The shell's
  capnp WebSocket works over the harness's TCP server as before.
- The router matches the host exact string including the port for non-443
  listeners (`r.Host(s.cfg.HTTP.RootDomain)`); choose the ephemeral UDP port
  first, then set `RootDomain` to `localhost:<port>`, or requests 404 even
  though TLS succeeds.
- A test URL of `127.0.0.1` with a cert that lists only `localhost` (or vice
  versa) fails SNI/hostname verification; the existing `writeTestCert` covers
  both, but a custom cert in the rotation test must include the name the
  client dials.
- Do not reuse the same `http3.Transport`/TLS session cache between the two
  handshakes of the rotation test; TLS session resumption can mask a
  certificate swap. Create a fresh transport/client.
- Close `http3.Transport` in `t.Cleanup` or the test leaks QUIC goroutines
  and can fail `-race`/timeout checks.
- `Alt-Svc` can be cached by a browser; document the cache window and do not
  treat "browser still on h2" as proof the server is broken. `curl --http3`
  is only meaningful with a curl built with HTTP/3; check `curl -V`.
- `doc-check.sh` fails if a schema setting is missing from
  `doc/configure.md`, and it validates documented commands; write commands
  that exist (`curl --http3` is fine as prose, not as a validated make/spk
  token). Verify every claim about the body deadline or fallback behavior
  against the actual code from M15-02 before publishing.
- The slow xz install tests can make `internal/server/main` exceed Go's
  default 10-minute test timeout; use the repo wrapper with `-timeout 30m`
  when needed and report the status instead of trimming tests.

## Implementation notes

Implemented on `step/M15-03-http3-integration-tests-and-docs` (2026-12-23).

- R1: `internal/server/main/http3_integration_test.go` adds
  `TestHTTP3IntegrationJourney`, reusing M15-02's `newHTTP3HandlerFixture`
  rather than a second HTTP/3 server. It walks one session over the real
  handler and a loopback UDP socket: root shell page (`HTTP/3.0`, 200 HTML,
  HSTS, `Alt-Svc: h3=":<port>"; ma=86400`), `/login/dev` POST producing a
  `Secure` session cookie that authorizes `GET /account/profile`, a JSON POST
  with a request body (the handle uses underscores because `validateHandle`
  only permits lowercase letters, digits and `_`), a full read of the ~91 KB
  `/shell/state.js` asset compared byte-for-byte with `embed.Content`, a
  foreign `Host` 403, a foreign `Origin` 403 that leaves the profile
  unchanged, a POST to `/_capnp-api` returning M15-02's 400 message with no
  `Set-Cookie` and an unchanged account count, and an SSE offer frame followed
  by `awaitShutdown` with the `*http3Server` in the drain set: it returns in
  under 3 s (no 30 s grace wait) and the SSE stream ends.
- R2: `TestHTTP3CertRotationWithoutRestart` builds a `certtls.Manager` with a
  temp `StoreDir`/`AttemptsPath` and an `Obtain` fake returning two
  `certtls.GenerateSelfSigned` bundles; it advances the injected clock by 70
  days so `Ensure` enters the 30-day renewal window, swaps the obtainer's
  answer, keeps the same `*http3Server`, and performs the two handshakes with
  fresh `http3.Transport` clients (no session cache) whose
  `VerifyPeerCertificate` records the served leaf serial. The serials are
  compared against the two generated certificates' parsed leaf serials (random
  but recorded, so the assertion is exact); no helper change was needed because
  `http3TLSConfig` preserves the manager's `GetCertificate` atomic pointer.
- R3: `TestHTTP3SettingEnvOverride` in `internal/server/main/config_test.go`
  uses a real file DB and `settings.NewLayeredWithEnv` (env > DB > default):
  default false, stored DB `true` reaches `HTTPConfig.HTTP3` at startup (and
  the setting is restart-required), and env `false` overrides the stored value.
  `TestHTTP3SettingListed` in `internal/server/settings/store_test.go` asserts
  `HTTP3_ENABLED` is in `Names()` and its default is false.
- R4: operator docs updated in the code commit: `doc/configure.md` row complete
  (bool, default false, restart yes, every `BIND_ADDRESS`, requires HTTPS,
  warning otherwise, firewall/NAT, WebSocket TCP); `doc/tls.md` gains an
  "HTTP/3 and QUIC" section after "Reverse proxy" (enabling, `ufw`/nftables/
  cloud UDP rules, `Alt-Svc` discovery and automatic fallback, `Alt-Svc`
  caching and browser verification, `/_capnp-api` TCP limitation and no
  WebTransport, enforced 60 s body deadline and overrides, reverse-proxy
  ownership, certificate rotation without restart); `doc/troubleshoot.md` gains
  the HTTP/3 "still HTTP/2" entry (startup `Listening` UDP line and warning,
  `ss -lunp`, UDP firewall, `curl --http3` needs HTTP/3-built curl, `curl -sI`
  `alt-svc` only proves advertisement, cached `Alt-Svc`, WebSocket 400 message,
  enforced body deadline); `env.sh.example` comment synced. `./scripts/doc-check.sh`
  passes.
- Tests were proven RED by five mutations: hardcoding `HTTPConfig.HTTP3` false
  (`TestHTTP3SettingEnvOverride`), disabling the `req.ProtoMajor >= 3` guard
  (`TestHTTP3IntegrationJourney`), freezing the h3 config's `GetCertificate` at
  clone time (`TestHTTP3CertRotationWithoutRestart`), skipping the onShutdown
  hook in `http3Server.Shutdown` (`TestHTTP3IntegrationJourney`, the prompt
  shutdown assertion), and filtering `HTTP3_ENABLED` out of `Names()`
  (`TestHTTP3SettingListed`).
- Verification: focused `go test ./internal/server/main -run 'TestHTTP3'` and
  `go test ./internal/server/settings -run 'TestHTTP3'` pass; `make build` and
  `./scripts/doc-check.sh` pass; `GOFLAGS=-timeout=30m make check` exited 0
  (Go suite, JS tests 158 pass, e2e 92.4 s, doc-check). The manual live-browser check
  (Chrome DevTools `h3` protocol column) was not run (no live installed
  instance here); the real-HTTP/3 journey and rotation tests cover the
  automated path.
- Legacy import parity: no database schema or stored-column change, so
  `internal/server/database/legacy/import.go` and the `M7-05a` parity table are
  unchanged.
