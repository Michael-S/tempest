# M17-12 - Full Sandstorm powerbox provider parity

Milestone: M17 - Sandstorm parity completion
Plan item: M17.12
Depends on: M4-04a, M4-04b, M4-04c
Blocks: M17-13, M17-14
Size: 5-6 days
Status: planned

## Context

The powerbox offer and keyring-request flows exist (`internal/server/main/
powerbox.go`, `shell_bridge_powerbox.go`, `doc/powerbox.md`) and keyring
matching works, but Tempest lacks Sandstorm's full provider schema and
protocol. Sandstorm's provider surface is broader than installed-app create
actions:

- `capnp/package.capnp` already carries `Action.input.capability @1 :List(
  PowerboxDescriptor)` (create a grain from a powerbox offer) and
  `BridgeConfig.powerboxApis @3 :List(PowerboxApi)` (name, displayInfo, path,
  tag, permissions) for apps that export HTTP APIs to other grains.
- `capnp/grain.capnp` carries `ViewInfo.matchRequests @3`,
  `ViewInfo.matchOffers @4`, `UiView.newRequestSession @2`,
  `UiView.newOfferSession @3`, and `SessionContext.fulfillRequest @4`.
  Several are currently unimplemented (`session-context.go` returns
  `Unimplemented` for `fulfillRequest`; the fake view has empty session
  methods), and the shell/provider registry only exposes the keyring
  candidate list.
- Sandstorm's descriptor matching also includes `quality`
  (preferred/acceptable/unacceptable) and the specificity elimination rule
  documented in `capnp/powerbox.capnp`, not just tag membership.

`session-context.go` deliberately leaves direct `SessionContext.request`
unimplemented as in Sandstorm. This step implements the full provider schema
parity selected in the design choice (option c), not only platform sources.
Cross-grain offer targeting/attenuation stays in M17-13 and `shareCap` stays in
M17-14; this step establishes the provider/session seams they consume. Line
numbers are as of commit `9e1fb85`.

## Goal

A requesting grain can discover, select, and claim capabilities from every
Sandstorm powerbox provider surface — the user's keyring, grains advertising
`matchRequests`/`matchOffers` through `newRequestSession`/`newOfferSession`,
installed-app create-new actions (with or without an input capability),
manifest `powerboxApis`, and platform sources — with full descriptor/quality
matching and the same single-use token/claim security as the existing path.

## Requirements

R1. Complete the provider-side Cap'n Proto surface without renumbering:
   - implement `UiView.newRequestSession`, `UiView.newOfferSession` and
     `SessionContext.fulfillRequest` on the server/bridge session path;
   - preserve and test `ViewInfo.matchRequests @3` and `matchOffers @4`;
   - parse and persist/read `Action.input.capability @1 :List(PowerboxDescriptor)`
     and `BridgeConfig.powerboxApis @3` from imported/installed manifests
     (refresh provider metadata on install, update and uninstall);
   - any schema addition is append-only and recorded in the step notes.
   Add tests proving manifest fields survive install/update and unsupported
   provider entries are ignored rather than crashing install.

R2. Add a provider registry to the powerbox collecting queryable sources:
   - installed-app create-new actions matching the query (`Action.input.none`);
   - installed-app offer-consuming actions (`Action.input.capability`) and
     grain `matchOffers` providers for offer interactions;
   - grains declaring `matchRequests` (via `newRequestSession`) and installed
     manifests' `PowerboxApi` entries (matched by tag, dispatched to the app
     with `X-Sandstorm-Api`/permission subset);
   - the platform's web-publishing/new-grain source where applicable;
   - existing keyring source (preserve current behavior).
   Sources are descriptors + a handler that mints a session/capability only
   after selection; no provider runs until the user picks it. Identity/email
   platform providers may delegate to M17-15/M17-07 interfaces where present,
   otherwise omit them explicitly rather than advertising an unusable source.

R3. Extend descriptor matching to Sandstorm's full rules: tags match by id and
   value with null=wildcard, pointer-type equality, struct-field recursion,
   lists of structs as sets, and `MatchQuality` preference/specificity
   elimination (preferred/acceptable/unacceptable; discard less-specific
   matches, then pick best quality). Preserve tests for empty query, exact
   match and multiple providers, and add quality/intersection cases.

R4. Extend `ExternalApi`/shell query DTOs (append-only schema fields; never
   renumber) to return source labels/actions, localized display info, match
   quality and a provider id. The shell dialog renders keyring, create-new and
   provider-grain choices in one accessible list with labels, sorted by
   quality; it filters `unacceptable` matches. Never expose the provider's
   internal capability before selection.

R5. Implement the request provider flow end to end. When the user chooses a
   grain/API provider, open the grain's `newRequestSession` with the matching
   `requestInfo` sorted best-match-first and the requesting tab's `tabId`; the
   provider's `SessionContext.fulfillRequest(cap, requiredPermissions,
   displayInfo)` returns the single-use request token delivered to the
   requesting iframe with the flat postMessage shape `{rpcId, token}` (or
   `{rpcId, error}`). Multiple requested capabilities keep the powerbox open
   and allow repeated fulfillment; closing/cancelling releases all minted
   capabilities. The existing direct keyring → `claimRequest` path remains
   supported.

R6. Implement create-new and offer-provider flows. A create-new action runs
   with the user's authority only after selection, creates a grain and returns
   a single-use request token so the requesting app claims it via
   `claimRequest`; an action whose input is a capability first picks an offered
   capability from the requesting tab and invokes the app's `newOfferSession`
   flow. Offer providers (grain `matchOffers` or manifest
   `Action.input.capability`) are listed for an offer and opened through
   `newOfferSession(offer, descriptor, ...)`; acceptance attaches the view or
   creates a grain through existing keyring/app helpers (cross-grain target
   selection and attenuation remain M17-13). Manifest `PowerboxApi` dispatch
   serves requests through the app's HTTP bridge with the exact API path,
   `X-Sandstorm-Api` name and the intersection of manifest permissions with
   the live grant; permission loss revokes that connection. Failures return a
   sanitized error without leaking capability ids.

R7. Keep direct `SessionContext.request` unimplemented with the existing
   message; document that postMessage + `claimRequest`/`fulfillRequest` is the
   contract (as upstream). Keep `shareCap` unimplemented until M17-14.

R8. Add tests for lookup/matching, provider selection, fulfillRequest,
   create-new with/without an offer, manifest PowerboxApi dispatch, decline/
   cancel cleanup, and capability release on expiry/shutdown. Update
   `doc/powerbox.md`, `doc/develop/api-compat.md` and developer packaging
   notes as needed; no capability or display info is logged raw.

## Design

Add `internal/server/main/powerbox_sources.go` with a `powerboxSource`
interface, descriptor matching against the full matcher, and a registry
populated at server startup (manifest fields parsed from installed packages;
refresh after install/update/uninstall). The shell bridge endpoint returns a
serializable choice list with source kind, provider id, localized display
info and quality. The existing `addRequest`/`addOffer` registries store minted
capabilities under the target grain's session bindings. Provider callbacks
must use existing app action/install/container-session helpers, not execute
arbitrary manifest commands outside the sandbox.

Request/session flow:

```text
app iframe --- postMessage request ---> shell --- pick provider
  shell -> ExternalApi.beginPowerboxRequest / provider selection
  server -> provider UiView.newRequestSession(requestInfo, tabId, context)
  provider context.fulfillRequest(cap, perms, displayInfo) -> token
  shell --- postMessage {rpcId, token} ---> app iframe
  app server -> SessionContext.claimRequest(token, requiredPermissions)
```

Offer flow mirrors this with `newOfferSession` and `acceptOffer`, including
manifest actions whose `input.capability` matches the offered descriptor.

## Steps

1. Audit/reconcile the Cap'n Proto provider fields and manifest parsing;
   implement missing session methods and `fulfillRequest`.
2. Add source types/registry and full descriptor/quality matching.
3. Extend shell powerbox query DTO, bridge endpoint and choice list.
4. Implement request-provider sessions, create-new actions (both inputs),
   offer-provider sessions and manifest `PowerboxApi` dispatch.
5. Add shell dialog choices, quality ordering, error/cancel behavior.
6. Add tests and docs.

## Tests

- `TestPowerboxDescriptorQualityMatching` (preferred/unacceptable/specificity).
- `TestPowerboxQueryMatchesTagsMimetypesVerbs`.
- `TestPowerboxSourceListDoesNotLeakCapability`.
- `TestPowerboxRequestProviderFulfillsWithToken`.
- `TestPowerboxCreateNewProviderRunsOnlyAfterSelection`.
- `TestPowerboxCreateNewWithInputCapabilityUsesOfferSession`.
- `TestPowerboxCreateNewClaimsIntoRequestingGrain`.
- `TestPowerboxOfferProviderOpensNewOfferSession`.
- `TestPowerboxManifestPowerboxApiDispatchHeadersAndPermissions`.
- `TestPowerboxCancelProviderReleasesCapability`.
- `TestPowerboxManifestProviderMetadataSurvivesInstallUpdate`.
- JS powerbox dialog test for combined choices and quality ordering.

## Legacy import parity

Legacy manifests already contain action/powerboxApi metadata, so record the
new parsed fields in the `M7-05a` mapping table if anything is persisted
(contract names, descriptor bytes); otherwise document that provider metadata
is read on demand from the imported manifest. No new user data tables unless
provider persistence is added; if one is added, map no Sandstorm provider
state and add a fixture assertion.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not let a provider invoke an app action or session before the user selects
  it, and do not expose the provider's capability in the choice list.
- Descriptor matching must be the schema's set/intersection rule with quality
  and specificity, not array equality or a single "any tag" check.
- `newRequestSession`/`newOfferSession` calls must carry the same user/session
  binding and tab id; do not mint a token before fulfillment succeeds.
- Manifest `PowerboxApi` dispatch must enforce the manifest permission subset
  and the live user grant on every request; a stale cached grant is a
  privilege bug.
- A canceled/expired choice must release its capability; registry sweeps must
  cover providers, sessions and requests alike.
- Schema ordinals are frozen: never renumber provider fields to fit a design.
