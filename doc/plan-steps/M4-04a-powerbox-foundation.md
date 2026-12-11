# M4-04a - Powerbox foundation: design, registries, descriptor matching

Milestone: M4 - App platform APIs
Plan item: M4.4 (part a of three; parts b/c are `M4-04b`/`M4-04c`)
Depends on: M4-02b, M4-03a
Blocks: M4-04b, M4-04c
Size: 4-5 days (design review is the gate)

## Context

The powerbox is how an app asks the user to choose a capability: "open a file",
"pick a contact", "grant me a grain". It is the single largest compatibility
gap (plan section 5, M4.4) and the riskiest item. The offer and request paths
are `M4-04b`/`M4-04c`; this part builds the shared, testable foundation they
both need.

What exists:

- `capnp/powerbox.capnp`: `PowerboxDescriptor{tags :List(Tag{id, value}),
  quality}`, `PowerboxDisplayInfo{title, verbPhrase, description}`,
  `PowerboxTag` conventions.
- `capnp/grain.capnp:454+` `SessionContext`: `offer @2`, `request @3`,
  `claimRequest @7`.
- `UiView.ViewInfo.matchRequests` - which descriptors a grain can fulfil.
- The shell is a wasm app in `internal/browser/main`; the grain iframe is a
  different origin, so all cross-origin communication is `postMessage`.

Sandstorm's protocol: the app posts
`{powerboxRequest: {rpcId, query: [base64 packed descriptors], saveLabel}}` to
`window.parent`; the shell shows a picker, then posts back
`{powerboxResponse: {rpcId, token}}`; the app calls
`claimRequest(token, permissions)`.

## Goal

A reviewed `doc/powerbox.md`, the capnp types both paths use, server-side
registries with expiry and session binding, and a well-tested descriptor
matcher. No user-visible behaviour yet.

## Requirements

R0. **Design gate**: before coding, write `doc/powerbox.md` covering token
   format, the offer/request registries, the iframe message schema, the
   picker's capability sources, and the failure modes. Get it reviewed. The
   rest of M4-04 assumes that note exists.
R1. `capnp/external.capnp` additions (append only):
   `ExternalApi.events @3 () -> (events :ServerEvents)`,
   `ServerEvents.offer @0 (offer :OfferInfo)`,
   `OfferInfo{token, title, verbPhrase, description, tags}`,
   `ExternalApi.acceptOffer(token, action)`,
   `ExternalApi.beginPowerboxRequest(...)`. Regenerate with `make build`.
R2. `internal/server/main/powerbox.go`: per-server `offerRegistry` and
   `requestRegistry` entry types, keyed by random 128-bit tokens, bound to
   `(accountID, grainID, sessionID)`, each with `expires time.Time`. Entries
   hold `capnp.Client` refs and must release them when removed.
R3. Expiry: offers and request tokens live 10 minutes. A sweeper (or
   check-on-access, documented) removes and releases expired entries. Request
   tokens are single-use.
R4. `powerbox.DescriptorMatches(query, candidate)` per
   `capnp/powerbox.capnp:115-154`: tags match by id and value; lists of structs
   are sets; `quality` is a preference, not a filter. Descriptor `value` is
   `AnyPointer`; canonicalise before comparing.
R5. Tokens are bearer secrets: never log them, and store only hashes where they
   outlive the process. Registry tokens are in-memory only in this part.
R6. No delivery to the shell and no `SessionContext` methods yet; those are
   parts b/c.

## Design

```go
type offer struct {
    token   string
    account types.AccountID
    grain   types.GrainID
    session string
    perms   []bool
    desc    powerbox.PowerboxDescriptor
    info    powerbox.PowerboxDisplayInfo
    cap     capnp.Client
    expires time.Time
}
```

Message schema (documented in `doc/powerbox.md`):

```json
{"powerboxRequest": {"rpcId": "abc", "query": ["<base64 packed descriptor>"], "saveLabel": {"defaultText": "..."}}}
{"powerboxResponse": {"rpcId": "abc", "token": "<request token>"}}
{"powerboxError": {"rpcId": "abc", "message": "..."}}
```

## Steps

1. `doc/powerbox.md` design note (gate).
2. `capnp/external.capnp`: `ServerEvents`, `OfferInfo`, `acceptOffer`,
   `beginPowerboxRequest`; `make build`.
3. `internal/server/main/powerbox.go`: registries, expiry, token generation,
   release.
4. `internal/server/main/powerbox_match.go`: `DescriptorMatches`.
5. `make build`.

## Tests

- `TestDescriptorMatches` (table-driven, at least 20 cases from the schema doc).
- `TestDescriptorMatchesIgnoresQuality`.
- `TestOfferRegistryExpiry`: an expired offer is gone and its capability is
  released.
- `TestRequestRegistrySingleUse`.
- `TestRegistryTokenBoundToSession`: a token from another session is rejected.
- `TestPowerboxTokenNotLogged` (capture the logger).

## Definition of done

- Design note reviewed and merged.
- `./scripts/run-tests.sh` passes; `make build` passes.
- No user-visible behaviour changes; the registries are exercised only by tests.

## Pitfalls

- Descriptor `value` is `AnyPointer`; comparing requires canonicalisation.
  Compare tag lists as sets, not ordered lists.
- Do not use `postMessage(..., "*")` anywhere, even in the foundation's message
  schema documentation; make the exact-origin rule explicit.
- Registry entries hold capability references; forgetting to release on expiry
  leaks clients and can keep a container alive.
- Do not invent request ordinals - read `capnp/grain.capnp:454-560`.
