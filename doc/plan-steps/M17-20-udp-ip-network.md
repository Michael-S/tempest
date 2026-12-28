# M17-20 - UDP support in IpNetwork

Milestone: M17 - Sandstorm parity completion
Plan item: M17.20
Depends on: M4-09a, M4-09b
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

`IpNetwork` currently proxies TCP `connect` with policy checks, address
validation, byte limits, and audit rows (`internal/server/main/ipnetwork.go`,
`ipnet.go`). `capnp/ip.capnp` includes `getUdpPort`; UDP is not implemented
(TCP only, `doc/develop/sandbox.md`). Sandbox network is loopback-only. Line
numbers are as of Tempest commit `9e1fb85`.

## Goal

An app can obtain a UDP port capability for approved destinations, send/receive
datagrams through the server's policy-enforcing relay, and have UDP traffic
audited and limited like TCP.

## Requirements

R1. Implement the schema's `getUdpPort` method (append fields only if the
   existing schema needs a new destination/port parameter; use ordinals from
   the current schema) returning a UDP port capability. Validate host/port with
   the existing IP policy; reject loopback/private/unspecified/multicast and
   server addresses unless policy explicitly allows.
R2. Relay datagrams through a server-managed UDP socket keyed by grain/session
   and destination. Enforce per-grain/session byte and packet limits, queue
   bounds, idle timeout, and maximum concurrent sockets; never block the capnp
   call while waiting for packets. A datagram from an unexpected source is
   dropped; only replies from the approved destination are delivered.
R3. Audit one row per connection/session (host, port, resolved address, byte
   and packet counts, error) with bounded host length and redacted errors,
   mirroring `auditActionNetworkConnect`. Do not log payloads. Record DNS
   resolution pinning/refresh rules consistently with TCP.
R4. Clean up sockets on capability release, session end, server shutdown, and
   timeout. A revoked/removed grant invalidates the port on the next operation
   (use the M17-16 registry if available, otherwise a session-scoped callback).
R5. Update sandbox/hardening docs and `doc/develop/api-compat.md` to say UDP is
   supported; add a privileged or fake-network test that proves policy
   enforcement and no host loopback leakage.

## Design

Use `net.ListenUDP`/`net.DialUDP` with a `net.PacketConn` wrapper holding
atomic counters and a bounded receive buffer. Model `udpPort` as a capnp
server with a `Send`-style method matching the schema; delivered replies are
buffered for the app to receive or exposed via a callback. Separate the policy
resolver from the socket so tests can use an in-memory resolver and a local
UDP test server. Reuse `ipnet`'s allow/deny predicates rather than duplicating
address checks.

## Steps

1. Add `udpPort` implementation and policy/audit integration.
2. Add lifecycle/registry cleanup and limits.
3. Wire into session context/network capability request.
4. Add tests and docs.

## Tests

- `TestUDPPortPolicyRejectsLoopbackAndPrivate`.
- `TestUDPPortRelaysOnlyApprovedDestination`.
- `TestUDPPortLimitsBytesPacketsAndConcurrency`.
- `TestUDPPortAuditRecordsNoPayload`.
- `TestUDPPortReleaseClosesSocketAndTimesOut`.
- `TestUDPPortRevokedGrantDeniedOnNextSend`.

## Legacy import parity

No database schema change; no import mapping. Settings/limits use existing
network policy/settings; state that imported grains use defaults.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Socket tests bind local ephemeral ports and are skipped only on a documented
environment restriction, not on generic errors.

## Pitfalls

- Never forward a datagram from a source other than the approved destination
  (reflection/amplification risk).
- Do not hold the server state lock during socket reads/writes.
- UDP has no connection handshake; apply policy on every datagram/session and
  rate-limit packet floods.

## Implementation notes

Implemented 2026-12-27. No capnp append was needed: `capnp/ip.capnp` already
has `IpRemoteHost.getUdpPort(portNum) -> (port: UdpPort)` and
`UdpPort.send(message, returnPort)`, so no ordinal moved. No database schema
change, so `import.go` and the `M7-05a` parity table are unchanged; no new
settings.

What was built:

- `internal/server/main/ipnetwork_udp.go` (new, 852 lines) holds the UDP
  capability: `udpDialer`/`policyUDPDialer` (97/107, the dial seam; production
  resolves and policy-checks through M4-09a and binds an ephemeral wildcard
  socket of the pinned address's family), `udpLimits` (170,
  `admit`/`acquireSocket` 200-274), `udpSocketSet` (271, `closeAll` 315-343),
  `udpPortImpl` (330, `Send` 377-441, `ensureSocket` 442-496,
  `teardown`/`revoke`/`Shutdown` 497-527), `ipRemoteHostImpl.getUDPPort`
  (344-376, called by `GetUdpPort` in `ipnetwork.go`), `udpSocket` (529,
  `touch` 611-627, `readLoop` 628-663, `deliverLoop` 664-676, `deliver`
  677-703, `setReturnPort` 704-723, `send` 724-741, `discard` 742-763,
  `finish` 764-798), `udpSourceMatches` (799-814), and audit
  `writeUDPSocket`/`writeUDPFailure`/`writeUDPAudit` (815-852) on the new
  `network.udp` action.
- `internal/server/main/ipnetwork.go`: `ipNetworkImpl` gains `sessionID`
  (319-330); `GetUdpPort` (441-448) delegates to `getUDPPort`; `writeIPAudit`
  (688-694) now shares `writeNetworkAudit(action, ...)` (696-713).
- `internal/server/main/powerbox.go`: `beginNetworkCapabilityRequestForGrain`
  passes the approving session id into `ipNetworkImpl` (line 1577).
- `internal/server/main/server.go`: new `udpDialer`/`udpLimits`/`udpSockets`/
  `udpIdleTimeout` fields (238-246), constructed in `newServer` (429-431),
  and `Release` calls `udpSockets.closeAll()` (2078) after
  `revokeCapabilities` and `ipConns.closeAll()`, before closing the database.
- Tests: `internal/server/main/ipnetwork_udp_test.go` (637 lines) adds the six
  named tests with a `fakeUDPDialer` that hands out real loopback UDP sockets
  while reporting a public resolved address, so the policy check passes and a
  local UDP socket plays the approved destination. Socket tests bind
  ephemeral loopback ports and are not skipped.
  `TestInvalidPortRejected` in `ipnetwork_test.go` lost its pre-M17-20
  `getUdpPort == Unimplemented` assertion and now asserts port 0 is refused
  for UDP.
- Docs updated in the code commit: `doc/develop/api-compat.md`,
  `doc/develop/sandbox.md`, `doc/hardening.md`, `doc/powerbox.md` and
  `doc/roadmap.md` now say TCP and UDP are proxied and describe the UDP
  limits, audit, reply and revocation rules.

Deviations (numbered):

1. **No capnp append.** R1 allowed one only if the schema lacked a
   destination/port parameter; `getUdpPort(portNum)` and
   `UdpPort.send(message, returnPort)` already exist.
2. **Replies use the schema's `returnPort` callback.** `UdpPort` has no
   receive method, so the platform delivers a datagram from the pinned
   destination by calling `returnPort.send(reply)` (no returnPort passed; the
   app can send again on its `UdpPort`). The latest returnPort a socket is
   given wins; a reply with no callback registered is dropped. Delivery is
   bounded by a 10 s per-callback deadline.
3. **UDP audit action is `network.udp`.** R3 said to mirror
   `auditActionNetworkConnect`; UDP writes its own action with the same detail
   shape (`proto=udp host=... port=... resolved=... up=... down=...
   packets_out=... packets_in=... dropped=... duration=... error=...`) and the
   same bounded/folded host. One row per socket lifetime plus a failure row per
   refused send; payloads are never logged.
4. **Limits are constants, not settings.** R2 left the values open; the
   implementation uses 600 packets/minute and 1 MiB/minute per grain/session
   (packet/byte budgets), 20 open sockets per grain/session, a 64-datagram
   receive queue per socket (drops when full), 65507-byte maximum datagram,
   60 s idle timeout (server field overridable only for tests), and a 10 s
   reply-delivery timeout. No new setting or migration.
5. **Resolution pinning.** The destination is resolved and policy-checked when
   the socket opens (like TCP's per-connection dial), pinned for the socket's
   lifetime, and the policy is re-checked on the pinned address on every
   datagram; a timed-out/released/revoked socket re-resolves on its next send.
   The relay socket is unconnected (bound `udp4`/`udp6` wildcard ephemeral), so
   the source check is in userspace and testable: `udpSourceMatches` drops
   anything that is not the pinned destination address and port.
6. **`getUdpPort` validates at creation.** Unlike `getTcpPort`, which only
   refuses port 0 and lets `connect` run the policy, R1 asked `getUdpPort` to
   reject denied hosts; it checks the allowlist, resolves and policy-checks
   under `dialTimeout` before returning the capability.
7. **Revocation and session keys.** `ipNetworkImpl` gained `sessionID` from
   the powerbox binding; each `UdpPort` is registered with M17-16's
   `trackCapability` keyed by grain/account/session, so grant removal, session
   revocation, account disable/delete and server shutdown revoke it, close its
   socket and refuse the next `send` with "this capability has been revoked".
8. **Test dialer seam.** The production `policyUDPDialer` refuses loopback, so
   tests inject a `fakeUDPDialer` that returns a real loopback socket plus a
   public resolved address; this keeps the socket tests unprivileged and still
   exercises the real socket read/write/queue/filter paths.

Tests: the six named tests
(`TestUDPPortPolicyRejectsLoopbackAndPrivate`,
`TestUDPPortRelaysOnlyApprovedDestination`,
`TestUDPPortLimitsBytesPacketsAndConcurrency`,
`TestUDPPortAuditRecordsNoPayload`,
`TestUDPPortReleaseClosesSocketAndTimesOut`,
`TestUDPPortRevokedGrantDeniedOnNextSend`). RED proven by seven mutations:
disabling the source filter, the getUdpPort policy check, the packet-rate
check, the lifecycle-revoked check in `Send`, the idle timer reset (to one
hour), the finish audit write and the capability-teardown socket close. The
idle-timer mutation of the initial `AfterFunc` alone is masked because `touch`
re-arms on send; the effective mutation is the `Reset` call.
`make build`, `./scripts/run-tests.sh -count=1 -timeout 30m` and
`./scripts/doc-check.sh` pass (the new UDP tests also pass under `-race`).
Not run: a manual test-app/Wekan UDP journey (needs an installed launcher and
an app that uses `UdpPort`); the policy, relay, filtering, limits, audit,
release/timeout and revocation seams are test-covered. No database migration;
next free migration version stays **26**.
