# M4-09b - IP network capability server and granting

Milestone: M4 - App platform APIs
Plan item: M4.9 (part b of two; part a is `M4-09a`)
Depends on: M4-09a, M4-04c (powerbox)
Blocks: M6-02, M6-04
Size: 3 days

## Context

`capnp/ip.capnp` defines `IpNetwork`, `IpInterface`, `IpRemoteHost` (read the
file for exact methods). `pkg/exp/ip/` has a helper (`ConnectTCP`, an
`IpPort` -> `io.ReadWriteCloser` adapter) but no capability server and no
`net.Conn` -> `Util.ByteStream` adapter; adding that adapter is part of this
step. `M4-09a` provides the policy, resolver, and dialer in
`internal/server/main/ipnet.go`: `newNetworkPolicy(src settings.Source)`
(with `Check(host)`, `CheckAddr(addr)` and `resolve(ctx, host)`, all
reading `ALLOW_PRIVATE_NETWORK` live) and
`newPolicyDialer(policy).DialContext(ctx, host, port uint16)
(net.Conn, netip.Addr, error)`, which resolves, re-checks and dials the
checked addresses IPv6-first within a 30s bound and returns the address it
actually dialed (use it for R5's `resolved IP` column). One denied DNS answer
refuses the whole name, and the policy already refuses loopback, link-local,
multicast, unspecified, `255.255.255.255` and the server's own addresses. This
part exposes them to apps and enforces consent, limits, and audit.

ttrss is the compatibility driver: without this it cannot fetch feeds.

## Goal

An app holding a user-granted `IpNetwork` capability can resolve and connect to
approved hosts over IPv4/IPv6 through the platform. Grants are explicit,
revocable, rate-limited, and audited.

## Requirements

R1. `ipNetworkImpl{server, grainID, accountID, policy}` implementing
   `ip.IpNetwork`:
   - `getRemoteHost(host, port)` -> an `IpRemoteHost` capability, after
     `M4-09a`'s policy check; reject empty/invalid host and out-of-range port
   - `IpRemoteHost.connect()` returns a `ByteStream` pair backed by
     `M4-09a`'s dialer; record the resolved address.
R2. `IpInterface` (if the schema has it): implement `getNetwork` returning the
   granted `IpNetwork`, or return `Unimplemented` with a message if the schema's
   shape makes it redundant - read `capnp/ip.capnp` first and follow it.
R3. Granting: the capability is delivered through the powerbox (`M4-04c`) or the
   manifest's `powerboxApis`; the user must approve a descriptor naming the
   host(s). Do not hand out an unrestricted `IpNetwork` implicitly.
R4. Rate limits: 100 connections/minute per grain, 20 concurrent; exceeding
   returns `Failed`.
R5. Audit: one `auditLog` row per connection (grain, host, port, resolved IP,
   bytes up/down on close; truncate host length).
R6. `IpRemoteHost` capabilities are not persistent; do not save them.
R7. Run the policy check on every `getRemoteHost` and again on the selected
   address in `connect`; never trust a capability granted earlier.

## Design

```go
func (n ipNetworkImpl) GetRemoteHost(ctx context.Context, p ip.IpNetwork_getRemoteHost) error {
    host, _ := p.Args().Host(); port := p.Args().Port()
    if err := n.policy.Check(host); err != nil { return err }
    rh := ip.IpRemoteHost_ServerToClient(remoteHostImpl{host: host, port: port, n: n})
    res, _ := p.AllocResults(); return res.SetHost(rh)
}
```

The audit row is written on close so byte counts are final; write a second row
on connect failure with the error reason (no byte counts).

## Steps

1. `internal/server/main/ipnet.go`: capability servers + rate limiter + audit.
2. Wire into the powerbox/manifest grant path.
3. Tests.
4. `make build`.

## Tests

- `TestGetRemoteHostRejectsDeniedHost`.
- `TestInvalidPortRejected`.
- `TestRateLimit`.
- `TestConcurrentLimit`.
- `TestAuditRowOnConnectFailure`.
- `TestAuditRowOnClose`.
- `TestIpNetworkRequiresPowerboxGrant`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: ttrss subscribes to an IPv6-only feed and an IPv4-only feed; both
  work; a request to `127.0.0.1:22` is refused and audited.

## Pitfalls

- Do not implement this before `M4-04c`; without the powerbox there is no
  consent UI, and handing out network access silently defeats the sandbox.
- The capability is per-grain, not per-session; do not recreate it per request.
- Audit must not log full URLs or credentials, only host/port/resolved IP and
  byte counts.
- A connection that never closes must still be audited on process shutdown or
  timeout; do not leak the "open" state forever.
