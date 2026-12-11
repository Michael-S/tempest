# M4-04 - Powerbox core

Milestone: M4 - App platform APIs
Plan item: M4.4
Depends on: M4-02, M4-03, M2-01
Blocks: M4-05, M4-06
Size: 10-15 days (design review required before coding)

## Context

The powerbox is how an app asks the user to choose a capability: "open a file",
"pick a contact", "grant me a grain". It is the single largest compatibility
gap (plan section 5, M4.4) and the riskiest item.

What exists:

- `capnp/powerbox.capnp`: `PowerboxDescriptor{tags :List(Tag{id, value}),
  quality}`, `PowerboxDisplayInfo{title, verbPhrase, description}`,
  `PowerboxTag` conventions.
- `capnp/grain.capnp:454+` `SessionContext`:
  - `offer @2 (cap, requiredPermissions, descriptor, displayInfo)` - app offers
    a capability *to* the user
  - `request @3 (query :List(PowerboxDescriptor), requiredPermissions) ->
    (cap, descriptor)` - documented as unimplemented in Sandstorm itself; the
    real path is `postMessage`
  - `claimRequest @7 (requestToken, requiredPermissions)` - app redeems a token
    obtained via the postMessage API
- `UiView.ViewInfo.matchRequests` (`capnp/grain.capnp`) - which descriptors a
  grain can fulfil.
- The shell is a wasm app in `internal/browser/main`; the grain iframe is a
  different origin, so all cross-origin communication is `postMessage`.
- `doc/roadmap.md` mentions the client-side postMessage APIs as missing.

Sandstorm's actual protocol (from its shell source): the app posts
`{powerboxRequest: {rpcId, query: [base64 packed descriptors], saveLabel}}` to
`window.parent`; the shell shows a picker (its own grains + "new" options), then
posts back `{powerboxResponse: {rpcId, token}}`; the app calls
`claimRequest(token, permissions)` to get the capability.

## Goal

An app can (a) offer a capability and have it appear in the user's grain list,
(b) request a capability matching a descriptor and receive one the user chose,
and (c) both paths work across the iframe boundary, survive a reload, and are
persisted via `M4-03`.

## Requirements

### Design gate

R0. Before coding, write a short design note in `doc/powerbox.md` covering:
token format, the request registry, the iframe message schema, the picker's
capability sources, and the failure modes. Get it reviewed. The rest of this
file assumes that note exists.

### Offer path

R1. `SessionContext.offer`: register the offered capability in a per-server
   `offerRegistry` keyed by a random token, tied to `(accountID, grainID,
   sessionID)`, with `requiredPermissions`, `descriptor`, `displayInfo`, and the
   capability itself (`capnp.Client.AddRef()`).
R2. Deliver the offer to the shell: post a message to the iframe's parent. Since
   the *app* is the one calling `offer` over RPC, Tempest must push to the shell
   over the shell's own connection. Implement a shell-side notification channel:
   a `ServerEvents` capability handed to the shell at `/_capnp-api` bootstrap
   (`external.capnp` addition: `ExternalApi.events @3 () -> (events :ServerEvents)`,
   `ServerEvents.offer @0 (offer :OfferInfo)`, `OfferInfo{token, title,
   verbPhrase, description, tags}`).
R3. The shell renders an offer dialog with actions: "Add to my grain list",
   "Open in new tab", "Save for later", "Dismiss". Each action calls a server
   method (`ExternalApi.acceptOffer(token, action)`) that:
   - `add`: attaches the offered `UiView` to the user's keyring (`AttachGrain`
     semantics for views, `M4-02` openView) and returns the new keyring id
   - `open`: same, then navigates
   - `save`: `M4-03` save
   - `dismiss`: releases the registry entry
R4. Offers expire after 10 minutes and are released.

### Request path

R5. `postMessage` handling in the shell: listen for
   `powerboxRequest`, validate `event.origin` equals the iframe's grain origin
   (`https://ui-<grainID>.<root>`) - **never** `"*"` as target origin for
   responses.
R6. Descriptor matching: implement `powerbox.DescriptorMatches(query, candidate)`
   per `capnp/powerbox.capnp:115-154` (tags match by id and value; lists of
   structs are sets; `quality` is a preference, not a filter). Unit-test it
   hard - this is the part that silently breaks apps.
R7. Candidate sources, in order: the user's keyring (grains), the user's
   identity (`Identity` capability), and "create new" options derived from
   installed packages' `matchRequests`. For release 1, implement keyring +
   create-new; identity requests return an empty result with a clear message.
R8. On selection, the shell calls `ExternalApi.beginPowerboxRequest(...)`, gets a
   one-time `requestToken`, and posts
   `{powerboxResponse: {rpcId, token: requestToken}}` to the iframe with the
   iframe's exact origin.
R9. `claimRequest(requestToken, requiredPermissions)`: validate the token
   (single use, 10 min, bound to the same `(accountID, grainID, sessionID)`),
   clamp the capability's permissions to `requiredPermissions ∩ user's`, and
   return it. Persist the grant if the capability is persistent (`M4-03`), so
   the app can restore it after restart.
R10. The request token must be unguessable (128-bit) and must not be usable by a
   different grain or user. Test both.

### Persistence

R11. A claimed capability that is a `UiView` must be attached to the keyring
   (so the user sees it) and saved (`M4-03`) so the app can restore it.
R12. `ViewInfo.matchRequests` is used to filter "create new" options; a grain
   with no `matchRequests` cannot fulfil any request.

## Design

Registry types:

```go
type offer struct {
    token string
    account types.AccountID
    grain types.GrainID
    session string
    perms []bool
    desc powerbox.PowerboxDescriptor
    info powerbox.PowerboxDisplayInfo
    cap capnp.Client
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
   `beginPowerboxRequest`.
3. `internal/server/main/powerbox.go`: registries, expiry, claim.
4. `session-context.go`: `offer`, `request` (return Unimplemented with a message
   pointing at claimRequest, as Sandstorm does), `claimRequest`.
5. `internal/browser/main/powerbox.go`: postMessage listener, picker UI,
   offer dialog.
6. `internal/browser/main/view.go`: iframe origin tracking for
   `postMessage` target.
7. `make build`.

## Tests

- `TestDescriptorMatches` (table-driven, at least 20 cases from the schema doc).
- `TestOfferRegistryExpiry`.
- `TestOfferAcceptAddsToKeyring`.
- `TestClaimRequestSingleUse`.
- `TestClaimRequestWrongGrainRejected`.
- `TestClaimRequestWrongUserRejected`.
- `TestClaimClampsPermissions`.
- `TestPowerboxMessageOriginChecked`: a message from `https://evil` is ignored.
- `TestRequestTokenNotLogged`.

## Definition of done

- Design note reviewed and merged.
- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with Davros (which offers/requests file capabilities), create a
  document, use "open existing file" from another grain, and confirm the picker
  appears, the capability is granted, and it survives a restart.

## Pitfalls

- Never `postMessage(..., "*")` with a token. Always the exact iframe origin,
  which is `https://ui-<grainID>.<root>` after `M0-09`.
- The app iframe and the shell are different origins; `event.origin` is the only
  trustworthy field. `event.source` checks help but are not sufficient alone.
- Descriptor `value` is `AnyPointer`; comparing requires canonicalisation.
- Do not let an offer be accepted by a different session: the token is bound to
  the session that created it, because `requiredPermissions` came from that
  session's user.
- Persisting a claimed cap without attaching it to the keyring means the user
  cannot see or revoke it - do both.
- `request` is documented as unimplemented upstream; return `Unimplemented`
  with a message naming `claimRequest`, do not implement a half-working direct
  path.
