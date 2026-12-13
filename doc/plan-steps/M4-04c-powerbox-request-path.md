# M4-04c - Powerbox request path and claim

Milestone: M4 - App platform APIs
Plan item: M4.4 (part c of three; parts a/b are `M4-04a`/`M4-04b`)
Depends on: M4-04a, M4-02b (openView), M4-03a (save)
Blocks: M4-05, M4-09b
Size: 4-5 days

## Context

`M4-04a` provides the design, registries, and descriptor matching. The app side
of a request is the Sandstorm `postMessage` protocol: the app posts a
`powerboxRequest` to its parent, the shell shows a picker, and the app redeems a
token with `SessionContext.claimRequest`.

Concretely, from `M4-04a`:

- `capnp/external.capnp` already declares
  `beginPowerboxRequest @5 (cap :Capability, descriptor :Powerbox.PowerboxDescriptor,
  grainId :Text) -> (token :Text)`; it is an `Unimplemented` stub. The shell
  passes the picked capability, the query descriptor it matched, and the grain
  whose iframe asked. `ExternalApi` ordinals @3-@6 are taken (`events`,
  `acceptOffer`, `beginPowerboxRequest` and, from `M4-04b`, `pendingOffers`);
  the next free method ordinal is @7.
- `internal/server/main/powerbox.go` has `addRequest(bindings, query, cap)
  (token string, err)` and `takeRequest(token, bindings) (*requestEntry, error)`.
  `addRequest` takes ownership of the capability; `takeRequest` is single use
  (removed even if later work fails) and returns the entry, or
  `ErrPowerboxTokenInvalid` for unknown/expired/replayed/wrongly-bound tokens.
  `powerboxBindings` is `{accountID, grainID, sessionID}`; the grain's
  connection carries the same user-session id as the shell's, so a token minted
  by `beginPowerboxRequest` is claimable by `claimRequest` on that grain.
- `internal/common/powerbox.DescriptorMatches` / `DescriptorListMatches` are
  importable from the wasm shell (that is why they do not live in
  `internal/server/main`), for filtering keyring entries and "create new"
  candidates against the posted query.

## Goal

An app can request a capability matching a descriptor, the user picks one from
the shell's picker, and the app receives a working capability with permissions
clamped to what the user holds. Tokens are single-use and bound to one
session/grain.

## Requirements

R1. `postMessage` handling in the shell: listen for `powerboxRequest`, validate
   `event.origin` equals the iframe's grain origin
   (`https://ui-<grainID>.<root>`) - **never** `"*"` as the target origin for
   responses.
R2. Candidate sources, in order: the user's keyring (grains), the user's
   identity (`Identity` capability), and "create new" options derived from
   installed packages' `matchRequests`. For release 1, implement keyring +
   create-new; identity requests return an empty result with a clear message.
R3. `ViewInfo.matchRequests` filters "create new" options; a grain with no
   `matchRequests` cannot fulfil any request.
R4. On selection, the shell calls
   `ExternalApi.beginPowerboxRequest(cap, descriptor, grainId)`, gets
   a one-time `requestToken` from `M4-04a`'s registry, and posts
   `{powerboxResponse: {rpcId, token: requestToken}}` to the iframe with the
   iframe's exact origin.
R5. `claimRequest(requestToken, requiredPermissions)`: validate the token
   (single use, 10 min, bound to the same `(accountID, grainID, sessionID)`),
   clamp the capability's permissions to `requiredPermissions ∩ user's`, and
   return it. Persist the grant if the capability is persistent (`M4-03a`), so
   the app can restore it after restart.
R6. A claimed capability that is a `UiView` must be attached to the keyring
   (so the user sees it) and saved (`M4-03a`).
R7. `request @3` stays `Unimplemented` with a message naming `claimRequest`, as
   Sandstorm does; do not implement a half-working direct path.
R8. Request tokens are 128-bit and must not be usable by a different grain or
   user.

## Design

```text
app iframe                 shell (wasm)                 server
   | postMessage request ------> |                          |
   |                             | pick capability          |
   |                             | beginPowerboxRequest ---->| token
   | <---- postMessage response -|                          |
   | claimRequest(token, perms) --------------------------->| cap
```

The server never posts to the iframe directly; the shell is the trusted relay
and must verify the iframe origin.

## Steps

1. `internal/browser/main/powerbox.go`: listener, picker UI, origin tracking.
2. `session-context.go`: `ClaimRequest`; `Request` returns Unimplemented.
3. `internal/server/main/powerbox.go`: `beginPowerboxRequest`, claim
   validation/clamping/persistence.
4. `make build`.

## Tests

- `TestClaimRequestSingleUse`.
- `TestClaimRequestWrongGrainRejected`.
- `TestClaimRequestWrongUserRejected`.
- `TestClaimClampsPermissions`.
- `TestPowerboxMessageOriginChecked`: a message from `https://evil` is ignored.
- `TestRequestTokenNotLogged`.
- `TestClaimPersistsAndAttachesUiView`.
- `TestCreateNewFilteredByMatchRequests`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with Davros, use "open existing file" from another grain; the picker
  appears, the capability is granted, and it survives a restart.

## Pitfalls

- Never `postMessage(..., "*")` with a token. Always the exact iframe origin,
  which is `https://ui-<grainID>.<root>` after `M0-09`.
- The app iframe and the shell are different origins; `event.origin` is the only
  trustworthy field. `event.source` checks help but are not sufficient alone.
- Clamp permissions with the *current* database resolution, not the permission
  set cached in the session cookie.
- `request` is documented as unimplemented upstream; return `Unimplemented`
  with a message naming `claimRequest`.
