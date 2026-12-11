# M4-09 - IP network capabilities

Milestone: M4 - App platform APIs
Plan item: M4.9
Depends on: M4-04 (powerbox, for granting), M0-07
Blocks: M6-02, M6-04
Size: 5-6 days

## Context

`capnp/ip.capnp` defines `IpNetwork`, `IpInterface`, `IpRemoteHost` (read the
file for exact methods). `pkg/exp/ip/` has a single Go file with a helper but no
capability server. `c/sandbox-launcher.c:195-238` gives each sandbox a private
netns with loopback only, so any outbound connection must be proxied by the
platform through a capability.

This is how apps fetch feeds (ttrss), call webhooks, or reach SMTP. Without it,
ttrss cannot do anything useful.

The IPv6 work (`tempest_ipv6.md`) requires: IPv6-first sockets, IPv4-mapped
address handling, and DNS resolution that prefers AAAA but falls back to A.

## Goal

An app holding an `IpNetwork` capability can resolve and connect to hosts the
user approved, over IPv4 and IPv6, with the connection proxied through the
platform. Grants are explicit, revocable, and audited.

## Requirements

R1. `internal/server/main/ipnet.go`: `ipNetworkImpl{server, grainID, accountID,
   policy}` implementing `ip.IpNetwork`:
   - `getRemoteHost(host, port)` -> an `IpRemoteHost` capability
   - reject empty/invalid host, port out of range, and hosts on a denylist
     (loopback, link-local, RFC1918, `::1`, `fe80::/10`, `fc00::/7`, multicast,
     and the server's own addresses) unless the policy allows private networks
     (a setting, default off) - this is SSRF protection and is not optional.
R2. `IpRemoteHost.connect()` returns a `ByteStream` pair backed by a real
   `net.Dial`. Use `net.Dialer{Timeout: 30s}` and `KeepAlive`. Resolution:
   - if the host is an IPv6 literal, dial it directly
   - else resolve with `net.DefaultResolver.LookupIPAddr` and prefer IPv6
     addresses, falling back to IPv4; dial the first that connects (happy
     eyeballs, sequential is fine)
   - record the resolved address in the audit log
R3. `IpInterface` (if the schema has it): implement `getNetwork` returning the
   granted `IpNetwork`, or return `Unimplemented` with a message if the schema's
   shape makes it redundant - read `capnp/ip.capnp` first and follow it.
R4. Granting: the capability is delivered through the powerbox (`M4-04`) or the
   manifest's `powerboxApis`; the user must approve a descriptor naming the
   host(s). Do not hand out an unrestricted `IpNetwork` implicitly.
R5. Rate limits: 100 connections/minute per grain, 20 concurrent; exceeding
   returns `Failed`.
R6. Audit: one `auditLog` row per connection (grain, host, port, resolved IP,
   bytes up/down on close). Truncate host length.
R7. TLS: apps do their own TLS over the byte stream; the platform does not
   terminate. Document that the platform sees plaintext for non-TLS protocols.
R8. IPv4-mapped IPv6 addresses (`::ffff:127.0.0.1`) must be normalised and
   subject to the same denylist - this is the classic bypass.

## Design

```go
func (n ipNetworkImpl) GetRemoteHost(ctx context.Context, p ip.IpNetwork_getRemoteHost) error {
    host, _ := p.Args().Host(); port := p.Args().Port()
    if err := n.policy.Check(host); err != nil { return err }
    rh := ip.IpRemoteHost_ServerToClient(remoteHostImpl{host: host, port: port, n: n})
    res, _ := p.AllocResults(); return res.SetHost(rh)
}
```

Denylist check: parse with `netip.ParseAddr`; use `addr.Unmap()` before
checking `IsLoopback`, `IsPrivate`, `IsLinkLocalUnicast`, `IsMulticast`,
`IsUnspecified`.

## Steps

1. `internal/server/main/ipnet.go`: implementations + policy.
2. `pkg/exp/ip`: any missing helpers (dialer, stream adapters).
3. Wire into powerbox/manifest grant path.
4. Settings: `ALLOW_PRIVATE_NETWORK` (default false).
5. `make build`.

## Tests

- `TestDenylistLoopback` (v4 and v6, including `::ffff:127.0.0.1`).
- `TestDenylistPrivateRanges`.
- `TestAllowPrivateWhenConfigured`.
- `TestResolvePrefersIPv6`: fake resolver returns AAAA + A; assert the AAAA is
  dialled first.
- `TestResolveFallsBackToIPv4`.
- `TestConnectTimeout`.
- `TestRateLimit`.
- `TestAuditRowOnClose`.
- `TestInvalidPortRejected`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: ttrss subscribes to an IPv6-only feed and an IPv4-only feed; both
  work; a request to `127.0.0.1:22` is refused and audited.

## Pitfalls

- `net.Dial` on a hostname resolves and connects in one step, bypassing your
  denylist. Always resolve first, check every address, then dial the checked
  address. This is the difference between a denylist and a decoration.
- DNS rebinding: resolve, check, dial the *resolved IP*, never re-resolve at
  connect time.
- The sandbox has no DNS; resolution happens platform-side, which is also a
  privacy consideration - audit it.
- `IpRemoteHost` capabilities are not persistent; do not try to save them.
- Do not implement this before `M4-04`; without the powerbox there is no consent
  UI, and handing out network access silently defeats the sandbox.
