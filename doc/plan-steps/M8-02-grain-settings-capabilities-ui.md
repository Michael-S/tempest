# M8-02 - Grain settings: offered and saved capabilities

Milestone: M8 - Post-baseline parity follow-ups
Plan item: M8.2 (added 2026-12-16 from the Sandstorm `dev` baseline review)
Depends on: M4-03a, M4-03b, M4-04a, M4-04b, M7-03a
Blocks: nothing
Size: 3-5 days
Status: implemented (2026-12-16); see Implementation notes at the end.

## Context

`M4-03b` added `GrainSavedCapabilities(grainID)` in
`internal/server/database/queries.go:2400-2446`, returning an 8-byte SHA-256
prefix, label, canonical object id and creation time for each
`sturdyRefs` row owned by a grain (`ownerType='grain'`), with **no UI**. The
shell has the open-grain menu and share dialog, but no grain settings page.
`M4-04a`/`M4-04b` register powerbox offers in memory and the app's cached
`grain.ViewInfo.matchRequests`/`matchOffers` are stored in
`grains.cachedViewInfo`; `M4-04c` implements the request picker.

On Sandstorm `dev` (commit `c7f98049b` and follow-ups `17ddfbc9f`/`208a745a0`),
grain settings show two lists: offered capabilities (decoded from
`grain.cachedViewInfo.matchRequests`, with descriptor quality/tags and known
`ApiSession` details) and saved/received capabilities (with label, kind,
provider details, role details) and a revoke action
(`dropGrainCapabilityAndRestart` in
`sandstorm_code/shell/imports/server/grain-capabilities.js`). Tempest has the
data and drop semantics but no owner-facing view or revoke surface, so a grain
owner cannot see or revoke capabilities an app saved.

## Goal

A grain owner (or admin) can open a settings view for a grain and see the
capabilities the app offers/accepts and the capabilities the grain has saved,
and can revoke a saved capability from that view. Revocation uses M4-03b's
last-reference rules and calls `MainView.drop` only when the last reference is
gone.

## Requirements

R1. **Schema (append-only).** Append to `capnp/external.capnp`:
   - a struct for an offered capability descriptor summary (quality text,
     list of tag summaries: tag id hex/text, optional known interface name and
     decoded `ApiSession` details, `unreadable` bool when the tag payload
     cannot be decoded);
   - a struct for a saved capability (8-byte `tokenHashPrefix :Data`, label,
     kind text, creation time, optional provider grain id/role summary);
   - `UiView.Controller.listCapabilities @14 () -> (offered :List(...), saved
     :List(...))` and `revokeCapability @15 (tokenHashPrefix :Data) -> (ok
     :Bool, message :Text)` (check the next free ordinal at implementation;
     never reuse or renumber; generated `*.capnp.go` stays gitignored).
   The wire format must never carry the full token or a usable bearer secret.

R2. **Authorization and ownership.** Both methods require the caller to own the
   grain or hold the admin role, using the same check as `getDebugLog` /
   `authorizeGrainWrite` (`internal/server/main/viewcontroller.go`). A
   non-owner gets `ErrNoAccess`; a missing grain behaves like other controller
   methods. Trashed grains: listing may follow existing read authorization,
   revoke on a trashed grain should return the same refusal as other writes
   where applicable.

R3. **Offered list.** Decode the grain's cached `ViewInfo` (the same
   `grains.cachedViewInfo` data used to match powerbox requests) and return
   `matchRequests`/`matchOffers` descriptors whose quality is not
   `"unacceptable"`, mirroring Sandstorm's `offeredCapabilityFields`. Decode
   only known tag payloads (`ApiSession.PowerboxTag`: canonical URL,
   authentication, OAuth scopes if the schema exists); keep arbitrary
   pointers out of the response and mark unknown payloads `unreadable`. An
   invalid/absent cache returns an empty offered list, not an error.

R4. **Saved list.** Build from `GrainSavedCapabilities` (plus, if needed, a
   new query returning the row's kind/source); classify at least `grainObject`
   (canonical app object saved through `SandstormApi.save`) and `grainView`
   (keyring/user view entry) and default to `unknown`. Sanitize/fold labels to
   one line and cap length. Return hash prefixes, never tokens. Do not include
   keyring rows (`ownerType='userkeyring'`) in the grain's saved list: those
   belong to users, and M4-03b deliberately leaves them alone.

R5. **Revoke.** Resolve `tokenHashPrefix` to exactly one `sturdyRefs` row
   scoped to `ownerType='grain' AND owner=grainID`:
   - reject an ambiguous prefix with a clear error (never revoke the wrong
     row); a prefix with no match is idempotent success or a clear "already
     gone" response (choose and test one);
   - delete the row in a transaction (new `database` query, e.g.
     `DeleteGrainRefByHashPrefix`, returning the object id and whether a row
     was deleted);
   - after commit, call `MainView.drop` outside the transaction **only** when
     `CountRefsToObject(grainID, objectID)` is zero, reusing M4-03b's
     `lastRefGone`/`notifyObjectDropped` semantics. Leaving keyring references
     in place still counts.
   - do not delete the app's object/data, and do not touch other grains' rows.
   - write an audit row (`capability.revoke`, target grain id, detail hash
     prefix + folded label) through `writeAudit` when a row is deleted. The
     detail must not contain a token.

R6. **Shell UI.** Add a grain settings surface reachable from the open-grain
   menu (e.g. a "Settings" item and route `#/grain/<id>/settings` or an
   in-shell panel; choose the route/model shape that fits the existing tea
   model and document it in Implementation notes). It shows:
   - an Offered capabilities section with quality/tag/interface summaries and
     an empty state;
   - a Saved capabilities section with label, kind, created time and a
     Revoke button per row; revoke asks for confirmation, then refreshes both
     lists; failures show an inline error;
   - no token text anywhere, and no action on a non-owner view (the server
     also enforces).
   All new strings go through the `M7-03a` catalog and all controls meet
   `M7-03b` (aria labels, focus ring, modal focus trap); narrow layout must
   work at 360px. Follow the existing wasm `h()`/message patterns.

R7. **Docs.** Add a short section to `doc/powerbox.md` (the M4-04a design note)
   and `doc/develop/api-compat.md` describing the settings listing, what kinds
   are shown, and the revocation semantics (stored refs only; restored
   saved-view capabilities on an already-open connection were revoked only
   after `M17-16`, which closes this step's already-open gap for platform
   capabilities).

R8. **Tests.** Host tests for the server logic and any pure helpers:
   - `TestListCapabilitiesOfferedDecodesDescriptors` (quality/tags/unknown
     unreadable, invalid cache);
   - `TestListCapabilitiesSavedOmitsToken`;
   - `TestRevokeCapabilityRequiresOwnerOrAdmin`;
   - `TestRevokeCapabilityPrefixAmbiguousRejected`;
   - `TestRevokeCapabilityDropsWhenLastRefGone` (with a keyring ref present,
     `MainView.drop` is not called; removing the last ref calls it once);
   - `TestRevokeCapabilityWritesAudit`;
   - `TestRevokeCapabilityScopedToGrain` (another grain's prefix cannot be
     revoked).
   The wasm shell is type-checked by `make build`; i18n extraction/allowlist
   gates must pass.

## Steps

1. Append the structs/methods to `capnp/external.capnp`; add server methods
   in `viewcontroller.go` and DB helpers in `queries.go`.
2. Implement offered decoding, saved listing and revoke with audit + drop
   semantics; add tests.
3. Add the shell settings view/menu item, strings, confirmation modal and
   refresh; run the i18n/accessibility gates.
4. Update docs; `make build`; `./scripts/run-tests.sh -count=1`.

## Tests

Listed in R8; add the exact names to the implementation notes and prove RED
with mutations (e.g. sending the token, dropping on every revoke, skipping
the owner check).

## Definition of done

- `./scripts/run-tests.sh -count=1` and `make build` pass.
- `scripts/doc-check.sh` and the i18n/string-allowlist gates pass.
- A grain owner can see offered/saved capabilities and revoke a saved one from
  the shell; a non-owner is refused by the server; no full token is ever sent
  to the browser.
- No schema migration; legacy import and the `M7-05a` parity table are
  unchanged (note in the parity table that the capability UI is runtime state,
  not imported).

## Pitfalls

- A hash prefix is an identifier, not a capability; still never return the full
  token or object-id-derived bearer material to the browser.
- Revocation must not delete a user's keyring view or another grain's refs.
- `MainView.drop` must run outside the DB transaction and only on the last
  reference; prior to `M17-16` an already-open connection kept live handles
  (closed for platform-handled capabilities by M17-16; the in-flight-call
  boundary remains).
- Cached `ViewInfo` may be missing or hold arbitrary app-provided pointers;
  decode defensively and never panic on malformed tags.
- Respect the append-only capnp rule and do not commit generated files.

## Implementation notes

Implemented 2026-12-16. No database schema change (no migration; next free
migration version is still **20**), so `import.go` is unchanged; the `M7-05a`
parity table row for saved capabilities notes that the capability settings UI is
runtime state, not imported.

Where things live (post-step line numbers):

- `capnp/external.capnp` (865 lines): `UiView.Controller.listCapabilities @14
  () -> (offered :List(OfferedCapability), saved :List(SavedCapabilityInfo))`
  and `revokeCapability @15 (tokenHashPrefix :Data) -> (ok :Bool, message
  :Text)` appended after `getUsage @13`; new structs `OfferedCapability` (@793),
  `OfferedCapabilityTag`, `SavedCapabilityInfo`. **Controller ordinals @0-@15 are
  now taken; the next free method is @16.** Generated `external.capnp.go` stays
  gitignored.
- `internal/common/powerbox/capabilities.go` (host-tested, in
  `scripts/run-tests.sh`): `OfferedFromDescriptors` (58-82) and `summarizeTag`
  (83-146), plus `OfferedTag`/`OfferedCapability`. `capabilities_test.go` adds
  `TestOfferedFromDescriptorsDecodesTags`.
- `internal/server/database/queries.go`: `SavedCapability` gained `GrainID`
  (and `GrainSavedCapabilities` now selects `grainId`, 2522-2573);
  `ErrAmbiguousCapabilityPrefix` and `DeleteGrainRefByHashPrefix` (2393-2458)
  delete one `ownerType='grain' AND owner=grainID` row by a 1-32-byte sha256
  prefix (SQL `substr(sha256, 1, ?) = ?`), refusing >1 match.
- `internal/server/main/capabilities.go`: `offeredCapabilities` (25-42),
  `savedCapabilityKind` (43-55), `foldCapabilityLabel` (56-80), and
  `server.notifyDroppedObject` (81-87).
- `internal/server/main/viewcontroller.go`: `ListCapabilities` (753-813) and
  `RevokeCapability` (814-887). `notifyObjectDropped` in `sandstorm-api.go` now
  delegates to `notifyMainViewDropped`, shared by `drop`/`deleted` and revoke;
  `ContainerSet.viewForGrain` exposes the running view holder without starting a
  container. `auditActionCapabilityRevoke = "capability.revoke"` is in
  `admin.go`.
- Shell (`internal/browser/main`): `FocusGrainSettings`, `Model.GrainSettings`
  (`GrainSettingsState`, plain-Go copies), messages/handlers in `message.go`
  (`LoadCapabilities` 2794-2906, result/confirm handlers 2908-3000), view
  `viewGrainSettings` (view.go 2144-2178), `viewOfferedCapabilities`
  (2179-2261), `viewSavedCapabilities` (2262-2330),
  `viewRevokeCapabilityDialog` (2345-2389); menu item and modal wiring in
  `View`, `modalKey`/Escape handling in `a11y.go`/`message.go`; 30 new
  `capabilities.*` and 2 `grain.settings*` catalog keys in `en.json`; CSS in
  `internal/server/embed/style.css`.
- Docs (R7): `doc/powerbox.md` "Grain settings: offered and saved capabilities
  (M8-02)" section; `doc/develop/api-compat.md` capability-lifecycle bullet;
  `doc/migrate-from-sandstorm.md` saved-capabilities row mentions the runtime UI.

**Tests (R8).** `internal/server/main/capabilities_test.go`:
`TestListCapabilitiesOfferedDecodesDescriptors` (quality/tags/ApiSession
details/opaque and non-struct unreadable/unacceptable skipped, absent and
corrupt cache empty), `TestListCapabilitiesSavedOmitsToken` (hash prefix, folded
and capped label, keyring rows excluded, no token), `TestRevokeCapabilityRequiresOwnerOrAdmin`,
`TestRevokeCapabilityPrefixAmbiguousRejected`,
`TestRevokeCapabilityDropsWhenLastRefGone` (keyring ref prevents drop; last ref
drops once), `TestRevokeCapabilityWritesAudit`,
`TestRevokeCapabilityScopedToGrain`. `internal/common/powerbox/capabilities_test.go`:
`TestOfferedFromDescriptorsDecodesTags`. RED proven by seven compiling
mutations (skip owner check, drop on every revoke, accept ambiguous prefix,
skip/rename audit action, send full hash, unscoped lookup, include unacceptable
descriptors): each failed its named test.

**Deviations (numbered).**

1. **Offered list reads `matchRequests` only.** R3 says
   "`matchRequests`/`matchOffers` ... mirroring Sandstorm's
   `offeredCapabilityFields`"; Sandstorm's function decodes `matchRequests`
   (the capabilities the grain offers to fulfil). `matchOffers` is the kinds of
   offers the grain accepts, the opposite direction, so it is not merged into
   the offered list.
2. **Unreadable is conservative.** Any non-null tag value on a tag id other
   than `ApiSession` is marked `unreadable` (Tempest decodes no other payload);
   known interface names are `ApiSession` and `IpNetwork`. A non-struct
   `ApiSession` value is unreadable; a null value is simply "no details".
3. **Saved provider/role summary.** `SavedCapabilityInfo` carries
   `providerGrainId` (the row's `grainId`) and `providerRole`, but the latter is
   always empty: `sturdyRefs` stores no role assignment in Tempest. Kinds are
   `grainObject` when the row has a valid object id, `grainView` when it has a
   grain and no object id, else `unknown`.
4. **Revoke outcomes.** An ambiguous prefix returns `ok=false` with a clear
   message (no exception) and deletes nothing; a prefix matching no row returns
   `ok=true` with "the capability was already gone" (idempotent); a trashed
   grain throws `ErrGrainTrashed` like other writes; prefix lengths 1-32 bytes
   are accepted (the listing sends 8). The last-reference count runs in the
   delete transaction, the audit row is written in the same transaction, and
   `MainView.drop` runs after commit only when the count is zero and the grain
   is running; a drop failure is logged, not turned into a rollback.
5. **Shared drop helper.** `notifyMainViewDropped` was extracted from
   `sandstormApiImpl.notifyObjectDropped` so `drop`, `deleted` and
   `revokeCapability` share one `MainView.drop` call shape; no behaviour change
   for M4-03b.
6. **Route and confirmation.** The shell route is `#/grain-settings/<id>`
   (with `FocusGrainSettings`), not `#/grain/<id>/settings`, because the
   `grain/` route treats the remainder as an in-grain path. Revoke asks for
   confirmation in an in-shell `viewModal` (focus-trapped, closes on Escape)
   rather than browser `confirm()`; the shell refreshes both lists after a
   successful revoke and shows a failed revoke inline.
7. **Manual browser DoD not run** (no browser/installed launcher); the shell is
   type-checked by `make build` (TinyGo wasm) and verified by reading; the
   server seam is covered by the tests above.

**Verification.** `make build`, `./scripts/run-tests.sh -count=1`,
`scripts/doc-check.sh` and `scripts/ci-lint.sh` (shellcheck not installed here)
pass. Next unimplemented step in plan order is **`M8-03`** (`M8-03`'s
dependencies `M0-06` and `M2-01` are merged).
