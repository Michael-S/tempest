# M17-20 - UDP support in IpNetwork

Milestone: M17 - Sandstorm parity completion
Plan item: M17.20
Depends on: M4-09a, M4-09b
Blocks: nothing
Size: 2-3 days
Status: planned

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
