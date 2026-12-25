# M17-13 - Cross-grain powerbox offers and claim attenuation

Milestone: M17 - Sandstorm parity completion
Plan item: M17.13
Depends on: M17-12
Blocks: M17-14
Size: 2-3 days
Status: planned

## Context

Offers are currently bound to one grain/session and accepted by adding a view
to the keyring (`powerbox.go`, `viewregistry.go`). Cross-grain offers are
refused, and `claimRequest` returns the capability with a tie membrane but no
persisted SturdyRef/attenuation of requested permissions. Sandstorm supports
offering a capability into another grain and attenuating a claim. Line
numbers are as of Tempest commit `9e1fb85`.

## Goal

A user can accept a powerbox offer into a chosen grain, and an app can
attenuate a claimed capability to a subset of permissions, with persisted
sturdy references obeying the same expiry/revocation rules.

## Requirements

R1. Allow an offer to name an optional target grain (or let the user choose
   from owned grains) in the shell; authorization validates the user can open
   the target and that the offering grain still holds the capability. Cross-
   grain acceptance attaches a keyring/view entry to the target grain, not
   the offering grain, preserving the offering session's binding until the
   user accepts. Reject cross-account offers.
R2. Persist accepted cross-grain views/grants in the existing `sturdyRefs`/
   `keyringEntries` tables with an explicit owner/ordering so restart does not
   lose ownership; expiry/revocation removes both the view and any sturdy
   reference, releasing capabilities. Never persist a raw capability id in
   logs.
R3. Add claim attenuation: `claimRequest` accepts a required-permission mask
   (existing argument) and returns a capability whose authorization is capped
   to the intersection of the user's live grant and the requested mask;
   subsequent permission changes re-check and may widen only up to the cap.
   A zero/absent mask keeps current behavior. Reject an over-broad mask at
   claim time with a clear refusal rather than silently widening.
R4. Ensure `tieToUser`/tied permissions honor the attenuation cap on every
   call; revocation/drop of the saved view invalidates the capability on the
   next call. Add an in-memory registry of outstanding attenuated caps so
   `Close`/session shutdown releases them.
R5. Extend shell offer UI (accept into target, decline) and app-facing
   error handling; add protocol tests and docs. If a new schema field is
   required, append ordinals and update the import parity row or explicitly
   state no source mapping.

## Design

Split offer storage from target attachment: `offerEntry` keeps the original
offering bindings; acceptance creates a target keyring entry and a sturdyRef
with a `sourceGrain`/`attenuatedPermissions` record. Reuse `attachView`,
`resolvePermissions`, and `tiedPermissions`; add an optional `cap` mask to the
session context instead of a parallel permission engine.

## Steps

1. Add cross-grain target validation/attachment and DB queries.
2. Add attenuated claim mask and cap enforcement.
3. Add quiet cleanup of caps on expire/cancel/drop/close.
4. Add shell target picker and tests.
5. Update `doc/powerbox.md` and capability compatibility notes.

## Tests

- `TestPowerboxOfferCrossGrainAcceptedIntoChosenGrain`.
- `TestPowerboxCrossAccountOfferRejected`.
- `TestPowerboxCrossGrainPersistsAndRevokes`.
- `TestClaimAttenuationCapsPermissionsAndRechecks`.
- `TestClaimAttenuationRejectsOverBroadMask`.
- `TestCrossGrainCancelExpireReleasesCapability`.

## Legacy import parity

If schema changes, document no Sandstorm equivalent and add a fixture; existing
saved capabilities are not importable (already documented). Keep import tests
passing.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh` if shell
changed; `go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not attach the view to the offering grain when the user chose another.
- An attenuation mask must be checked against the user's live grant at claim
  and again on each call; caching only the mask is a privilege bug.
- A cancelled cross-grain offer must not leave an orphan keyring entry.
