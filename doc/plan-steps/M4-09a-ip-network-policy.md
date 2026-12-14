# M4-09a - IP network policy and dialer

Milestone: M4 - App platform APIs
Plan item: M4.9 (part a of two; part b is `M4-09b`)
Depends on: M0-07
Blocks: M4-09b
Size: 2-3 days
Status: implemented

## Context

`c/sandbox-launcher.c:197-245` gives each sandbox a private netns with loopback
only, so any outbound connection must be proxied by the platform. The IPv6 work
(`tempest_ipv6.md`) requires IPv6-first sockets, IPv4-mapped address handling,
and DNS resolution that prefers AAAA but falls back to A.

This part builds the security-critical core: the policy and dialer. The
capability server, granting, rate limits, and audit are `M4-09b`.

## Goal

A reviewed, unit-tested policy that rejects SSRF targets, an IPv6-first resolver
that is safe against rebinding, and a dialer that only connects to addresses the
policy has checked. No capnp surface yet.

## Requirements

R1. `internal/server/main/ipnet.go`: `networkPolicy` with
   `Check(host string) error`. Reject empty/invalid hosts and a denylist:
   loopback, link-local, RFC1918, `::1`, `fe80::/10`, `fc00::/7`, multicast,
   unspecified, and the server's own addresses. Allow private networks only when
   the `ALLOW_PRIVATE_NETWORK` setting is on (default off).
R2. Normalise IPv4-mapped IPv6 (`::ffff:127.0.0.1`) with `addr.Unmap()` before
   checking - this is the classic bypass.
R3. Resolution: if the host is an IP literal, use it directly; otherwise
   `net.DefaultResolver.LookupIPAddr`, prefer IPv6, fall back to IPv4. Return
   the resolved, policy-checked addresses to the caller.
R4. Dialer: `net.Dialer{Timeout: 30s, KeepAlive: ...}`, dial the already-checked
   resolved IP, never the hostname. Sequential happy-eyeballs (IPv6 then IPv4)
   is fine.
R5. DNS rebinding: resolve, check every address, then dial the checked address;
   never re-resolve at connect time.
R6. TLS: apps do their own TLS over the byte stream; the platform does not
   terminate. Document that the platform sees plaintext for non-TLS protocols.
R7. No `ip.IpNetwork` capability server and no powerbox wiring in this part.

## Design

```go
func (p networkPolicy) CheckAddr(addr netip.Addr) error {
    addr = addr.Unmap()
    switch {
    case addr.IsLoopback(), addr.IsPrivate(), addr.IsLinkLocalUnicast(),
         addr.IsMulticast(), addr.IsUnspecified():
        return errDenied
    }
    return nil
}
```

`Check(host)` first tries `netip.ParseAddr`; if that fails it resolves, then
checks every result. The dial path calls `CheckAddr` again on the selected
address so a future caller cannot skip it.

## Steps

1. `internal/server/main/ipnet.go`: policy + resolver + dialer.
2. `pkg/exp/ip`: any missing helpers (stream adapters).
3. Settings: `ALLOW_PRIVATE_NETWORK` (default false).
4. Tests.
5. `make build`.

## Tests

- `TestDenylistLoopback` (v4 and v6, including `::ffff:127.0.0.1`).
- `TestDenylistPrivateRanges`.
- `TestAllowPrivateWhenConfigured`.
- `TestResolvePrefersIPv6`: fake resolver returns AAAA + A; assert AAAA first.
- `TestResolveFallsBackToIPv4`.
- `TestResolveRejectsDeniedAddress`.
- `TestConnectTimeout`.
- `TestDialUsesCheckedAddress` (rebinding simulation).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: a test helper resolves a hostname with both A and AAAA records and
  asserts the IPv6 address is tried first; `127.0.0.1` is refused by the policy.

## Pitfalls

- `net.Dial` on a hostname resolves and connects in one step, bypassing the
  denylist. Always resolve first, check every address, then dial the checked
  address.
- DNS rebinding: never re-resolve at connect time.
- The sandbox has no DNS; resolution happens platform-side, which is a privacy
  consideration - audit it in `M4-09b`.
- `IpRemoteHost` capabilities are not persistent; do not try to save them.

## Implementation notes

Status: implemented on `step/M4-09a-ip-network-policy`, merged to `main`.
`./scripts/run-tests.sh` and `make build` pass. The manual DoD check is covered
by `TestResolvePrefersIPv6` (a dual-stack name yields the AAAA address first)
and `TestDenylistLoopback` (loopback is refused); no privileged run was needed.

### What exists now

`internal/server/main/ipnet.go` (330 lines):

- `networkPolicy` (58-62) holds the settings source, an `addrResolver` (for
  tests) and the server's own interface addresses. `newNetworkPolicy(src
  settings.Source)` (66-78) builds it from the live settings source and
  `localAddresses()` (79-101).
- `allowPrivate` (102-113) reads `ALLOW_PRIVATE_NETWORK` on every check, so
  flipping the setting applies to the next connection without a restart (the
  setting is **not** in `restartRequiredSettings`).
- `Check(host)` (114-121) is R1's gate: an IP literal is parsed and checked
  directly; a name is resolved and every answer is checked.
  `CheckAddr(addr)` (122-127) is the per-address gate (capitalized so M4-09b
  and the dial path can re-check a selected address). `checkAddr` (128-159)
  does the work: `Unmap().WithZone("")` first, then refuse unspecified,
  loopback, link-local unicast/multicast, interface-local multicast, multicast
  and `255.255.255.255`; refuse `IsPrivate()` unless `allowPrivate`; refuse any
  address in `selfAddrs`.
- `resolve(ctx, host)` (160-208) is R3: literal -> check -> return; otherwise
  validate the name (`validHostName`, 225-279), `LookupIPAddr`, dedupe,
  **check every answer** (one denied answer refuses the whole name), then
  stable-sort IPv6 first. `parseHostLiteral` (209-224) accepts the bracketed
  `[::1]` form.
- `policyDialer` (272-276, `newPolicyDialer` 281-299) and its `DialContext(ctx,
  host, port uint16) (net.Conn, netip.Addr, error)` (300-330): `resolve`, then
  for each checked address re-check with `CheckAddr`, dial
  `net.JoinHostPort(addr.String(), port)` with a `net.Dialer{Timeout: 30s,
  KeepAlive: 30s}` and the same 30s bound on the whole call. It returns the
  address actually dialed (M4-09b's audit row needs it).
- The TLS/plaintext documentation is the package comment at the top of the
  file (R6).

`capnp/settings.capnp`: `ALLOW_PRIVATE_NETWORK` (bool, default false) appended to
`adminSettings`; `env.sh.example` documents it. No database schema change, so
no legacy-import mapping.

Tests in `internal/server/main/ipnet_test.go` (386 lines): the nine named
tests plus `TestDenylistServerOwnAddresses` and
`TestDialFallsBackFromIPv6ToIPv4`. `internal/server/settings/settings_test.go`
asserts the new setting's false default. RED was proven by mutation of
`ipnet.go`: loopback case removed, private case disabled, all-answers check
narrowed to the first answer, IPv6 sort disabled, second resolve added to
`DialContext`, per-dial timeout removed, IPv4 fallback removed, and
`allowPrivate` forced false — each failed its named test.

### Deviations

1. **R2's Unmap is defence in depth, not the fix it was when written.** On Go
   1.27 the `netip` predicates already unmap IPv4-mapped addresses (`IsLoopback`
   and `IsPrivate` on `::ffff:127.0.0.1` / `::ffff:10.0.0.1` return true
   without it; probed). `checkAddr` still calls `Unmap().WithZone("")` first so
   the behaviour does not depend on that property of the stdlib, and the tests
   assert the observable result (`::ffff:127.0.0.1` refused,
   `::ffff:169.254.1.1` refused, `::ffff:10.0.0.1` allowed only with the
   setting on). Removing the `Unmap` call alone is therefore not a RED for
   these tests; the loopback test's RED is removing the loopback case.
2. **`Check(host string) error` keeps R1's signature; the resolved addresses
   come from `resolve(ctx, host)` (R3).** The Design sketch had `Check` resolve
   internally; that returns no addresses, so the dialer uses `resolve` directly
   and `Check` is the thin "may I talk to this host at all" gate M4-09b's
   `getRemoteHost` calls. The check-every-answer and IPv6-first rules live in
   `resolve` so both paths share them.
3. **One denied answer refuses the whole hostname.** R3 did not say whether a
   name resolving to `[public, 127.0.0.1]` should skip the denied address or
   fail. Failing is the rebinding-safe choice and is what
   `TestResolveRejectsDeniedAddress` asserts.
4. **`ALLOW_PRIVATE_NETWORK` opens RFC 1918 and `fc00::/7` only.** Loopback,
   link-local, multicast, unspecified, `255.255.255.255` and the server's own
   addresses stay refused when it is on (R1 lists them separately from private
   ranges).
5. **Host validation is a small local rule, not the resolver.** `validHostName`
   rejects empty strings, `host:port`, URLs, whitespace, labels over 63 bytes,
   names over 253 bytes, and a numeric last label (a malformed IPv4 literal);
   anything else is handed to `LookupIPAddr`. A single-label name like
   `localhost` is syntactically accepted and then refused by the address
   check.
6. **`pkg/exp/ip` needed no helper in this part, and `M4-09b` added none.**
   Its existing `ConnectTCP` adapts an `IpPort` capability to
   `io.ReadWriteCloser`; nothing in the policy/dialer path touches it.
   `M4-09b` reuses `pkg/exp/util/bytestream.FromWriteCloser` for the write
   direction and pumps the read direction itself (it must count bytes for its
   audit row), so no `net.Conn` adapter was needed anywhere.
7. **Self-address refusal is best-effort.** `localAddresses()` reads
   `net.InterfaceAddrs()` once at construction and ignores an error; the
   loopback/private denylist still applies if it fails. A policy built as a
   zero value (tests) has none.
