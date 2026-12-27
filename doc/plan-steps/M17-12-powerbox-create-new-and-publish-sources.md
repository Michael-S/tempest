# M17-12 - Full Sandstorm powerbox provider parity

Milestone: M17 - Sandstorm parity completion
Plan item: M17.12
Depends on: M4-04a, M4-04b, M4-04c
Blocks: M17-13, M17-14
Size: 5-6 days
Status: implemented

## Context

The powerbox offer and keyring-request flows exist (`internal/server/main/
powerbox.go`, `shell_bridge_powerbox.go`, `doc/powerbox.md`) and keyring
matching works, but Tempest lacks Sandstorm's full provider schema and
protocol. Sandstorm's provider surface is broader than installed-app create
actions:

- `capnp/package.capnp` already carries `Action.input.capability @1 :List(
  PowerboxDescriptor)` (lines 136-148, create a grain from a powerbox offer)
  and `BridgeConfig.powerboxApis @3 :List(PowerboxApi)` (name, displayInfo,
  path, tag, permissions) for apps that export HTTP APIs to other grains.
  Nothing in the tree reads either field today, and `createGrainFromPackage`
  (`shell_bridge_grains.go:281`) ignores `Action.input`.
- `capnp/grain.capnp` carries `ViewInfo.matchRequests @3` (line 339),
  `ViewInfo.matchOffers @4` (line 344), `UiView.newRequestSession @2` (line
  402), `UiView.newOfferSession @3` (line 418), and `SessionContext.
  fulfillRequest @4` (line ~560). `SessionContext.fulfillRequest` returns
  `Unimplemented` (`session-context.go:323`), the fake views in
  `server_test.go:216-221` and `internal/e2e/app.go:95-99` return
  `Unimplemented`, `newRequestSession`/`newOfferSession` are never called by
  the server, and `matchOffers` is never read anywhere.
- `ViewInfo.matchRequests` is read only by `handleShellPowerboxMatch` from
  the cached `GrainViewInfo` rows written by `getWebSessionWithOptions`
  (`server.go:1292-1320`), which stores the whole ViewInfo, so `matchOffers`
  already survives caching; no code parses it.
- Sandstorm's descriptor matching also includes `quality`
  (preferred/acceptable/unacceptable) and the specificity elimination rule
  documented in `capnp/powerbox.capnp:146-200`, not just tag membership.
  `internal/common/powerbox/match.go` implements only tag/value/set matching
  and deliberately ignores `quality`; `query.go` returns a bool.
- There is **no** app HTTP API dispatch: no handler reads `BridgeConfig.
  apiPath` or `powerboxApis`, and nothing sets `X-Sandstorm-Api` or
  `X-Sandstorm-Permissions`. `ApiSession` exists only as a schema
  (`capnp/api-session.capnp`, extends `WebSession`) and tag decoding in
  `internal/common/powerbox/capabilities.go`.
- The shell cannot embed a grain UI inside the powerbox: grain iframes are
  built only for open-grain tabs from `shellGrainDTO.SessionToken`
  (`open_grains.js:377` adds `sandstorm-sid`), and the grain session path
  (`getWebSession` / `getWebSessionWithOptions` in `server.go:1158+`) always
  calls `UiView.newSession` with a sealed `session.GrainSession` holding only
  grain/session/account/tab ids (`internal/capnp/cookie.capnp:24-49`,
  `internal/server/session/grain.go:8-13`).
- Shell JS has `shell/powerbox.js` (offers + app request picker, one at a
  time, single-shot token reply) and `shell/views/powerbox.js` (offer modal
  with add/open/save/dismiss; picker with keyring grains plus one network
  candidate). SSE events go over `GET /shell/api/events` and are typed JSON
  frames (`shell_bridge_powerbox.go` comments; the capnp `ServerEvents.offer`
  path is separate).
- Free ordinals: `ExternalApi` methods end at `@8`, `OfferInfo` fields end at
  `@5`; `Sessions` fields end at `@8`; `cookie.GrainSession` fields end at
  `@3`.

`session-context.go` deliberately leaves direct `SessionContext.request`
unimplemented as in Sandstorm. This step implements the full provider schema
parity selected in the design choice (option c), not only platform sources.
Cross-grain offer targeting/attenuation stays in M17-13 and `shareCap` stays in
M17-14; this step establishes the provider/session seams they consume.

Resolved design choices (formerly in `design_choices.md`, now folded into this
file; all use the recorded recommendations):

1. Provider UI sessions are embedded through a new sealed powerbox session
   cookie purpose plus new shell-bridge endpoints and the existing SSE stream
   (Design A below).
2. Manifest `PowerboxApi` dispatch is provider-side only in this step: an
   in-process `ApiSession` capability wrapping the provider grain's
   `WebSession`; consumer-side HTTP exposure was left to M17-19 and is now
   implemented (see `M17-19`'s Implementation notes).
3. Provider metadata is read on demand from stored manifests and cached
   `GrainViewInfo` (no new table, no startup registry, no refresh hooks).
4. The shell-bridge JSON candidates carry choice labels/actions/quality, and
   `OfferInfo` gains three append-only text fields (`kind @6`, `providerId
   @7`, `quality @8`); no new `ExternalApi` method.
5. One postMessage request yields at most one token reply for its `rpcId` (the
   query list is a schema disjunction); a provider session stays open and may
   call `fulfillRequest` repeatedly for several request sessions while it is
   open.
6. Specificity elimination uses a conservative syntactic implication check
   over descriptor tags; quality ordering is preferred > acceptable >
   unacceptable (never the numeric enum order).
7. Sources implemented now: keyring, provider grains (`matchRequests` /
   `matchOffers`), create-new actions (`none` and `capability` inputs),
   manifest `PowerboxApi` entries, and the existing IP-network source.
   Identity, email and web-publishing providers are omitted explicitly and
   documented; the new-grain source is the create-new action source.
8. The offer modal gains a "Use with..." list of offer providers (grain
   `matchOffers` and `Action.input.capability` create-new actions) beneath the
   existing add/open/save/dismiss actions; create-new with an input capability
   is offered only from the offer flow.

Line numbers are as of commit `dedc02f`.

## Goal

A requesting grain can discover, select, and claim capabilities from every
Sandstorm powerbox provider surface — the user's keyring, grains advertising
`matchRequests`/`matchOffers` through `newRequestSession`/`newOfferSession`,
installed-app create-new actions (with or without an input capability),
manifest `powerboxApis`, and the existing platform sources — with full
descriptor/quality matching and the same single-use token/claim security as the
existing path.

## Requirements

R1. Complete the provider-side Cap'n Proto surface without renumbering:
   - implement `UiView.newRequestSession` and `UiView.newOfferSession` on the
     provider grain session path (Design: a sealed `cookie.GrainSession`
     carrying a new additive `powerbox @4` purpose selects which of
     `newSession`, `newRequestSession`, `newOfferSession` the grain HTTP entry
     calls);
   - implement `SessionContext.fulfillRequest` on the provider session's
     context (a new `powerboxSessionCtxImpl` wrapping `sessionCtxImpl`);
     ordinary grain sessions keep the existing `Unimplemented` response;
   - preserve and test `ViewInfo.matchRequests @3` and `matchOffers @4`
     through the whole-ViewInfo cache (add a test that starts a session with
     both lists populated and reads them back from `tx.GrainViewInfo`);
   - parse `Action.input` (`none`/`capability`) and `BridgeConfig.powerboxApis`
     from manifests read on demand from the packages table; malformed or
     unknown provider entries are skipped with a debug log and never fail an
     install, update, or shell listing;
   - any schema addition is append-only (`internal/capnp/cookie.capnp`
     `GrainSession.powerbox @4`, `capnp/external.capnp` `OfferInfo` `@6-@8`)
     and recorded in the step notes.
   Add tests proving manifest fields survive install/update (packages keep
   their stored Manifest blob; install/update round-trip leaves
   `Action.input` and `powerboxApis` readable) and that an unsupported
   provider entry is ignored rather than crashing install.

R2. Add a provider choice builder (not a persisted registry) in a new
   `internal/server/main/powerbox_sources.go` collecting queryable sources
   for one account and query:
   - installed-app create-new actions matching the query: `Action.input.none`
     for request interactions and `Action.input.capability` (matched against
     the offered descriptor) for offer interactions;
   - grain `matchRequests` providers (via `newRequestSession`) for request
     interactions and grain `matchOffers` providers (via `newOfferSession`)
     for offer interactions, from the caller's keyring grains' cached
     `GrainViewInfo`;
   - installed manifests' `PowerboxApi` entries, matched by descriptor tag
     (including the tag's `ApiSession.PowerboxTag` fields), presented as
     provider-side API choices;
   - the existing platform IP-network source, unchanged (`powerbox.
     WantsIpNetwork`);
   - the existing keyring source, preserved.
   Sources are descriptors + a handler that mints a session/capability only
   after selection; no provider grain/container/action runs until the user
   picks it. Build the list per request from the packages table (using the
   same visibility predicate as `packageAccessibleTo` / an account-scoped
   package query; do not use the credential-creating helper) and the cached
   ViewInfo; add no database table, migration, or install/update/uninstall
   hook — removing, updating or uninstalling a package changes the next
   listing automatically. Explicitly omit identity, email and web-publishing
   providers and name those omissions in `doc/powerbox.md` (no unusable
   advertised source); the new-grain source is the create-new action source.

R3. Extend descriptor matching to Sandstorm's full rules: tags match by id and
   value with null=wildcard, pointer-type equality, struct-field recursion,
   lists of structs as sets (existing `valuesMatch` semantics), plus quality
   and specificity elimination:
   - add `DescriptorQuality(query, provision pb.PowerboxDescriptor)` (or a
     descriptor-list helper returning `(matched bool, quality MatchQuality)`)
     in `internal/common/powerbox/match.go`;
   - for a query list against a provision list, enumerate matching
     `(query descriptor, provision descriptor)` pairs; discard any pair whose
     query descriptor is strictly less-specific than another matching query
     descriptor, or whose provision descriptor is strictly less-specific than
     another matching provision descriptor; choose the best `MatchQuality`
     (order `preferred > acceptable > unacceptable`, never numeric enum
     order) among the remaining pairs;
   - specificity: descriptor A is less-or-equal specific to B iff every tag
     of A is matched by some tag of B under the existing tag/value matcher
     (null wildcard, struct recursion, struct-list set subset); A is strictly
     less-specific iff A ≤ B and not B ≤ A; equal descriptors are not
     strictly less-specific;
   - keep `DescriptorMatches`, `DescriptorListMatches` and `MatchQuery`'s bool
     behaviour for existing callers; add the quality-aware entry point used
     by the source builder; filter `unacceptable` results out of the choice
     list.
   Preserve tests for empty query, exact match and multiple providers, and
   add quality/intersection cases including the schema's "files except video
   files" preferred/acceptable/unacceptable example.

R4. Extend the shell query DTOs (append-only; never renumber). Shell-bridge
   JSON `POST /shell/api/powerbox/requests/match` candidates gain:
   `kind` (`"keyring"|"provider-grain"|"create-new"|"manifest-api"|
   "network"`), `providerId`, `label`, `actionLabel`, `quality`
   (`"preferred"|"acceptable"|"unacceptable"` or the enum name of a future
   value), alongside the existing `grainId`, `title`, `network`,
   `queryIndex`; labels come from the manifest's `displayInfo`/action name or
   grain title, defaulting to the grain title when a null localized title is
   given. Add the same choice fields to the offer-choice list served for the
   offer modal (`GET /shell/api/powerbox/offers/{token}/choices`, and the
   same fields copied onto the offer SSE/JSON shape). Append to
   `capnp/external.capnp` `OfferInfo`: `kind @6 :Text`, `providerId @7 :Text`,
   `quality @8 :Text`; add no new `ExternalApi` method. The shell dialog
   renders keyring, create-new, manifest-API and provider-grain choices in
   one accessible list with labels, sorted by quality order then label, and
   filters `unacceptable` matches. Never expose the provider's internal
   capability, capability id or descriptor bytes to the shell before
   selection.

R5. Implement the request provider flow end to end (Design "Provider session
   flow"):
   - `POST /shell/api/powerbox/providers/session` with body
     `{"requestingGrainId","providerId","kind":"request","queryIndex",
     "tabId"}` (plus `"offerToken"` for offer providers) validates the
     caller's access to the requesting grain and the provider source, starts
     the provider grain container lazily, mints a sealed `GrainSession` with
     the new `powerbox @4` purpose, and returns
     `{"sessionId","sessionUrl"}` where `sessionUrl` is
     `scheme://ui-<subdomain>.<root>/?sandstorm-sid=<sealed>` (add
     `sandstorm-powerbox=1` as a marker query parameter; the cookie is the
     security boundary);
   - the grain HTTP entry calls `UiView.newRequestSession(userInfo, context,
     sessionType, sessionParams, requestInfo, tabId)` where `requestInfo` is
     the matching descriptors from the query sorted best-match-first (the
     exact subset that matched the provider's descriptors; only the first is
     required for apps), `tabId` is the requesting tab's id and the context
     is the new `powerboxSessionCtxImpl` carrying the provider grant and the
     session binding;
   - the provider calls `SessionContext.fulfillRequest(cap,
     requiredPermissions, displayInfo, descriptor)`. The server checks the
     capability satisfies the requested descriptor/permission subset,
     registers it with the existing `addRequest` registry bound to the
     caller's account, the requesting grain and the user session, and pushes
     a `powerboxFulfilled` SSE event on `GET /shell/api/events`
     `{"sessionId","token","queryIndex","done":bool}` (the token is a bearer
     secret, never logged); the shell posts the flat postMessage shape
     `{rpcId, token}` (or `{rpcId, error}`) to the requesting iframe's
     validated origin and keeps the provider modal open while the provider
     session is open; the provider may call `fulfillRequest` again for another
     fulfillment in the same session;
   - one postMessage request yields one token reply for its `rpcId` (the
     query list is a disjunction of alternative descriptors; the request
     entry's `query` holds the fulfilled descriptors). Closing or cancelling
     the provider modal calls
     `POST /shell/api/powerbox/providers/{sessionId}/close`, which drops the
     provider session and releases every still-unclaimed request entry it
     minted; expiry (`powerboxTokenTTL`) and shutdown release them too through
     the existing sweeper. Failure results are sanitized errors that name no
     capability id or token.
   The existing direct keyring → `claimRequest` path remains supported and
   unchanged.

R6. Implement create-new and offer-provider flows, and manifest `PowerboxApi`
   provider-side dispatch:
   - create-new request provider (`Action.input.none`): only after the user
     selects it, run the existing `createGrainFromPackage` path (user's
     authority, sandboxed app, project quota, container start), mint a
     `WebSession` capability for the new grain with the user's live grant and
     register it as a request entry bound to the requesting grain so the app
     claims it via `claimRequest` (a single-use request token is posted with
     the same `{rpcId, token}` reply); return the new grain to the shell
     (existing keyring refresh);
   - create-new offer provider (`Action.input.capability`): listed only in
     the offer modal's "Use with..." list when the action's descriptor list
     matches the offered descriptor; selecting it creates the grain through
     `createGrainFromPackage` and starts a provider session whose first
     session is `newOfferSession(userInfo, context, sessionType, sessionParams,
     offerCap, descriptor, tabId)` with the offered capability and descriptor;
     `fulfillRequest` on that session resolves into the existing
     `resolveShellOffer` add/open/save behavior (no new keyring semantics;
     cross-grain target selection and attenuation remain M17-13);
   - offer providers (grain `matchOffers`) appear in the same "Use with..."
     list for an offer and open `newOfferSession` in the embedded provider
     modal; the existing offer modal add/open/save/dismiss actions and
     `ExternalApi.acceptOffer` path are unchanged;
   - manifest `PowerboxApi` provider-side dispatch: on selection, construct an
     in-process `ApiSession` capability (`internal/server/main/
     powerbox_api_session.go`) embedding the provider grain's
     `websession.WebSession` (obtained through the container session path,
     not a new proxy) and register it as a request token bound to the
     requesting grain. Every `ApiSession`/`WebSession` call:
     - recomputes the permissions from the database, intersects them with the
       manifest `PowerboxApi.permissions` (sized to the app's current
       permission list) and with the user's live grant on the provider grain,
       refusing the call (and releasing the session) when the intersection
       loses a permission the call was granted;
     - injects `X-Sandstorm-Api: <PowerboxApi.name>` and
       `X-Sandstorm-Permissions: <comma-separated intersected permission
       names>` on the forwarded request (use one additive `webSessionOptions`
       field or request-header wrapper in the existing container web-session
       proxy so all methods share it), and keeps the API path as declared by
       the manifest (no rewrites);
     - the consumer-side HTTP exposure of that capability (an app's bridge
       routing outbound HTTP requests to an `ApiSession`) was left to M17-19
       and is now implemented (see `M17-19`'s Implementation notes);
       record this limitation in `doc/powerbox.md` and
       `doc/develop/api-compat.md`;
   - failures return a sanitized error without leaking capability ids or
     tokens.

R7. Keep direct `SessionContext.request` unimplemented with the existing
   message; document that postMessage + `claimRequest`/`fulfillRequest` is the
   contract (as upstream). `shareCap` stayed unimplemented in this step and
   M17-14 has since implemented it.

R8. Add tests for lookup/matching, provider selection, fulfillRequest,
   create-new with/without an offer, manifest PowerboxApi dispatch, decline/
   cancel cleanup, and capability release on expiry/shutdown. Update
   `doc/powerbox.md`, `doc/develop/api-compat.md` and developer packaging
   notes as needed (including the explicit omitted identity/email/
   web-publishing sources and the consumer-side API exposure that M17-19 has
   since implemented); no
   capability or display info is logged raw.

## Design

### Source builder and metadata (resolved choice 3)

`internal/server/main/powerbox_sources.go` (no new table, no migration, no
startup cache, no install hook):

```go
type powerboxSourceKind string
const (
    pbSourceKeyring      powerboxSourceKind = "keyring"
    pbSourceProviderGrain powerboxSourceKind = "provider-grain"
    pbSourceCreateNew    powerboxSourceKind = "create-new"
    pbSourceManifestAPI  powerboxSourceKind = "manifest-api"
    pbSourceNetwork      powerboxSourceKind = "network"
)

type powerboxChoice struct {
    Kind        powerboxSourceKind
    ProviderID  string // "grain:<id>", "pkg:<pkgId>:<actionIndex>", "api:<pkgId>:<name>", "network"
    GrainID     string // set for keyring/provider-grain choices
    PackageID   string // set for create-new/manifest-api choices
    ActionIndex uint32
    APIName     string
    Title       string
    ActionLabel string
    Quality     pb.PowerboxDescriptor_MatchQuality
    QueryIndex  int
}
```

`func (s *server) powerboxChoices(ctx context.Context, tx database.Tx,
accountID types.AccountID, role types.Role, query [][]byte,
offer *pb.PowerboxDescriptor) ([]powerboxChoice, error)`:

- decode the query entries; on decode error return the existing
  `errShellPowerboxBadQuery` path;
- keyring: iterate `tx.AccountKeyring(accountID).AllUiViews()`, read
  `tx.GrainViewInfo(id)` (the same loop as `handleShellPowerboxMatch`), and
  match the cached `matchRequests` list against each query descriptor;
- provider grains: the same loop also reads `matchOffers` for the offer flow
  (offer descriptor matched against each grain's cached `matchOffers`);
- create-new: list packages visible to the account/role with the same
  predicate as `packageAccessibleTo` (global, owner's, or admin) using an
  account-id-scoped query so listing cannot create an account; read
  `pkg.Manifest.Actions()` and inspect `action.Input().Which()`:
  `none` → request-flow choice; `capability` → offer-flow choice whose
  `Capability()` descriptors are matched against the offered descriptor;
  skip actions whose input union is malformed/unknown with a debug log;
- manifest APIs: read `pkg.Manifest.BridgeConfig()` (handle a null/absent
  BridgeConfig), iterate `PowerboxApis()`, skip entries with an empty name or
  an unreadable `Tag()`; build the API's provision descriptor from the
  `PowerboxApi.tag` (a `PowerboxDescriptor` whose tag list is the API's tag,
  with the API's name in the descriptor) and match it against the query; the
  `ApiSession.PowerboxTag` fields (canonicalUrl/oauthScopes) participate
  through the normal tag matcher;
- network: keep the existing `powerbox.WantsIpNetwork` candidate logic;
- sort choices by quality order (`preferred`, then `acceptable`, then
  `unacceptable` last) and then by `Title`, `ProviderID`; drop choices whose
  overall quality is `unacceptable`, so they never reach the shell.

Manifest decoding is defensive: `Action.Input()`/`BridgeConfig()` errors and
unknown variants are logged at debug and skipped, never fail install or the
shell call. No manifest bytes are mutated or persisted, so the legacy importer
needs no mapping (see Legacy import parity).

### Matching and specificity (resolved choice 6)

Extend `internal/common/powerbox/match.go` (keep existing bool helpers):

- `func QualityOrder(q pb.PowerboxDescriptor_MatchQuality) int`: preferred=0,
  acceptable=1, unacceptable=2, any unknown enum value treated as acceptable
  (between 1 and 2) so future values do not break ordering.
- `func DescriptorLessOrEqualSpecific(a, b pb.PowerboxDescriptor) bool`: every
  tag of `a` is matched by some tag of `b` using the existing
  tag-id/value matcher (`valuesMatch`); null tag value in `a` matches any
  value, null in `b` only matches null in `a`, lists of structs compare as
  sets per the existing recursion. `DescriptorStrictlyLessSpecific(a, b) =
  lessOrEqual(a,b) && !lessOrEqual(b,a)`.
- `func MatchQuality(query, provisions [][]byte) (matched bool, quality
  pb.PowerboxDescriptor_MatchQuality, err error)`: decode descriptors,
  enumerate matching pairs; discard a pair when its query descriptor is
  strictly less-specific than another matching query descriptor or its
  provision descriptor is strictly less-specific than another matching
  provision descriptor; among remaining pairs choose the best quality by
  `QualityOrder` (ties prefer the first pair in query order). Empty query
  returns `matched=false`. `MatchQuery` keeps its bool contract for existing
  callers (`claimRequest` etc.).

### Provider session flow (resolved choices 1, 5)

1. Sealed cookie: append to `internal/capnp/cookie.capnp`
   `GrainSession.powerbox @4 :PowerboxSession` with
   `struct PowerboxSession { kind @0 :Text; requestingGrainId @1 :Text;
   queryIndex @2 :UInt32; offerToken @3 :Text; tabId @4 :Text }`, and an
   additive `Powerbox *PowerboxSession` field in
   `internal/server/session/grain.go`. An ordinary grain session has an empty
   purpose and behaviour is byte-for-byte unchanged.
2. Server-side registry addition in `powerbox.go`: `providerSessions
   map[string]*providerSession` keyed by an opaque `sessionId` (128-bit
   token, never logged), holding `{bindings powerboxBindings, kind,
   requestingGrain, queryIndex, offerToken, mintedRequestTokens
   []string, expires time.Time}`. `sweepLocked` expires sessions and calls
   the release path for their minted tokens; shutdown releases all entries
   (use the existing `close()`/sweeper lifecycle).
3. Shell bridge endpoints (register in `registerShellBridge`,
   `shell_bridge.go` route list):
   - `POST /shell/api/powerbox/providers/session`
     `{"requestingGrainId","providerId","kind","queryIndex","tabId",
     "offerToken"?}` → validates access, starts the provider grain container
     lazily (reuse `beginGrainActivity`/`currentGrainView`-equivalent helper;
     never execute the app before selection), seals the purpose cookie and
     returns `{"sessionId","sessionUrl"}`;
   - `POST /shell/api/powerbox/providers/{sessionId}/close` → validates the
     caller's account/session binding against `providerSession.bindings`,
     removes and releases the session and every `mintedRequestTokens` entry
     (unknown/foreign ids are ignored like `dismissNotification`);
   - `POST /shell/api/powerbox/providers/fulfill` is NOT needed: fulfillment
     goes provider → registry → SSE.
   The URL builder lives in Go (`scheme` from request/TLS setting like
   `grainOrigin`; host `ui-<subdomain>.<root>`); the shell embeds it as an
   iframe in the modal and closes the iframe on modal close.
4. Grain session entry: in `getWebSessionWithOptions`, when
   `sess.Powerbox != nil`, verify the provider grain matches
   `sess.Powerbox`'s target (the cookie was minted for that grain and session;
   the account grant is still resolved live as usual) and after constructing
   the ordinary session context/WebSession, call the provider method instead
   of `newSession`:
   - request kind: decode the original query descriptors from the provider
     selection (re-read from the package/view cache; return an error if the
     provider no longer advertises the matched descriptor), sort the matched
     subset best-match-first (quality then query order), build `requestInfo`,
     call `mainView.NewRequestSession` with `UserInfo`, `SessionContext` =
     `powerboxSessionCtxImpl`, the web-session type id/params, `requestInfo`
     and `sess.TabID`;
   - offer kind: resolve the offer entry by token (without consuming it —
     only `fulfillRequest`/accept consumes it) to get the offered
     capability + descriptor, call `mainView.NewOfferSession(..., offerCap,
     descriptor, sess.TabID)`.
   The returned `UiSession` is served exactly like `newSession`'s (same
   session caching key extended with the powerbox purpose so a provider
   session never collides with the ordinary session for that grain/tab).
5. `powerboxSessionCtxImpl` embeds `sessionCtxImpl` and adds
   `fulfillRequest`: verify the capability's descriptor matches one of the
   requestInfo descriptors and the requested permissions are within the
   provider's grant (check `requiredPermissions` against `perms`; a provider
   cannot grant more than the user has on it), build the display info copy,
   register the capability through `addRequest(bindings{account, requesting
   grain, user session}, matchedDescriptors, capClient)` (single-use token,
   10-minute TTL), append the token to the providerSession's
   `mintedRequestTokens`, and push the `powerboxFulfilled` SSE frame to the
   owning shell subscription(s): `{"type":"powerboxFulfilled","sessionId",
   "token","queryIndex","done"}`. `done` is true when the provider session
   closes or the user cancels. `requiredPermissions` must be a subset of the
   provider's own present permissions and the live grant; otherwise return an
   `exc.Failed`/`PermissionDenied` with a sanitized message.
   The ordinary `sessionCtxImpl.FulfillRequest` stays `Unimplemented`;
   `powerboxSessionCtxImpl` returns a clear sanitized error if a provider
   tries to fulfill on a non-request session.
6. Shell side: on `powerboxFulfilled`, post the flat reply
   `{rpcId, token}` (or `{rpcId, error}`) to the captured validated origin of
   the originating request, keep the provider modal open until closed, and on
   close/cancel post `{rpcId, error: <cancelled>}` when no token was minted
   and call the close endpoint. The existing one-request-at-a-time picker
   behavior stays until the modal closes.

### Create-new, offer providers and manifest APIs (resolved choices 2, 7, 8)

- Create-new request provider: the choice's handler calls
  `createGrainFromPackage` (with the account/session authority and title from
  the package/action display info), then obtains the new grain's WebSession
  through the normal session path and registers it with `addRequest` bound to
  the requesting grain/session, pushing the token over SSE to the shell
  (same `powerboxFulfilled` shape; `done:true`). The new grain appears in the
  keyring on refresh. If creation fails after selection, return a sanitized
  error to the requesting iframe (`{rpcId, error}`), create nothing partial
  (reuse the existing transaction ordering), and log without the token.
- Offer modal choices: `GET /shell/api/powerbox/offers/{token}/choices`
  returns `{"choices":[...]}` built by matching the offered descriptor
  against provider grains' `matchOffers` and create-new actions'
  `Action.input.capability`; no baseline keyring action is listed as a
  provider (those remain the existing add/open/save/dismiss buttons). The
  offer SSE/JSON adds `kind`, `providerId`, `quality` from the same matching
  for capnp `OfferInfo @6-@8`. Selecting a choice opens the provider session
  with `kind:"offer"` and `offerToken`; the provider session's
  `newOfferSession` gets the offered capability and descriptor; offer
  fulfillment calls the existing `resolveShellOffer` path (attach to keyring
  or create through the action), audited/notified like today's accept.
  Create-new with capability input is only offered from the offer modal.
- Manifest `PowerboxApi` provider (`powerbox_api_session.go`):
  `apiSessionImpl` embeds `websession.WebSession` (same generated server
  interface shape as `hacksession` wrappers) and wraps each method by
  copying the request's headers into a new request with
  `X-Sandstorm-Api: <name>` and `X-Sandstorm-Permissions:
  <intersected names>` before delegating to the provider's container
  WebSession; permissions are recomputed from the database on every call
  (manifest `PowerboxApi.permissions` ∩ live grant), and a loss of any
  permission revokes the capability (release the client and fail the call
  with `PermissionDenied`, sanitized). Register as a request entry bound to
  the requesting grain; the requesting app claims it through the normal
  `claimRequest` flow. The existing container web-session proxy gains one
  additive option (`extraHeaders map[string]string`, or equivalent) so the
  wrapper's headers reach the app bridge; no parallel HTTP path is added.
  Consumer-side HTTP transport of `ApiSession` was left to M17-19 and is now
  implemented (see `M17-19`'s Implementation notes).

### Shell dialog (resolved choices 4, 8)

`shell/views/powerbox.js` and `shell/powerbox.js`:

- candidate rendering already reads `req.candidates`; add per-candidate
  rendering for `kind` labels/`actionLabel`/`quality` badges and one
  accessible list grouped only by sort order (quality order then label), with
  the existing modal/aria/focus-trap markup and no new autofocus.
- provider choices open a second modal layer (stacked modal) containing the
  provider iframe (`src` returned by the session endpoint), with a Close
  button that calls the close endpoint and clears state; while the provider
  modal is open the request picker action buttons are disabled (one powerbox
  interaction at a time).
- the offer modal shows the "Use with..." list beneath its action buttons;
  clicking a choice opens the provider modal in offer mode.
- all new strings go through `en.json` + `go generate
  ./internal/browser/intl/...` and must be added to
  `jstest/string-allowlist.txt` if they are literal JS keys; tests use the
  existing DOM stub/Node harness.

## Steps

1. Recode the doc-level facts in code: extend `internal/capnp/cookie.capnp`
   (`GrainSession.powerbox @4`) and `internal/server/session/grain.go`; add
   the `powerboxSessions` registry entries + sweep/release in `powerbox.go`;
   implement `DescriptorQuality`/specificity in `internal/common/powerbox/
   match.go` with tests.
2. Add `internal/server/main/powerbox_sources.go` (visible packages,
   manifest `Action.input`/`bridgeConfig.powerboxApis` parsing, keyring and
   cached `ViewInfo.matchRequests`/`matchOffers` matching, quality sort and
   unacceptable filter, network source kept) and wire it into
   `handleShellPowerboxMatch` replacing the inline loop; add
   `GET /shell/api/powerbox/offers/{token}/choices` and extend
   `shellPowerboxCandidateDTO`/`shellPowerboxOfferDTO` with the new fields;
   append `OfferInfo @6-@8` in `capnp/external.capnp` and populate them from
   `offerFromEntry`.
3. Add the provider session endpoints and helper: `POST /shell/api/powerbox/
   providers/session`, `POST /shell/api/powerbox/providers/{sessionId}/close`;
   extend `getWebSessionWithOptions`/session context construction for
   `sess.Powerbox` (request and offer kinds); implement
   `powerboxSessionCtxImpl.FulfillRequest` and the SSE `powerboxFulfilled`
   frame on the existing shell event sink; extend the session cache key with
   the powerbox purpose.
4. Implement the three provider handlers: create-new (`none`) request
   provider using `createGrainFromPackage` + WebSession request registration;
   create-new (`capability`) and grain `matchOffers` offer providers using
   `newOfferSession` + `resolveShellOffer`; manifest `PowerboxApi` provider
   (`powerbox_api_session.go`) with header injection, permission intersection
   and revocation through the additive container web-session option.
5. Extend shell JS: candidate rendering with kind/label/action/quality
   ordering and unacceptable filtering, provider modal iframe + close,
   "Use with..." offer choices, SSE `powerboxFulfilled` handling, sanitized
   errors, i18n catalog regeneration, string allowlist.
6. Add tests, docs (`doc/powerbox.md`, `doc/develop/api-compat.md`,
   `doc/develop/shell-bridge.md`) and run the full DoD.

## Tests

- `TestPowerboxDescriptorQualityMatching` (preferred/unacceptable/specificity,
  including "files except video files" and strictly-less-specific
  elimination; numeric enum order is not used).
- `TestPowerboxQueryMatchesTagsMimetypesVerbs` (existing matching cases
  preserved).
- `TestPowerboxSourceListDoesNotLeakCapability` (choices carry no capability,
  capability id, or descriptor bytes; providers not started until selection).
- `TestPowerboxSourceListIncludesCreateNewAndManifestAPI` (manifest
  `Action.input.none`/`.capability`, `powerboxApis` tag matching, malformed
  entries skipped, visibility predicate applied, no account created by the
  listing).
- `TestPowerboxRequestProviderFulfillsWithToken` (select provider →
  `newRequestSession` called with sorted requestInfo/tabId →
  `fulfillRequest` → SSE event → token claimable by requesting grain and
  single-use).
- `TestPowerboxCreateNewProviderRunsOnlyAfterSelection` (container/action not
  started on listing/selection failure; created on selection; project quota
  and sandbox path preserved).
- `TestPowerboxCreateNewWithInputCapabilityUsesOfferSession` (offer modal
  choice creates grain and calls `newOfferSession` with the offered
  capability/descriptor; not offered in request flow).
- `TestPowerboxCreateNewClaimsIntoRequestingGrain` (request entry bindings,
  `claimRequest` works, wrong grain/session refused).
- `TestPowerboxOfferProviderOpensNewOfferSession` (grain `matchOffers`
  provider listed for an offer, opens provider session, fulfillment goes
  through `resolveShellOffer`).
- `TestPowerboxManifestPowerboxApiDispatchHeadersAndPermissions` (ApiSession
  wrapper forwards `X-Sandstorm-Api`/`X-Sandstorm-Permissions` = manifest
  permissions ∩ live grant, refuses on narrowed grant and releases the
  capability; exact manifest API path preserved).
- `TestPowerboxCancelProviderReleasesCapability` (close/cancel releases all
  minted request entries and the provider session; expiry sweep does the same;
  shutdown releases).
- `TestPowerboxManifestProviderMetadataSurvivesInstallUpdate` (stored
  manifest fields survive install/update; unsupported provider entry ignored,
  install succeeds).
- `TestPowerboxViewInfoMatchListsSurviveSessionCache` (`matchRequests` and
  `matchOffers` cached and read back after a session starts).
- JS powerbox dialog test for combined choices, quality ordering,
  unacceptable filtering, provider modal open/close and "Use with..." offer
  choices (extend `jstest/powerbox.test.js` and the view test).

## Legacy import parity

Legacy manifests already contain action and `powerboxApis` metadata inside
the stored `Spk.Manifest` blob, and this step adds no user-data table or
migration: provider metadata is read on demand from the imported manifest, so
no new `M7-05a` mapping row and no new fixture assertion are needed. Update
the `doc/develop/api-compat.md` capability table row for powerbox sources to
state that provider metadata comes from imported manifests while provider
sessions and provider-side ApiSession are live-only; consumer HTTP exposure
was implemented in M17-19.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not let a provider invoke an app action, container or session before the
  user selects it, and do not expose the provider's capability, capability id
  or descriptor bytes in the choice list.
- Descriptor matching must be the schema's set/intersection rule with quality
  and specificity, not array equality or a single "any tag" check. Quality
  order is preferred > acceptable > unacceptable; never compare the numeric
  enum values. The specificity check is the syntactic implication over tags
  described above (null=wildcard, struct recursion, struct-list sets) — keep
  it conservative rather than guessing values.
- `newRequestSession`/`newOfferSession` calls must carry the same
  user/session binding and the requesting tab's `tabId`; do not mint a token
  before fulfillment succeeds. Provider sessions must not collide in the
  grain session cache with the ordinary session for the same grain/tab:
  extend the cache key with the powerbox purpose.
- The provider purpose cookie is additive (`powerbox @4`); ordinary grain
  sessions and their existing sealed cookies must keep working untouched.
  The purpose is revalidated server-side against the target grain and the
  live grant; the cookie supplies identity/purpose only.
- Manifest `PowerboxApi` dispatch must enforce the manifest permission subset
  ∩ the live user grant on every call; a stale cached grant is a privilege
  bug. Add the headers through one additive option on the existing container
  web-session proxy, not a second HTTP path.
- Reading provider metadata must use the account-scoped package query and the
  same visibility predicate as `packageAccessibleTo`; never call the
  credential-taking package helper on a read path (it can create an account).
- A canceled/expired choice must release its capability; registry sweeps must
  cover providers, provider sessions, selections and requests alike. Close,
  cancel and flock shutdown must not leak a provider container session or a
  minted capability.
- One postMessage request has one `rpcId` and yields at most one token reply
  for that `rpcId` (query list = alternative descriptors); a provider session
  may fulfill repeatedly while open, but each fulfillment creates its own
  single-use request entry with the same account/requesting-grain/user-session
  bindings.
- Failures must return a sanitized error without leaking capability ids,
  tokens or descriptor bytes; never log a token or a capability.
- Schema ordinals are frozen: never renumber provider fields to fit a design.
  New fields are `cookie.GrainSession.powerbox @4` and `OfferInfo` `@6-@8`
  only; no new `ExternalApi` method.
- The JS shell has no `EventSource` in some test environments and
  `jstest/string-allowlist.txt` gates literal strings: route new strings
  through `en.json` keys and allowlist any new literal, and keep the DOM
  stub tests' modal stack/focus-trap/aria contract intact.

## Implementation notes

Implemented on branch `step/M17-12-powerbox-provider-parity`; committed as
`M17-12: full powerbox provider parity`.

Schema additions (append-only): `internal/capnp/cookie.capnp`
`GrainSession.powerbox @4 :PowerboxSession`; `capnp/external.capnp`
`OfferInfo` `kind @6`, `providerId @7`, `quality @8`. No new `ExternalApi`
method, no database migration (next free migration version is still **24**).

Files added: `internal/server/main/powerbox_sources.go` (choice builder:
packages/manifest actions, on-disk BridgeConfig `powerboxApis`, cached
`ViewInfo.matchRequests`/`matchOffers`, network), `powerbox_session.go`
(`powerboxSessionCtxImpl.FulfillRequest`, purpose validation,
`matchedRequestDescriptors`), `powerbox_provider_handlers.go`
(`POST /shell/api/powerbox/providers/session` and `/providers/{sessionId}/close`,
create-new/manifest-API/offer flows), `powerbox_api_session.go`
(provider-side `ApiSession` wrapper with per-call permission intersection and
header injection). `internal/common/powerbox/match.go` adds `QualityOrder`,
`DescriptorLessOrEqualSpecific`, `DescriptorStrictlyLessSpecific`,
`MatchDescriptorLists` and `MatchQuality`; existing bool helpers unchanged.
Shell bridge: candidate DTO gains `kind`, `providerId`, `label`, `actionLabel`,
`quality`; `GET /shell/api/powerbox/offers/{token}/choices`; SSE stream emits
`powerboxFulfilled` frames alongside offers. JS shell: candidate/provider
modal, "Use with..." offer choices, SSE fulfillment handling and close endpoint.
`doc/powerbox.md`, `doc/develop/api-compat.md`, `doc/develop/shell-bridge.md`
updated in the code commit.

Deviations (numbered):

1. **BridgeConfig is not in the stored `Manifest`.** `capnp/package.capnp` puts
   `bridgeConfig` on `PackageDefinition`, while Tempest stores only the
   `Manifest` blob. The builder therefore reads `powerboxApis` on demand from
   the installed package's `sandstorm-http-bridge-config` file (written by
   `spk pack` into the package directory); a missing or malformed file is
   skipped at debug. Action metadata still comes from the stored manifest.
2. **Added `PowerboxSession.sessionId @5`.** The design's cookie fields
   (`kind`, `requestingGrainId`, `queryIndex`, `offerToken`, `tabId`) carried
   no way to look up the original query descriptors server-side; an
   append-only opaque id field maps the purpose back to the provider session
   registry entry (also the expiry/close handle).
3. **`sessionUrl` uses the existing grain entry.** The step sketched
   `/?sandstorm-sid=`; the server's grain session handler only accepts
   `/_sandstorm-init`, so the URL is
   `/_sandstorm-init?sandstorm-sid=...&sandstorm-tab=...&sandstorm-powerbox=1&path=/`.
   The sealed cookie (now carrying `powerbox @4`) remains the boundary.
4. **Keyring `matchRequests` grains are reported as `kind:"provider-grain"`**
   (they open `newRequestSession`); the direct keyring -> `claimRequest` path
   stays supported through `/requests/begin` for any client that sends
   `kind:"keyring"`.
5. **Create-new (`input.none`) and manifest-API request providers return the
   single-use token synchronously** (`{"token":...,"done":true}`) instead of a
   `powerboxFulfilled` SSE frame, because they run no provider UI session; the
   shell posts the same flat `{rpcId, token}` reply.
6. **Manifest API provider grain**: `findOrCreateAPIGrain` reuses an existing
   accessible non-trashed grain of the package from the caller's keyring, else
   creates one from action 0 (after selection).
7. **ApiSession forwards the request path unchanged** (no `PowerboxApi.path`
   prefix rewrite; "no rewrites" in R6) and injects `X-Sandstorm-Api` /
   `X-Sandstorm-Permissions` through `WebSession.Context.additionalHeaders`;
   there was no pre-existing container web-session proxy, so the wrapper's
   methods build a forwarded call per method (copy params into the new call's
   message, add headers, relay results). Consumer-side HTTP exposure was left
   to M17-19 and is now implemented.
8. **Offer provider `fulfillRequest`** accepts the capability via
   `resolveShellOffer` `"add"` (adds no new action parameter), consumes the
   original offer and closes the provider session.
9. **Matching quality rule**: the pair's quality is the query descriptor's
   quality (`preferred`/`acceptable`/`unacceptable`), except that a provision
   marked `unacceptable` always yields `unacceptable` (an app cannot promote
   itself via provision quality). Unknown future enum values sort as
   acceptable.
10. **Omitted sources** (identity, email, web-publishing) are documented in
    `doc/powerbox.md`; `create-new` is the new-grain source.

Tests added: `TestPowerboxDescriptorQualityMatching` (common/powerbox),
`TestGrainSealUnsealPowerboxPurpose` (session),
`TestPowerboxViewInfoMatchListsSurviveSessionCache`,
`TestPowerboxSourceListDoesNotLeakCapability`,
`TestPowerboxSourceListIncludesCreateNewAndManifestAPI`,
`TestPowerboxRequestProviderFulfillsWithToken`,
`TestPowerboxCancelProviderReleasesCapability`,
`TestPowerboxManifestProviderMetadataSurvivesInstallUpdate`,
`TestPowerboxProviderSessionURLRoundTripsCookie`,
`TestPowerboxManifestPowerboxApiDispatchHeadersAndPermissions`,
`TestPowerboxCreateNewProviderRunsOnlyAfterSelection`,
`TestPowerboxCreateNewWithInputCapabilityUsesOfferSession`,
`TestPowerboxOfferProviderOpensNewOfferSession` (all in
`internal/server/main/powerbox_parity_test.go`), plus two JS tests in
`jstest/powerbox.test.js` (provider modal/fulfilled/close and offer "Use
with..." choices). The step's `TestPowerboxQueryMatchesTagsMimetypesVerbs`
corresponds to the existing matcher tests (preserved). Manual browser/real-app
checks were not run (no installed launcher).

Definitions of done: `make build`, `./scripts/run-tests.sh -count=1 -timeout 30m`,
`./scripts/run-js-tests.sh`, `go generate ./internal/browser/intl/...`,
`./scripts/doc-check.sh` all pass.
