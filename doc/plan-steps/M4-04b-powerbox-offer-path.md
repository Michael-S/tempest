# M4-04b - Powerbox offer path

Milestone: M4 - App platform APIs
Plan item: M4.4 (part b of three; parts a/c are `M4-04a`/`M4-04c`)
Depends on: M4-04a, M4-02b (openView), M4-03a (save)
Blocks: M4-05
Size: 3-4 days

## Context

`M4-04a` provides the reviewed design, capnp types, offer/request registries,
and descriptor matching. An app can now `SessionContext.offer` a capability, but
nothing delivers it to the user or lets them accept it.

Concretely, from `M4-04a`:

- `capnp/external.capnp` already declares `ExternalApi.events @3`,
  `acceptOffer @4 (token :Text, action :Text) -> (viewId :Data)`,
  `beginPowerboxRequest @5`, `interface ServerEvents { offer @0 }` and
  `OfferInfo { token, title, verbPhrase, description, tags }` (display fields
  are `Util.LocalizedText`; `tags` is `List(PowerboxDescriptor.Tag)`). The
  `ExternalApi` methods are `Unimplemented` stubs (`ErrPowerboxNotImplemented`)
  to be filled in here. `ExternalApi` ordinals @3-@5 are taken; the next free
  method ordinal is @6.
- `internal/server/main/powerbox.go` has `powerboxRegistries` with
  `addOffer(bindings, perms, descriptor, display, cap) (token string, err)` and
  `takeOffer(token, bindings) (*offerEntry, error)`. `addOffer` takes ownership
  of the capability; `takeOffer` is single use and returns the entry (with its
  capability, also owned by the caller) or `ErrPowerboxTokenInvalid`. Entries
  expire after `powerboxTokenTTL`; the server's sweeper releases them.
  `powerboxBindings` is `{accountID, grainID, sessionID}` and `sessionID` is
  `session.IDKey` of the user session (a grain session carries the same value
  as the shell's).
- `internal/common/powerbox` has `DescriptorMatches`/`DescriptorListMatches`.

## Goal

An app can offer a capability; the user sees a dialog in the shell, and
accepting adds it to their grain list (or saves/opens it). Offers expire and are
released.

## Requirements

R1. `SessionContext.offer`: register the offered capability in the
   `offerRegistry` from `M4-04a` with `requiredPermissions`, `descriptor`,
   `displayInfo`, and the capability (`capnp.Client.AddRef()`).
R2. Deliver the offer to the shell over the shell's own connection: implement
   `ExternalApi.events` returning a `ServerEvents` capability; when an offer is
   registered, call `ServerEvents.offer` with `OfferInfo{token, title,
   verbPhrase, description, tags}`. A shell that has not subscribed yet misses
   the event; document that offers are fetched on reconnect from a
   `pendingOffers` list (add `ExternalApi.pendingOffers @6` if needed; @3-@5 are
   taken).
R3. The shell renders an offer dialog with actions: "Add to my grain list",
   "Open in new tab", "Save for later", "Dismiss". Each action calls
   `ExternalApi.acceptOffer(token, action)`, which:
   - `add`: attaches the offered `UiView` to the user's keyring (`M4-02b`
     openView semantics) and returns the new keyring id
   - `open`: same, then the shell navigates
   - `save`: saves via `M4-03a`
   - `dismiss`: releases the registry entry
R4. Offers expire after 10 minutes (`M4-04a`'s sweeper) and are released.
R5. Bind acceptance to the session that created the offer: a token presented by
   a different account/grain/session is rejected. Do not trust the shell's claim
   alone.
R6. The offer dialog is keyboard-accessible and does not steal focus from the
   grain iframe after dismissal.

## Design

```go
func (api externalApiImpl) AcceptOffer(ctx context.Context, p external.ExternalApi_acceptOffer) error {
    // look up token; verify binding to api.userSession
    // add/open: keyring attach via the same helper openView uses
    // save: M4-03a's save path
    // always release the registry entry and its cap
}
```

`M4-02b` is implemented, so "the same helper openView uses" is concrete:
`tx.AccountKeyring(accountID).AddView(grainID, objectID, permissions)
(types.ViewID, error)` in `internal/server/database/queries.go`. It is
idempotent per `(account, grain, objectId)` and takes the canonical object id as
a `capnp.Struct`, so an accepted offer must supply both the offered view's object
id and the grain it belongs to. An offer whose capability has no saved object id
in that grain is refused by name, exactly as `openView` refuses an unsaved view;
if offers may legitimately name an unsaved capability, `AddView` is where to add
the "save it now" path rather than duplicating the insert here.

## Steps

1. `session-context.go`: `Offer`.
2. `internal/server/main/powerbox.go`: delivery, `acceptOffer`, pending offers.
3. `capnp/external.capnp`: `pendingOffers` (if needed).
4. `internal/browser/main/powerbox.go`: offer dialog; `view.go`: origin.
5. `make build`.

## Tests

- `TestOfferRegistryExpiry` (extend from `M4-04a` if needed).
- `TestOfferAcceptAddsToKeyring`.
- `TestOfferAcceptSaveUsesM4-03a`.
- `TestOfferAcceptWrongSessionRejected`.
- `TestOfferDismissReleasesCap`.
- `TestPendingOffersSurviveShellReconnect`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with Davros, offer a document from one grain; the dialog appears;
  "Add to my grain list" creates an entry; dismissing does not.

## Pitfalls

- Do not let an offer be accepted by a different session: the token is bound to
  the session that created it, because `requiredPermissions` came from that
  session's user.
- Persisting a claimed cap without attaching it to the keyring means the user
  cannot see or revoke it - do both.
- A shell reload loses the `ServerEvents` subscription; pending offers must be
  fetchable, not only pushed.
- Release the capability on every accept/dismiss/expiry path.
