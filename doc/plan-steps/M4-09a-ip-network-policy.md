# M4-09a - IP network policy and dialer

Milestone: M4 - App platform APIs
Plan item: M4.9 (part a of two; part b is `M4-09b`)
Depends on: M0-07
Blocks: M4-09b
Size: 2-3 days

## Context

`c/sandbox-launcher.c:195-238` gives each sandbox a private netns with loopback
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
