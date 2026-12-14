# M4-04c - Powerbox request path and claim

Milestone: M4 - App platform APIs
Plan item: M4.4 (part c of three; parts a/b are `M4-04a`/`M4-04b`)
Depends on: M4-04a, M4-02b (openView), M4-03a (save)
Blocks: M4-05, M4-09b
Size: 4-5 days
Status: implemented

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
   identity (`Identity` capability), and "create new" options derived from the
   installed packages' manifests. For release 1, implement the keyring source
   only; identity requests return an empty result with a clear message, and
   create-new is deferred (as implemented; see notes 1-2).
   (The original wording said "keyring + create-new" derived from
   `matchRequests`; that conflated two sources: `ViewInfo.matchRequests` is a
   *grain's* declaration of what it can fulfil, while create-new comes from
   app-manifest powerbox metadata and needs `UiView.newRequestSession`.)
R3. `ViewInfo.matchRequests` filters the grain candidates: a grain is offered
   only when one of its `matchRequests` descriptors matches one of the query
   descriptors, and a grain with no `matchRequests` cannot fulfil anything.
R4. On selection, the shell calls
   `ExternalApi.beginPowerboxRequest(cap, descriptor, grainId)`, gets
   a one-time `requestToken` from `M4-04a`'s registry, and posts
   `{rpcId, token}` (or `{rpcId, error}`) to the iframe with the iframe's
   exact origin. The flat shape is what the schema's postMessage documentation
   and real apps (`sandstorm-http-bridge` clients) expect; the nested
   `powerboxResponse` shape this requirement originally named is not.
R5. `claimRequest(requestToken, requiredPermissions)`: validate the token
   (single use, 10 min, bound to the same `(accountID, grainID, sessionID)`),
   refuse unless the user's current grant on the *requesting* grain contains
   every bit of `requiredPermissions`, and return the capability wrapped so
   the live grant is re-checked on every call. Persistence is the app's
   `SandstormApi.save` call (`M4-03a`), not something the claim can mint: see
   notes 4-5.
R6. A claimed capability that is a `UiView` must be attached to the keyring
   (so the user sees it). Release 1's candidates come from the keyring, so the
   attach is an idempotent union and the user already sees the grain; the
   capability is not saved here (note 5).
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

All exist, with two renames because their logic lives in the host-buildable
`internal/common/powerbox` package (the test script skips
`internal/browser/...`, which is `GOOS=js` only):

- `TestClaimRequestSingleUse`.
- `TestClaimRequestWrongGrainRejected`.
- `TestClaimRequestWrongUserRejected`.
- `TestClaimClampsPermissions` (plus `TestClaimRequiresLiveAccess`).
- `TestGrainOriginMatching` (was `TestPowerboxMessageOriginChecked`): a
  message from `https://evil` is rejected by `powerbox.OriginSubdomain`, and
  the reply origin is the iframe's exact origin.
- `TestRequestTokenNotLogged`.
- `TestClaimPersistsAndAttachesUiView`.
- `TestMatchQueryFiltersByMatchRequests` (was
  `TestCreateNewFilteredByMatchRequests`): grain candidates are filtered by
  `matchRequests`; create-new is deferred (note 2).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with Davros, use "open existing file" from another grain; the picker
  appears, the capability is granted, and it survives a restart. **Not run**:
  no installed launcher on this host. The capnp-level path (mint, claim,
  clamp, tie, replay, wrong grain/user) is test-covered; the picker itself was
  verified by reading `internal/browser/main/powerbox.go` and `view.go`.

## Pitfalls

- Never `postMessage(..., "*")` with a token. Always the exact iframe origin,
  which is `https://ui-<grainID>.<root>` after `M0-09`.
- The app iframe and the shell are different origins; `event.origin` is the only
  trustworthy field. `event.source` checks help but are not sufficient alone.
- Clamp permissions with the *current* database resolution, not the permission
  set cached in the session cookie.
- `request` is documented as unimplemented upstream; return `Unimplemented`
  with a message naming `claimRequest`.

## Implementation notes

Implemented 2026-12-13 on `main` (commit `8a0494f`), from the plan commit
`1775307`. `./scripts/run-tests.sh` and `make build` pass; the manual Davros
check was not run (no installed launcher).

Post-step line map (as of `8a0494f`):

- `internal/server/main/powerbox.go`: `BeginPowerboxRequest` 770-850 (replaced
  the stub); `grainIDOfViewController` 851-867; `currentGrainView` 868-882.
  `ErrPowerboxNotImplemented` is gone (no `ExternalApi` stubs remain).
- `internal/server/main/session-context.go`: `Request` 196-209 (message only);
  `ClaimRequest` 210-303; `Offer` 142-195 (unchanged, shifted).
- `internal/browser/main/powerbox.go` (new): `powerboxMessageListener` 72-116;
  `PowerboxMessageEvent.Update` 118-134;
  `Model.powerboxRequestFromEvent` 135-198;
  `grainIDForSubdomain` 199-208; `PowerboxRequestReceived.Update` 209-236;
  `matchPowerboxCandidates` 237-267; `PowerboxSelectRequest.Update` 268-335;
  `PowerboxCancelRequest.Update` 336-347; `PowerboxRequestSent.Update`
  348-357; `postPowerboxToken` 358-366; `postPowerboxError` 367-379.
- `internal/browser/main/view.go`: `viewPowerboxRequestDialog` 203-276, rendered
  next to the offer dialog in `Model.view`.
- `internal/browser/main/grainpusher.go`: `viewInfoToModel` 95-154 now copies
  `ViewInfo.matchRequests`.
- `internal/common/powerbox/query.go`, `origin.go` (new): descriptor/query
  codecs, `MatchQuery`, `GrainOrigin`/`OriginSubdomain`.

Deviations:

1. **Candidates are keyring grains only.** R2's create-new path needs
   app-manifest `powerboxApis` exposed to the shell (there is no
   `ExternalApi`/`Package` field for them) and `UiView.newRequestSession` to
   embed the provider's picker, which is still a stub. Identity requests are
   answered with the "no capability of yours matches" message R2 asks for.
   Whoever implements `newRequestSession` should extend
   `matchPowerboxCandidates` (`internal/browser/main/powerbox.go`) with the
   manifest source.
2. **R3 reworded.** `ViewInfo.matchRequests` filters existing grains, not
   create-new options. The matching rule lives in
   `internal/common/powerbox.MatchQuery` (host-tested) so the wasm shell does
   not need its own copy.
3. **The shell names the picked entry by its controller capability.** An
   `external.UiView` carries no `Grain.UiView`; the only handle the shell has
   is `controller`. `BeginPowerboxRequest` recovers the grain id through
   `grainIDOfViewController` (the same brand check `UiView.Keyring.attach`
   uses) and hands the app the picked grain's running container's MainView as
   the capability. A capability that is not one of this server's controllers is
   refused by name. Nothing was appended to the schema: `beginPowerboxRequest
   @5` keeps its declared shape, and `ExternalApi`'s next free method ordinal
   is still @7.
4. **Claim does not attenuate the UiView.** A raw `grain.UiView`'
   `newSession` takes caller-supplied `UserInfo`/`SessionContext`, so a
   permission-clamped copy would need a UiView membrane that does not exist.
   The claim instead (a) refuses unless `requiredPermissions` is a subset of
   the user's *live* grant on the requesting grain (re-resolved from the
   database) and (b) wraps the result in M4-02a's `tiedHook`, so every call
   re-checks that grant. An empty `requiredPermissions` still needs a grant to
   exist. This is the strongest enforcement available today.
5. **No SturdyRef is minted by the claim.** M4-03a's `SandstormApi.restore`
   delegates to the *owning* grain's `MainView.restore`, so a token minted here
   for another grain's object could never be restored. Apps persist the claimed
   capability with `SandstormApi.save` on it, which is the documented upstream
   flow (`grain.capnp`'s `claimRequest` comment: "a capability which in turn can
   be save()d"). R6's keyring attach is likewise a no-op union because the
   candidates are the user's keyring entries already; nothing is detached.
6. **The wire shape is `{rpcId, token}` / `{rpcId, error}`,** not R4's nested
   `powerboxResponse`. The schema's postMessage documentation shows the flat
   form (`event.data.rpcId`, `event.data.token`) and real apps listen for it.
7. **The picker is one request at a time.** A second `powerboxRequest` while a
   dialog is open gets an immediate `{rpcId, error}` reply rather than being
   queued; the first app must not be left waiting while a second dialog stacks.
8. **Origin validation is model-side, by origin value.** The listener forwards
   every `message` event; `powerboxRequestFromEvent` accepts a request only
   when `event.origin` is exactly `scheme://ui-<subdomain>.<root>` for a grain
   in the keyring (`powerbox.OriginSubdomain`). `event.source` is kept for the
   reply but is not the check, because the subdomain→grain map comes from
   trusted server data.
9. **File layout.** The step's `Steps` names `internal/browser/main/powerbox.go`
   and `session-context.go`; the picker dialog went into `view.go` next to
   `viewOfferDialog`, and the model fields into `model.go`, following the
   existing layout.
