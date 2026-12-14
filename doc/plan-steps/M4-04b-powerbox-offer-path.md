# M4-04b - Powerbox offer path

Milestone: M4 - App platform APIs
Plan item: M4.4 (part b of three; parts a/c are `M4-04a`/`M4-04c`)
Depends on: M4-04a, M4-02b (openView), M4-03a (save)
Blocks: M4-05
Size: 3-4 days
Status: implemented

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

## Implementation notes

Implemented. Line map is as of the implementing commit.

### Server

- `internal/server/main/powerbox.go`:
  - `powerboxRegistries` gained `subs map[uint64]*powerboxEventSub` /
    `nextSub` (`powerbox.go:355-388`), `subscribe` (`:355`), `unsubscribe`
    (`:375`), `deliverOffer` (`:454`), `pendingOffers` (`:502`),
    `takeOfferForShell` (`:533`), `offerSnapshot` (`:554`), `setOfferInfo`
    (`:574`); `offerEntry` gained `created` so pending offers are listed
    oldest first (`:59-79`). `ExternalApi.events` (`:625`),
    `pendingOffers` (`:642`), `acceptOffer` (`:680`) are implemented.
    `beginPowerboxRequest` was still the M4-04c stub in this step; `M4-04c`
    has since implemented it (`:770`).
  - `connSubs` (`powerbox.go:390-447`) is the per-`_capnp-api`-connection
    subscription tracker. `server.go` creates it next to the bootstrap and
    closes it when the connection ends; `releaseAll` also drops subscriptions
    at server teardown.
- `internal/server/main/session-context.go:141` `SessionContext.offer`:
  copies `requiredPermissions`, `descriptor` and `displayInfo` out of the
  params message, registers the offer with `capnp.Client(cap.AddRef())`,
  answers the app with `p.Go()`, then pushes from a goroutine.
- `internal/server/main/viewregistry.go`: `openView`'s keyring attach was
  factored into `attachView` (`viewregistry.go:107`) and is now shared with
  `acceptOffer` (the step's Design asks for "the same helper openView uses").
- `capnp/external.capnp`: `events @3` now takes the sink
  (`events @3 (events :ServerEvents)`, `:44`); `pendingOffers @6` (`:79`);
  `OfferInfo.grainId @5` (`:115`). All are append-only ordinals; only @3's
  parameter list changed (deviation 1).
- No database schema change, so the legacy importer is untouched (`M7-05a`
  parity table unchanged): offers live only in the in-memory registry.

### Shell (`internal/browser/main`)

- `offer.go` is new: `eventSink` (implements `ServerEvents.offer` and forwards
  into the tea loop), `subscribeEvents`, `loadPendingOffers`.
- `main.go` builds the sink and subscribes right after the bootstrap, then
  fetches pending offers (the sink is deliberately not released there: the
  server pushes to it for the life of the connection).
- `model.go` `Offers []powerbox.Offer` (`:130`) is the queue;
  `message.go` adds `OfferReceived`, `OffersLoaded`, `AcceptOffer`,
  `OfferResolved` (`:2059-2145`); `view.go:203` `viewOfferDialog` renders the
  oldest offer in the existing modal with the four actions plus a dismiss
  close button.
- `internal/common/powerbox/offer.go` holds `Offer`/`OfferFromInfo`, the
  host-buildable copy of `OfferInfo` the shell consumes (the shell package is
  wasm-only and cannot be unit-tested); `offer_test.go` covers it.
- `internal/server/embed/style.css` gained the `offer-dialog` rules.

### Deviations

1. **`events @3`'s signature changed** from `() -> (events :ServerEvents)` to
   `(events :ServerEvents)`. A capability returned to the caller cannot also be
   called by the server, so a push must travel over a capability the shell
   passes in. The method had never been called (it was `Unimplemented`), no
   data was ever serialized under it, and no ordinal changed. `doc/powerbox.md`
   records the reasoning.
2. **`acceptOffer` binds on account + user session, not grain.** The shell's
   `_capnp-api` connection carries no grain id, so the grain is taken from the
   registration (which stores it) instead of being re-checked against the
   caller. A mismatch on account or session is refused without consuming the
   entry; a wrong-session attempt therefore cannot cancel the owner's offer
   (asserted by `TestOfferAcceptWrongSessionRejected`).
3. **`save` attaches to the keyring; it does not call `M4-03a`'s save.** That
   save is grain-side (`SandstormApi.save` on an `AppPersistent`) and the shell
   has no equivalent store. The step's own pitfall rules out a persisted,
   invisible capability, so `save` is `add` without opening and returns an
   empty `viewId`. The object must still be one the grain saved (checked the
   same way `openView` checks it), which is the part of `M4-03a` that matters.
4. **`OfferInfo.grainId @5` was added** so "open in new tab" has a destination.
   The shell can only render grains (one keyring row per grain, see `M4-02b`),
   so `open` navigates to `#/grain/<grainId>` after the attach.
5. **Cross-grain offers are refused.** `AddView` needs the owning grain;
   `addOffer` stores the *offering* grain, so an offered view saved under a
   different grain gets the same "has not been saved by the grain" refusal as
   an unsaved view. A provenance rule for cross-grain offers is not in this
   part.
6. **The dialog does not autofocus.** R6 asks for keyboard access without
   stealing focus from the grain iframe. The buttons are ordinary `<button>`
   elements inside the modal (tab-reachable, Enter/Space work), and nothing
   calls `focus()` either when it opens or when it closes, so an iframe that
   had focus keeps it. This is the strongest form the shell can express; it was
   verified by reading `view.go`, not in a browser.
7. **The per-view row limitation is inherited.** Accepting an offer for a view
   other than the grain's root view creates a keyring entry, but `AllUiViews`
   still joins to `grains`, so the grain list does not grow a second row
   (`M4-02b` deviation). Add/save therefore look the same in the list for a
   non-root view; the server-side entry and its permissions are real and
   `TestOfferAcceptAddsToKeyring` asserts them.

### Tests added (`internal/server/main/powerbox_test.go`)

`TestOfferDeliveredToShell`, `TestPendingOffersSurviveShellReconnect`,
`TestOfferAcceptAddsToKeyring`, `TestOfferAcceptSaveUsesSavedObject` (the
step's `TestOfferAcceptSaveUsesM4-03a`; the name is not a legal Go identifier),
`TestOfferAcceptUnsavedViewRefused`, `TestOfferAcceptWrongSessionRejected`,
`TestOfferDismissReleasesCap`, `TestOfferAcceptRemovesPendingOffer`. The
existing `TestOfferRegistryExpiry` / `TestOfferExpiryCheckedOnAccess` cover R4;
`TestPowerboxTokenNotLogged` was extended to run delivery as well.

RED was reconstructed for the three behaviours that matter: removing the
account/session check makes `TestOfferAcceptWrongSessionRejected` fail (the
offer is consumed by the wrong session), making `attachView` a no-op makes the
accept tests fail, and returning before the push makes
`TestOfferDeliveredToShell` fail. `internal/common/powerbox/offer_test.go`
covers the `OfferInfo` copy.

### Verification

- `./scripts/run-tests.sh` and `make build` pass (build also type-checks the
  wasm shell).
- The manual DoD ("with Davros, offer a document; the dialog appears; Add
  creates an entry") was **not run**: it needs an installed launcher and a
  running `make dev`, neither available here. The push, pending fetch,
  keyring attach, save, dismiss and wrong-session paths are covered by the
  tests above; the dialog itself was verified by reading `view.go`.

`M4-04c` is now implemented (it filled the existing `beginPowerboxRequest @5`,
so the next free `ExternalApi` method ordinal is still @7), and `M4-03b`
(`drop`/`deleted`/revocation) followed it. The next step in plan order is
`M4-06a` (activity feed): `M4-05` also needs it.
