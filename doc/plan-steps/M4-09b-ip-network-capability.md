# M4-09b - IP network capability server and granting

Status: implemented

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

R1. `ipNetworkImpl{server, grainID, accountID, hosts}` implementing
   `ip.IpNetwork`, with the shape `capnp/ip.capnp` actually defines (the
   earlier draft of this step described a `getRemoteHost(host, port)` /
   `IpRemoteHost.connect()` shape that does not exist):
   - `getRemoteHost(address :IpAddress)` -> an `IpRemoteHost` capability, after
     `M4-09a`'s policy check on the address; the address must be one the user
     approved (a name grant does not imply its addresses)
   - `getRemoteHostByName(address :Text)` -> an `IpRemoteHost`, after the
     allowlist check and `M4-09a`'s resolution/policy check
   - `IpRemoteHost.getTcpPort(portNum :UInt16)` -> a `TcpPort`; reject port 0,
     and report `getUdpPort` as `Unimplemented` (closed by `M17-20`, which
     implements UDP; see its Implementation notes)
   - `TcpPort.connect(downstream :Util.ByteStream) -> (upstream :Util.ByteStream)`
     dials through `M4-09a`'s dialer and records the resolved address.
R2. `IpInterface` is inbound-only in the schema (`listenTcp`/`listenUdp`, no
   `getNetwork`), so it is **not** served: binding a listener on the server's
   own addresses is a different capability with a different policy, and nothing
   in this step or its dependents needs it. Release 1 grants outbound access
   only.
R3. Granting: the capability is delivered through the powerbox (`M4-04c`); the
   user approves a descriptor naming the host(s) in the shell's picker. Do not
   hand out an unrestricted `IpNetwork` implicitly, and refuse an empty host
   list. `SessionContext.request` stays unimplemented, so the app obtains it the
   same way as any other powerbox capability (`claimRequest`).
R4. Rate limits: 100 connections/minute per grain, 20 concurrent; exceeding
   returns `Failed`.
R5. Audit: one `auditLog` row per connection (grain, host, port, resolved IP,
   bytes up/down on close; truncate host length).
R6. `IpRemoteHost` capabilities are not persistent; do not save them.
R7. Run the policy check on every `getRemoteHost` and again on the selected
   address in `connect`; never trust a capability granted earlier.

## Design

```go
func (n ipNetworkImpl) GetRemoteHostByName(ctx context.Context, p ip.IpNetwork_getRemoteHostByName) error {
    name, _ := p.Args().Address()
    if !n.hosts.permits(name) { return errNotApproved }
    if _, err := n.server.ipNet.resolve(ctx, name); err != nil { return err }
    return returnHost(n, p.AllocResults, name)   // IpRemoteHost{net: n, host: name}
}
```

The audit row is written on close so byte counts are final; write a second row
on connect failure (and on a limit refusal) with the error reason and no byte
counts.

Granting needs a surface `beginPowerboxRequest` cannot provide: that method
carries the *picked capability* from the caller, and the shell never holds a
host-implemented `IpNetwork`. The shell therefore names the requesting grain and
the approved hosts, and the server serves the capability itself. That is an
append-only `ExternalApi.beginNetworkCapabilityRequest @8`.

## Steps

1. `internal/server/main/ipnetwork.go`: capability servers, host allowlist,
   per-grain limits, byte-stream wiring and audit.
2. `capnp/external.capnp`: `beginNetworkCapabilityRequest @8`, and its server
   implementation in `internal/server/main/powerbox.go` (validate the hosts
   against `M4-09a`'s policy, check the caller's access, register the
   `ipNetworkImpl` as the claimable request).
3. `internal/common/powerbox`: `WantsIpNetwork` / `ParseHostList` (host-buildable
   so the test script covers the shell's pure logic), and the shell's picker
   candidate in `internal/browser/main/{powerbox,view}.go`.
4. Tests, `./scripts/run-tests.sh`, `make build`.

## Tests

- `TestGetRemoteHostRejectsDeniedHost`.
- `TestInvalidPortRejected`.
- `TestIPNetworkRateLimit` (R4's per-minute limit; the step's name `TestRateLimit`
  was already taken by `M4-07`'s email test in the same package).
- `TestConcurrentLimit`.
- `TestAuditRowOnConnectFailure`.
- `TestAuditRowOnClose`.
- `TestIpNetworkRequiresPowerboxGrant`.

Added alongside them: `TestBeginNetworkCapabilityRequestRefusesDeniedHost`,
`TestIPHostAllowlist`, `TestConnectProxiesBytes`,
`TestUpstreamShutdownEndsConnection`, `TestAuditOnServerShutdown`,
`TestIPAuditHostFolding`, and in `internal/common/powerbox`
`TestWantsIpNetwork`, `TestIpNetworkTagSurvivesTheWire`, `TestParseHostList`.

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

## Implementation notes

Implemented on branch `step/M4-09b-ip-network-capability`, commit "M4-09b: IP
network capability server, host allowlist and audit". `./scripts/run-tests.sh`
and `make build` pass (both also passed on the pre-step tree).

### Where it lives (post-step line numbers)

- `internal/server/main/ipnetwork.go` (new, 752 lines) is the whole capability:
  the package comment (1-33) records the four things enforced per call;
  `ipHostAllowlist` / `newIPHostAllowlist` (101-196) is the user-approved host
  set, `canonicalIPHost` (133-151) the single canonicalisation, and
  `checkWithPolicy` (175-196) the approval-time policy run; `ipLimits`
  (`newIPLimits` 198-212, `acquire` 213-241, `takeRateSlotLocked` 242-262) is
  R4, with `checkRateOnly` (263-276) as the test seam that shares the window;
  `ipConnSet` (`closeAll` 297-342) flushes shutdown connections;
  `ipNetworkImpl.GetRemoteHost` (351-374) / `GetRemoteHostByName` (375-400),
  `ipRemoteHostImpl.GetTcpPort` (421-437) / `GetUdpPort` (438-446),
  `tcpPortImpl.Connect` (447-533); the connection itself is `ipConnection`
  (`pump` 534-562, `abandon` 563-568, `finish` 584-613) plus `ipUpstream`
  (615-654); audit is `writeIPConnection` (655-667), `writeIPFailure` (668-682),
  `writeIPAudit` (683-700), `auditHost`/`auditError` (711-736);
  `ipAddressToAddr` (737-752) decodes the schema's big-endian `IpAddress`.
- `internal/server/main/server.go`: the four fields `ipNet`/`ipDialer`/
  `ipLimits`/`ipConns` (160-170), their construction in `newServer` (241-246),
  and `Release`'s `ipConns.closeAll()` (1063-1065).
- `internal/server/main/powerbox.go`: `BeginNetworkCapabilityRequest` (848-937).
  `BeginPowerboxRequest` (771-846) is untouched.
- `capnp/external.capnp`: `beginNetworkCapabilityRequest @8` (`ExternalApi`
  ordinals @0-@8 are now taken; the next free method is @9).
- `internal/common/powerbox/network.go` (68 lines): `IpNetworkTypeID`,
  `WantsIpNetwork`, `ParseHostList`.
- `internal/browser/main/powerbox.go`: the `Network` candidate, `Hosts` state,
  `EditPowerboxHosts`, `PowerboxGrantNetworkRequest`;
  `internal/browser/main/view.go`: `viewNetworkCandidate` (280-327).

### Deviations

1. **R1's schema shape does not exist; the real interface was implemented.**
   `capnp/ip.capnp` has `getRemoteHost(address :IpAddress)`,
   `getRemoteHostByName(address :Text)`, `IpRemoteHost.getTcpPort(portNum)`, and
   `TcpPort.connect(downstream) -> (upstream)`. There is no
   `getRemoteHost(host, port)` and no `IpRemoteHost.connect()`. The step told the
   implementer to read the schema and follow it, and R1 above now states the real
   shape.
2. **`IpInterface` is not served (R2's Unimplemented case).** It is inbound-only
   (`listenTcp`/`listenUdp`) and has no `getNetwork`; there is no listener code
   and nothing grants one.
3. **UDP is not proxied (closed by `M17-20`).** `IpRemoteHost.getUdpPort`
   reported `Unimplemented` in this step. R1 named only `connect`, the
   compatibility matrix needs TCP, and a datagram proxy has no per-connection
   audit row, which is what R5 defines. `M17-20` has since implemented
   `getUdpPort` and `UdpPort.send` with its own `network.udp` audit rows and
   the M17-16 revocation registry; see its Implementation notes.
4. **The grant path needed a new public method.** `beginPowerboxRequest` carries
   the picked capability from the caller, and the shell never holds a
   host-implemented `IpNetwork`, so `pkg/exp/ip`-style capabilities could not be
   passed. `ExternalApi.beginNetworkCapabilityRequest @8` takes the requesting
   grain id and the approved host list instead. The two related design questions
   (this path, and who may approve) were put to the user before implementing; the
   call timed out, so the recommended options were taken: the picker source plus
   the new method, and **any logged-in user** may approve hosts for a grain they
   can reach. The M4-09a policy still refuses loopback, private ranges (unless
   `ALLOW_PRIVATE_NETWORK`), and the server's own addresses, so an approval
   cannot be used to reach the server itself. If a later step decides only admins
   may approve, the check belongs next to the `lookupPermissions` call in
   `BeginNetworkCapabilityRequest` (860-936).
5. **No `net.Conn` -> `Util.ByteStream` adapter was added to `pkg/exp/ip`.**
   `pkg/exp/util/bytestream.FromWriteCloser` already adapts the write direction,
   and the read direction needs a pump that also counts bytes for R5, so it lives
   in `ipConnection.pump`. `pkg/exp/ip` is unchanged.
6. **`TestRateLimit` became `TestIPNetworkRateLimit`.** `internal/server/main`
   already has a `TestRateLimit` (M4-07's email limits), so two identically named
   test functions cannot coexist in the package.
7. **A host grant does not imply its addresses.** `getRemoteHost` (the IpAddress
   form) only accepts a literal the user approved; an app that has a name
   approved must use `getRemoteHostByName`. This keeps the capability to exactly
   what the user consented to.
8. **The host list is typed by the user, not taken from the app's descriptor.**
   `IpNetwork.PowerboxTag` has only an `encryption` field, so a query cannot name
   the hosts it wants; the picker shows an empty host field (with an example) and
   the Grant button stays disabled until something is typed. Documented as
   release-1 behaviour: an app cannot prefill its own host list.
9. **The downstream stream is released by the pump, not by `finish`.** `finish`
   can run on the shutdown goroutine (or from `ipUpstream.Shutdown`) while the
   pump is mid-write; releasing the capability there would be a use-after-free.
   `abandon` covers the two early-failure paths where no pump ever starts.

### Tests

`internal/server/main/ipnetwork_test.go` (new): the seven named tests plus
`TestBeginNetworkCapabilityRequestRefusesDeniedHost`, `TestIPHostAllowlist`,
`TestConnectProxiesBytes`, `TestUpstreamShutdownEndsConnection`,
`TestAuditOnServerShutdown`, `TestIPAuditHostFolding`.
`internal/common/powerbox/network_test.go` (new): `TestWantsIpNetwork`,
`TestIpNetworkTagSurvivesTheWire`, `TestParseHostList`.

RED was proven by mutation of `ipnetwork.go` / `powerbox.go` (restored
byte-for-byte afterwards): allowlist disabled -> `TestGetRemoteHostRejectsDeniedHost`;
per-call policy check disabled -> same test; `ipLimits.acquire` made a no-op ->
`TestIPNetworkRateLimit` and `TestConcurrentLimit`; `writeIPFailure` disabled ->
`TestAuditRowOnConnectFailure`; `writeIPConnection` disabled ->
`TestAuditRowOnClose`; the grain-access check in the grant path disabled ->
`TestIpNetworkRequiresPowerboxGrant`; both "no host was approved" guards
disabled -> `TestBeginNetworkCapabilityRequestRefusesDeniedHost` and
`TestIPHostAllowlist`.

### Not run

The manual DoD (ttrss subscribing to an IPv6-only and an IPv4-only feed, and
`127.0.0.1:22` refused and audited) was **not** run: it needs an installed
launcher, a running `make dev` and a ttrss grain. The equivalent seams are
covered by `TestConnectProxiesBytes` (bytes both ways over a real `net.Pipe`
socket pair), `TestGetRemoteHostRejectsDeniedHost` (loopback refused by the
policy on the capability itself), and `TestAuditRowOnConnectFailure` /
`TestAuditRowOnClose`. The shell picker was type-checked by `make build`
(tinygo/wasm); it was not clicked through in a browser, because release 1 has no
login screen to reach it from and no installed package requests an `IpNetwork`.

No database schema change (the `auditLog` table already existed), so
`internal/server/database/legacy/import.go` is unchanged and the `M7-05a` parity
table gains no row.
