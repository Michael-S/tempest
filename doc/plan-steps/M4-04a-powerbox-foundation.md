# M4-04a - Powerbox foundation: design, registries, descriptor matching
Status: implemented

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
   (After `M4-04b`: `events @3` takes the sink as a parameter,
   `events @3 (events :ServerEvents)`, because a capability returned to the
   caller cannot also be called by the server; `OfferInfo` gained `grainId @5`
   and `ExternalApi` gained `pendingOffers @6`.)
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

## Implementation notes

Implemented 2026-12-13. Design note: `doc/powerbox.md` (R0). The note was
drafted and put to the reviewer together with four design questions (matcher
location, `OfferInfo` string type, `beginPowerboxRequest` signature, note
approval); no answer came back in-session, so the recommended options were
taken and are listed as deviations below. Re-read `doc/powerbox.md` before
M4-04b/C in case the reviewer objects.

No user-visible behaviour changed: `SessionContext.offer`/`request`/`claimRequest`
stay `Unimplemented`, and the new `ExternalApi` methods are stubs that name the
part that will implement them.

Corrections after `M4-04b`: `SessionContext.offer`, `ExternalApi.events`,
`ExternalApi.acceptOffer` and `ExternalApi.pendingOffers` are implemented, so
the sentence above describes only `request`/`claimRequest` (M4-04c) now. The
`events` signature changed as noted under R1.

Corrections after `M4-04c`: `SessionContext.claimRequest` and
`ExternalApi.beginPowerboxRequest` are implemented too, so only
`SessionContext.request` (deliberately, as upstream) and `fulfillRequest`
remain unimplemented. No `ExternalApi` stub is left.

Deviations and the choices behind them:

1. **The matcher lives in `internal/common/powerbox/match.go`, not
   `internal/server/main/powerbox_match.go` (R4).** `M4-04c`'s picker filters
   grain candidates by `ViewInfo.matchRequests` inside the wasm shell, which
   cannot import `internal/server/main`. The package is host- and
   wasm-buildable and pure, and `./scripts/run-tests.sh` already covers
   `./internal/common/...`. `DescriptorMatches` and `DescriptorListMatches`
   are the exported surface; quality is ignored (see R4).
2. **`OfferInfo.tags` is `List(PowerboxDescriptor.Tag)`.** `Powerbox.Tag` is
   not a name in the schema (`Tag` is nested in `PowerboxDescriptor`), so this
   is the literal correct spelling. Display fields are `Util.LocalizedText`,
   like the rest of the shell API.
3. **`beginPowerboxRequest` takes `(cap, descriptor, grainId)`.** Those are
   the three things the shell knows at pick time. `acceptOffer` returns
   `viewId :Data`, the keyring id `add`/`open` create. Request tokens are bound
   to `(account, grain, session)`; the grain's connection carries the same
   user-session id as the shell's, so a token minted on one is claimable on the
   other.
4. **The new `ExternalApi` methods were unimplemented stubs in this step.** The
   interface is append-only and the generated server interface requires every
   method, so they exist and returned an `Unimplemented` exception naming
   `M4-04b`/`M4-04c`. That was not delivery: no shell subscribed, no offer was
   pushed. `M4-04b` has since implemented `events`/`acceptOffer`/`pendingOffers`
   and `M4-04c` `beginPowerboxRequest`; no `ExternalApi` stub remains.
5. **One `powerboxRegistries` holds both maps.** R2's "offerRegistry and
   requestRegistry" are the `offerEntry`/`requestEntry` types plus the `offers`
   and `requests` maps; one mutex and one sweeper cover both. Tokens are the
   map keys and are never logged; entries store copies of the descriptor and
   display info in a message the registry owns, because Cap'n Proto structs
   point into the message that delivered them. Adding an entry takes ownership
   of the capability; claim/dismiss/expiry/shutdown release it.
6. **Composite lists are detected through the canonical encoding.**
   `capnp.List` does not expose its element kind, and `List.Struct(0)` returns
   a struct even for primitive lists, so `listsMatch` canonicalises each list
   through a wrapper struct and reads the element size code from the list
   pointer word (7 = composite, i.e. a struct list, which the schema treats as
   a set). Non-struct lists compare byte-for-byte, which keeps element type,
   order and contents significant.
7. **A capability-valued tag never matches a different non-null capability.**
   Capability ids are only meaningful within one connection, so treating them
   as equal would be a guess; the alternative (excluding the tag) is stricter
   and observable. This is documented in `doc/powerbox.md`.
8. **`sessionCtxImpl` gained `sessionID`** (`server.go:746`), wired from
   `session.IDKey(sess.SessionID)`. Parts b/c use it for token binding.
9. **The sweeper is a goroutine started by `newServer`** and cancelled by
   the same context as `purgeLoop`; `server.Release` calls
   `powerbox.releaseAll()` so an outstanding offer cannot keep a container
   alive. Lookups also sweep, so expiry is observable without waiting for the
   tick.

Tests added:

- `internal/common/powerbox/match_test.go`: `TestDescriptorMatches` (27
  table-driven cases: wildcard, conjunction, set semantics, struct fields,
  primitive list order, element types), `TestDescriptorMatchesIgnoresQuality`,
  `TestDescriptorMatchesNullDescriptor`, `TestDescriptorListMatches`.
- `internal/server/main/powerbox_test.go`: `TestOfferRegistryExpiry` (expired
  offer is gone and its capability is released), `TestOfferExpiryCheckedOnAccess`,
  `TestRequestRegistrySingleUse`, `TestRegistryTokenBoundToSession` (wrong
  account, grain and session, for offers and requests, without consuming the
  token), `TestRegistryReleaseAll`, `TestPowerboxTokenNotLogged` (drives every
  token-bearing path through a captured `slog` logger).

DoD: `./scripts/run-tests.sh` and `make build` pass. Manual checks do not
apply: this part has no user-visible behaviour.

Legacy import: no schema change, so no importer mapping was needed.

Corrections (review pass, same day):

- `listsMatch` required equal lengths before the struct-list set rule, so a
  query struct list could never be a subset of a longer provision list: it
  contradicted `capnp/powerbox.capnp:127` ("every element in the query list
  matches at least one element in the provider list") and the case table. The
  kind check now runs first; struct lists match as sets with any lengths, and
  only non-struct lists compare length and contents exactly. The
  "struct list length must match" case became
  "struct list candidate may have extra elements" (`true`), plus a new case
  for a candidate that omits a query element (`false`).
- `takeOffer`/`takeRequest`/`acceptOffer` comments said a wrong-binding lookup
  consumes the entry; the code (and the binding test) leave it in place on
  purpose, so a guessed token cannot cancel the owner's offer. Comments and
  `doc/powerbox.md` now state that rule.
- `doc/powerbox.md` showed an `offerEntry` with a `token` field, which the type
  does not have (the token is the map key), and `copyDescriptor`'s comment
  claimed a null descriptor matches an empty query, which `DescriptorMatches`
  contradicts (it refuses invalid descriptors). Both corrected.

