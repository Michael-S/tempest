# M13-07 - Apply the SSRF network policy to install-by-URL

Milestone: M13 - Security audit hardening
Plan item: M13.7 (audit finding 5)
Depends on: nothing
Blocks: nothing
Size: half a day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). `fetchInstallPackage`
(`internal/server/main/market.go:488-563`) downloads a `.spk` from a
user-supplied URL. `validateInstallURL` (`market.go:565-586`) only requires
HTTPS, no userinfo and a non-empty host, and `CheckRedirect` (`:500-511`) only
checks the redirect scheme and userinfo. No address policy is applied: a
user-role session (or an admin for global installs) can make the server fetch
arbitrary internal HTTPS endpoints, including loopback, RFC 1918, link-local
metadata ranges and the server's own addresses. `installURLTransport`
(`market.go:235-239`) is a test seam; nil falls back to `http.DefaultTransport`.

The repo already has a complete SSRF policy for the app network capability in
`internal/server/main/ipnet.go`:

- `networkPolicy` (`:46-70`) with `Check` / `CheckAddr` / `resolve`
  (`:110-250`) denying loopback, link-local, multicast, unspecified, private
  ranges (unless settings allow), server self addresses and invalid literals;
- `policyDialer` (`:278-346`) resolves once and dials only checked IP
  literals (no DNS rebinding);
- tests and fakes in `internal/server/main/ipnet_test.go` (`fakeResolver`,
  `recordingDialer`, `testPolicy`).

Install-by-URL is a platform action, not an app network request: it must
never honour `ALLOW_PRIVATE_NETWORK` for the admin-level setting. Build its
policy with a nil `settings.Source` (which `networkPolicy.allowPrivate`
treats as closed) and the server's own addresses.

Line numbers are as of commit `1efc46f`.

## Goal

The install-by-URL download path resolves and dials only policy-approved,
globally routable addresses. Loopback, private, link-local, multicast and
self addresses are refused before any TCP connection, on the initial host and
on every redirect, while authenticated users can still install from public
HTTPS hosts. Existing tests that inject `installURLTransport` continue to
work.

## Requirements

R1. Add a policy-backed `http.RoundTripper` for install-by-URL, e.g. in a new
   `internal/server/main/install_fetch.go`:

   ```go
   func newInstallURLTransport(policy networkPolicy) *http.Transport
   ```

   Set `Proxy: nil` (do not let `HTTP_PROXY` bypass the policy), a
   `DialContext` that splits `addr` into host/port and calls a
   `policyDialer` built from the policy (the same `newPolicyDialer`/internal
   `contextDialer` seam used by `ipnet.go`), and conservative timeouts
   (`TLSHandshakeTimeout`, `ResponseHeaderTimeout`, `IdleConnTimeout` —
   10-30s range; keep the overall download bounded by the handler's context).

   Default policy:

   ```go
   networkPolicy{
       resolver:  net.DefaultResolver,
       selfAddrs: localAddresses(),
   }
   ```

   Do not pass `s.settings`; `ALLOW_PRIVATE_NETWORK` must not open the platform
   fetcher.

R2. In `fetchInstallPackage`, use `installURLTransport` when non-nil (test
   seam, unchanged) and otherwise `newInstallURLTransport(installURLPolicy)`.
   Do not fall back to `http.DefaultTransport` in production. Reuse the
   transport or build it once per server/package (e.g. a package `var` with a
   lazy `sync.Once`) so connections are reused; a per-request transport that
   is never closed leaks idle connections.

R3. Keep the existing scheme/userinfo checks and the redirect limit. In
   `CheckRedirect`, after the scheme check, also reject a redirect whose
   target hostname fails `policy.Check(req.URL.Hostname())` (fast fail before
   dialing); the dialer's per-connection check remains the authoritative
   rebinding defense. Return a clear error such as `"package URL resolves to
   a refused address"` that the handler maps to 400/502 as appropriate.

R4. Preserve `installURLMaxSize` (200 MiB), `installURLMaxRedirects` (3),
   temp-file cleanup and the existing error statuses/messages where tests
   assert them. Do not change the `installURLTransport` symbol's type or
   name (tests assign `ts.Client().Transport` to it at `market_test.go:206`,
   `:782`).

R5. Add a brief note to `doc/hardening.md`'s network/SSRF section if it
   describes the install-by-URL policy (check the file first; do not create a
   new section that `doc-check.sh` does not expect).

## Design

`http.Transport.DialContext` receives the host:port string from the URL. A
closure over a `policyDialer` adapts it to the `net.Dialer` signature:

```go
func installDialContext(pd *policyDialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
    return func(ctx context.Context, network, addr string) (net.Conn, error) {
        host, portStr, err := net.SplitHostPort(addr)
        if err != nil {
            return nil, err
        }
        port, err := strconv.ParseUint(portStr, 10, 16)
        if err != nil {
            return nil, fmt.Errorf("invalid port: %w", err)
        }
        conn, _, err := pd.DialContext(ctx, host, uint16(port))
        return conn, err
    }
}
```

`policyDialer.DialContext` returns the address it actually dialed and never
re-resolves the hostname, which is what prevents DNS rebinding between the
redirect check and the connect. TLS still runs in `http.Transport`
(`ForceAttemptHTTP2: true` is fine), so the HTTPS-only validation remains
enforced by `validateInstallURL` and `CheckRedirect`.

For test seams, factor the transport constructor so a test can pass a policy
with a fake resolver and a fake `contextDialer`; keep the production helper
`newInstallURLTransport(policy networkPolicy)` calling it with
`newPolicyDialer`. Do not expose a setter that lets request handlers override
the policy.

## Steps

1. Add the policy transport and `installDialContext` (new file or
   `market.go`), using `networkPolicy`/`policyDialer` from `ipnet.go`.
2. Change the nil-transport fallback in `fetchInstallPackage`
   (`market.go:494-498`).
3. Add the hostname check to `CheckRedirect` (`market.go:500-511`).
4. Add tests in `internal/server/main/market_test.go` (or
   `install_fetch_test.go`) using `testPolicy`/`fakeResolver` from
   `ipnet_test.go`; keep `t.Parallel` only where no global is mutated.
5. Run `go test ./internal/server/main/ -run 'InstallURL|InstallURLFetch|AppIndex'`
   as a focused check.

## Tests

- `TestInstallURLFetchRejectsLoopback`: start an `httptest.NewTLSServer`
  (its URL is `https://127.0.0.1:...`), call `fetchInstallPackage` with the
  production policy transport (leaving `installURLTransport` nil), and assert
  the error mentions `address is not permitted`/`not permitted by the network
  policy`; assert the test server's request counter is zero. This proves the
  production default no longer uses `http.DefaultTransport`.
- `TestInstallURLTransportRejectsDeniedAddress`: build the transport with
  `testPolicy(fakeSource{}, &fakeResolver{answers: {"evil.example":
  {"127.0.0.1"}}})` and issue an HTTPS request through it (or call the dial
  adapter directly) asserting `errors.Is(err, errAddressDenied)` and that no
  dialer connection was made. Cover 127.0.0.1, `::ffff:127.0.0.1`,
  `169.254.169.254`, and a private 10.x address.
- `TestInstallURLTransportUsesCheckedAddress`: with a fake resolver returning
  a public address and a `recordingDialer` (or an injected dialer returning a
  pipe connection), assert the dialer sees the checked IP literal, not the
  hostname; mirror `TestDialUsesCheckedAddress` in `ipnet_test.go`.
- `TestInstallURLRejectsRedirectToPrivateHost`: redirect from an allowed test
  transport to `https://127.0.0.1/...` fails in `CheckRedirect` with the
  refused-address error (use a fake policy / fake redirect target; no real
  network).
- Existing `TestAppIndexInstallURL*` / `market_test.go` tests that override
  `installURLTransport` still pass unchanged.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l` clean on touched files.
- `go test ./internal/server/main/ -run 'InstallURL|AppIndex' -count=1`
  passes.
- `go test ./internal/server/main/ -count=1` passes.
- `make check` passes.

## Pitfalls

- A hostname that resolves to a public address for `CheckRedirect` and then to
  loopback at dial time is the rebinding attack; never use `net.Dial` on the
  hostname in the transport. Always dial the address `policyDialer` selected.
- `http.Transport` ignores a nil `Proxy`? No: `Proxy: nil` means no proxy.
  Leaving `ProxyProxyFromEnvironment` would let `HTTPS_PROXY` bypass the
  policy; do not call `http.ProxyFromEnvironment`.
- The existing `installURLTransport` seam is used by tests with an
  `httptest.Server` (HTTP) client transport; do not replace the variable with
  a concrete type that breaks those assignments (`market_test.go:206`,
  `:782`).
- `policy.Check` with a nil resolver fails closed (`"no resolver
  configured"`); always set `resolver: net.DefaultResolver` in the
  production policy and pass `testPolicy` in unit tests.
- The policy's `selfAddrs` snapshot is taken once; a test constructing a
  policy literal with zero `selfAddrs` still denies loopback/private, so
  those cases pass, but include one self-address case if you add a fixture.
- Keep the 200 MiB cap and temp cleanup; the SSRF change must not alter
  install size/streaming behavior. Do not log the full URL with credentials
  (the validator already rejects userinfo, but error paths should remain
  generic).
- `handleAdminInstallURL` and the shell `handleAccountInstallURL` share
  `fetchInstallPackage`; applying the policy there covers both entry points.
  If a future code path adds another outbound HTTP client, it must opt into
  the policy explicitly; note this in the step's Implementation notes when
  done.

## Implementation notes

Implemented. New file `internal/server/main/install_fetch.go`:

- `installURLPolicy` is the fixed policy `{resolver: net.DefaultResolver,
  selfAddrs: localAddresses()}` with a nil settings source, so
  `ALLOW_PRIVATE_NETWORK` is never read and private ranges stay denied.
- `newInstallURLTransport(policy)` builds an `*http.Transport` with
  `Proxy: nil`, `DialContext: installDialContext(pd)` over a
  `policyDialer`, `ForceAttemptHTTP2: true`, `TLSHandshakeTimeout: 10s`,
  `ResponseHeaderTimeout: 30s`, `IdleConnTimeout: 30s`. The constructor
  delegates to `installURLTransportFor(pd *policyDialer)`, the test seam that
  accepts a fake resolver/dialer; `defaultInstallURLTransport()` caches the
  production transport behind a `sync.Once` so connections are reused.
- `installDialContext` splits `host:port`, parses the port and calls
  `pd.DialContext(ctx, host, port)`, so only checked IP literals are dialed.
- `installRedirectCheck(policy *networkPolicy)` keeps the redirect limit, the
  HTTPS-only rule and the no-credentials rule, then (when `policy` is non-nil)
  fails fast with `package URL resolves to a refused address: <policy error>`
  for a redirect hostname the policy refuses.

`fetchInstallPackage` (`market.go`) uses `defaultInstallURLTransport()` and
`installRedirectCheck(&installURLPolicy)` when `installURLTransport` is nil.
**Deviation 1 (test seam):** an injected `installURLTransport` skips both the
policy dialer and the redirect hostname check. Existing tests inject an
`httptest.NewTLSServer` transport whose URL is `https://127.0.0.1:...` and
`TestInstallByURLRedirectLimit` follows redirects within that loopback host;
applying the policy to injected transports would break them, contrary to R4.
The production path is covered by `TestInstallURLFetchRejectsLoopback` and the
redirect check directly by `TestInstallURLRejectsRedirectToPrivateHost`.

Tests (`internal/server/main/install_fetch_test.go`):
`TestInstallURLFetchRejectsLoopback` (production default refuses
`https://127.0.0.1` with `address is not permitted by the network policy` and
the test server sees zero requests), `TestInstallURLTransportRejectsDeniedAddress`
(127.0.0.1, `::ffff:127.0.0.1`, 169.254.169.254, 10.0.0.1; wraps
`errAddressDenied`, no dialer connection), `TestInstallURLTransportUsesCheckedAddress`
(dialer sees `tcp 93.184.216.34:443`, one resolver call) and
`TestInstallURLRejectsRedirectToPrivateHost` (private redirect refused, public
redirect allowed, http refused, limit enforced). RED proven by three compiled
mutations: fallback to `http.DefaultTransport` (loopback test failed on the
policy message), `if false && policy != nil` in the redirect check (redirect
test failed), and dialing the address string directly instead of
`pd.DialContext` (denied-address test failed).

`doc/hardening.md` gained a bullet under "What the sandbox protects against"
(the file has no SSRF section; no new heading was added).

Future outbound HTTP clients in the server must opt into `networkPolicy`
explicitly; `installURLTransport` remains a test-only seam.

Follow-up (M14): the permanent refusal of private install-by-URL hosts is an
operator-visible change with no escape hatch. `M14-04` documents it and adds a
separate default-off `INSTALL_URL_ALLOW_PRIVATE_NETWORK` admin setting that
opens RFC 1918 / IPv6 unique-local hosts only; `ALLOW_PRIVATE_NETWORK` stays
ignored for install-by-URL and loopback/link-local/self addresses stay
refused. No database or
capnp schema change, so the legacy importer and `M7-05a` parity table are
untouched. `gofmt -l` clean; `go test ./internal/server/main/ -run
'InstallURL|AppIndex' -count=1`, `go test ./internal/server/main/ -count=1`
(278 s baseline and final) and `make check` (Go suite, JS suite, e2e,
doc-check, check-fixmes) pass.
