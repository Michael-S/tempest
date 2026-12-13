# Powerbox design

Status: implemented foundation (M4-04a). Parts b (offer) and c (request) build
on the registries and matcher described here; their user-visible behaviour is
not part of this note's scope.

The powerbox is the platform's capability-introduction service. An app either
*offers* a capability to the user ("here is a document, do something with it")
or *requests* one ("open a file"). The user picks in the shell; the app never
sees a capability it was not granted.

## Two flows

Request: the app posts a query to the shell; the shell lists the user's
capabilities that can satisfy it (their keyring, plus "create new" options from
installed apps); the user picks one; the app exchanges a one-time token for the
capability with `SessionContext.claimRequest`.

Offer: the app calls `SessionContext.offer` with a capability, a descriptor and
display info; the server pushes the offer to the user's shell; the user
accepts (adding it to the grain list, opening it, or saving it) or dismisses
it; every path releases the server-side registration.

The server never talks to the app iframe. All app/shell traffic is
`postMessage`; the shell is the trusted relay and the server only trusts its
own databases, session cookies and registries.

## Tokens

Both flows use opaque bearer tokens minted with `tokenutil.Gen128Base64()`:
16 cryptographically random bytes, base64url without padding (22 characters).
They are URL-safe by construction, so the app can pass a request token through
`encodeURIComponent` unchanged (the schema promises this).

- A token is a bearer secret. It is never written to a log, never written to
  the database, and never echoed in an error message. Registry lookup failures
  report "this powerbox request has expired or was already used" regardless of
  whether the token was unknown, expired, replayed, or bound to someone else:
  distinguishing those cases tells an attacker which guess was close.
- Registry keys are the tokens themselves, and the registries are in memory
  only. A server restart invalidates every outstanding token, which is
  acceptable because tokens live ten minutes and the shell can re-begin a
  request. When a later part persists a powerbox grant, it stores
  `tokenutil.HashToken` output, never the token.
- Ten-minute lifetime for both kinds. Request tokens are single use; offer
  tokens are single use too (accept or dismiss removes the entry). A lookup
  whose bindings do not match is refused without consuming the entry, so a
  guessed token cannot cancel the offer or request its owner is still using;
  only expiry removes an entry nobody was entitled to. Expiry is checked both
  on access and by a sweeper, so an abandoned entry releases its capability
  within a minute of expiry even if nobody touches it again.

## Registries

`internal/server/main/powerbox.go` owns two registries, one per server:

```go
type offerEntry struct {
    bindings   powerboxBindings  // {accountID, grainID, sessionID}
    perms      []bool            // requiredPermissions from the offering session
    descriptor powerbox.PowerboxDescriptor (copied into its own message)
    display    powerbox.PowerboxDisplayInfo (copied)
    cap        capnp.Client
    expires    time.Time
}
```

The token is not a field: it is the map key, so a lookup never has to scan
entries. `requestEntry` is the same shape minus display info and permissions,
with the capability to be delivered and the query the shell matched. Entries are
looked up by token under one mutex; the binding check is `(accountID, grainID,
sessionID)` and all three must match the claiming session.

Cap'n Proto structs point into the message that delivered them, so an entry
stores a *copy* of its descriptor and display info in a message the registry
owns. Holding the caller's message would be a use-after-free.

Every removal path (claim, accept, dismiss, expiry, server shutdown) takes the
entry out of the map and calls `cap.Release()`. A forgotten release keeps the
capability's container alive. `sweepLocked(now)` is the single expiry
implementation: lookups call it before reading, and a goroutine calls it once a
minute through `sweep()`, so tests and single-threaded users see expiry
immediately.

## Cap'n Proto surface

`capnp/external.capnp` gains, append-only:

- `ExternalApi.events @3 () -> (events :ServerEvents)` – the shell's
  subscription for server-pushed offers (part b).
- `ExternalApi.acceptOffer @4 (token :Text, action :Text) -> (viewId :Data)` –
  part b.
- `ExternalApi.beginPowerboxRequest @5 (cap :Capability, descriptor :
  Powerbox.PowerboxDescriptor, grainId :Text) -> (token :Text)` – part c. The
  shell passes the selected capability, the query descriptor it matched, and
  the grain whose iframe asked; the server returns a request token bound to the
  caller's account, that grain, and the caller's session.
- `ServerEvents.offer @0 (offer :OfferInfo)` and
  `OfferInfo{token, title, verbPhrase, description, tags}`. `title`,
  `verbPhrase` and `description` are `Util.LocalizedText`, like every other
  user-facing string on the shell API; `tags` is the descriptor's tag list, so
  the shell can render the offer without re-encoding the descriptor.

The app-facing methods are already declared in `capnp/grain.capnp`
(`SessionContext.offer @2`, `request @3`, `claimRequest @7`). `request @3`
stays unimplemented with a message naming `claimRequest`, as in Sandstorm:
its direct form cannot carry a token and would be a half-working path.

## Descriptor matching

A `PowerboxDescriptor` is a conjunction of tags; a query descriptor matches a
provision descriptor when **every query tag matches at least one provision
tag**. `powerbox.DescriptorMatches(query, candidate)` implements exactly this
boolean. It deliberately ignores `quality`: quality orders and filters the
*list of candidates* in the picker, but it does not change whether a pair
matches, so a table-driven test can assert the pairing rule on its own.

Tag matching: same `id`, and the `value` pointers match:

- a null query value is a wildcard and matches any provision value;
- a non-null query value against a null provision value does not match;
- pointers of different kinds (struct vs list vs capability) do not match;
- two structs match when their data sections agree word for word (a missing
  trailing word reads as zero) and their pointer fields match recursively;
- lists of non-struct elements match exactly, element for element, in order;
- lists of structs are sets: every query element must match some provision
  element, and order is irrelevant.

Values are canonicalised before comparison. A struct value is compared with
`capnp.Canonicalize`-style recursive field comparison (data words then pointer
fields) rather than with raw bytes, because a struct's padding bytes are not
part of its value. Primitive lists are compared through their canonical
encoding; struct lists are compared element by element so the set rule applies
at any depth.

Capability-valued tags never match a different non-null capability: capability
ids are only meaningful inside one connection, so treating them as equal would
be a guess. Two null capability values match as the null wildcard.

## iframe message schema

The app posts to `window.parent` and the shell replies to the exact origin of
the iframe that sent the message. **The shell never calls
`postMessage(..., "*")`**; the grain iframe is a different origin and `"*"`
would hand a live token to whatever page happens to be there.

Request (app → shell):

```json
{"powerboxRequest": {
   "rpcId": "abc",
   "query": ["<base64 packed PowerboxDescriptor>"],
   "saveLabel": {"defaultText": "Linked grain"}
}}
```

Response (shell → app iframe, exact origin):

```json
{"powerboxResponse": {"rpcId": "abc", "token": "<request token>"}}
{"powerboxError":    {"rpcId": "abc", "message": "..."}}
```

The query is the same `List(PowerboxDescriptor)` encoding `spk query` emits:
capnp-packed, then base64. The shell validates `event.origin` against the
iframe's registered grain origin (`https://ui-<grainID>.<rootDomain>`) before
acting on any field; `event.source` is checked as a second signal but is not
sufficient on its own. Anything else is ignored, not answered.

Offer dialog (shell → server) uses the capnp surface, not postMessage: the
offer originates in the app's `SessionContext.offer` call, and the shell learns
of it through `ServerEvents.offer`.

## Picker capability sources

In order:

1. The user's keyring: every grain and view they hold, filtered by
   `DescriptorMatches`. A pick attaches the offered view to the keyring for the
   requesting grain (the same `AddView` path `openView` uses).
2. Identity capabilities (e.g. "my email address"), when `Identity` exposes
   them. Not implemented for release 1; the picker reports that no identity
   capabilities are available.
3. "Create new" options: installed packages whose app can satisfy the query.
   A grain advertises what it can satisfy in `UiView.ViewInfo.matchRequests`,
   which filters these options; a grain with no `matchRequests` cannot fulfil
   anything.

The picker shows the best matches first using `quality`, but quality never
removes a candidate that matches.

## Failure modes

- Unknown, expired, replayed or wrongly bound token: one message, no
  distinction, no token in it.
- Wrong origin on a `postMessage`: ignore silently; do not echo the rpcId.
- Shell reload: the `ServerEvents` subscription is gone; pending offers must be
  fetchable, not only pushed (part b).
- Capability revoked between offer and accept: accepting re-resolves the
  grant; a revoked capability is not attached to the keyring.
- App crashes or the grain is stopped while an entry is live: expiry releases
  the reference; an accept on a disconnected capability fails at call time.
- Guest identities may receive capabilities through links, but may not mint
  sharing links (`M2-05`); powerbox paths apply the same account rules as the
  rest of the platform.
- Token collision: 128 bits make one negligible; if a duplicate ever appears,
  mint again rather than overwrite.

## Non-goals for M4-04a

No delivery to the shell, no `SessionContext` methods, no picker UI, no
database rows, and no user-visible change. This part ships the design, the
schema, the registries and the matcher; parts b and c consume them.
