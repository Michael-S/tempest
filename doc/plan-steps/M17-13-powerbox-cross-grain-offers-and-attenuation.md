# M17-13 - Cross-grain powerbox offers and claim attenuation

Milestone: M17 - Sandstorm parity completion
Plan item: M17.13
Depends on: M17-12
Blocks: M17-14
Size: 3-4 days
Status: implemented

## Context

Offers are currently bound to one grain/session and accepted by adding a view
to the account keyring (`powerbox.go`, `viewregistry.go`). Cross-grain offers
are refused, and `claimRequest` returns the capability with a tie membrane but
no persisted sturdy reference or attenuation of requested permissions.
Line numbers are as of Tempest commit `d13f291`.

Concrete current state:

- `internal/server/main/powerbox.go` has registry-only `offerEntry` (bindings
  `{accountID, grainID, sessionID}`, `perms`, copied descriptor/display, `cap`,
  `expires`); `resolveShellOffer` (line 998) consumes the offer, calls
  `AppPersistent.save` on the offered capability and `attachView` (line 1047).
  `bindings.grainID` is the offering grain and is the only grain used for the
  attachment.
- `ExternalApi.acceptOffer @4 (token :Text, action :Text) -> (viewId :Data)`
  (`capnp/external.capnp:58`) has no target grain parameter; the shell route
  `POST /shell/api/powerbox/offers/{token}/accept` accepts only
  `{"action": ...}` (`shell_bridge_powerbox.go:64-70,328`). `OfferInfo` fields
  end at `quality @8`; `ExternalApi` methods end at `@8`.
- `internal/server/database/migrations.go` latest version is 23; next free
  migration version is **24**. `sturdyRefs` (`migrations.go:683-743`) has
  `sha256, ownerType, owner, expires, grainId, objectId, createdAt, label,
  token`; its partial unique index `sturdyrefs_grain_object` is
  `UNIQUE(grainId, objectId) WHERE ownerType='grain' AND objectId IS NOT NULL`
  and omits `owner`, so two grains cannot hold grain-owned references to the
  same source object. `FindGrainObjectRef` (`queries_keyring.go:782`) and
  `GrainSavedCapabilities` (`queries_keyring.go:1066`) also assume
  `ownerType='grain'` rows have `grainId == owner`.
- `grants.granteeId` references `accounts(id)`; the keyring (`keyringEntries`)
  is per-account and has no target-grain/source/attenuated columns. The
  shell's `shellGrainDTO` (`shell_bridge_grains.go:63`) has no ownership flag,
  so the JS offer modal cannot currently tell owned grains from shared ones.
- Claim attenuation: `SessionContext.claimRequest @7` (`capnp/grain.capnp:532`)
  takes `requiredPermissions`, which is documented as the permissions the user
  must hold on the requesting grain, not a cap on the returned capability.
  `ClaimRequest` (`session-context.go:218-321`) validates the live grant and
  wraps the capability in `tiedHook`; `tiedPermissions` (`tied.go:92-171`) has
  a `cap []bool` used only by M6-03b API-token sessions to limit required bits.
  The returned `grain.UiView` is not wrapped, so `newSession` can pass the
  user's full live grant; `doc/develop/api-compat.md:120` records this as
  partial. `grain.UiView` has four methods (`getViewInfo @0`, `newSession @1`,
  `newRequestSession @2`, `newOfferSession @3`) and its schema comment says a
  wrapper only needs to filter `newSession`.
- No existing code has a cross-grain target, attenuation registry, or
  `attenuated`/`sourceGrain` field; `doc/powerbox.md:259` records cross-grain
  offers as refused.

## Resolved design choices

Formerly in `design_choices.md`; all three questions use the recorded
recommendations and every sub-recommendation. The handoff was applied and
deleted; do not recreate it.

1. **Cross-grain target attachment is a grain-owned sturdy reference (Q1
   option A, target limited to owned grains).** Acceptance into target grain
   `T` creates one `sturdyRefs` row with `ownerType='grain'`, `owner=T`,
   `grainId=<offering/source grain S>`, `objectId=<offered view's saved object
   id>`, `label=<offer title>`, `token=<sealed fresh token>`,
   `expires` far future (`math.MaxInt64`, like grain-saved capabilities), and
   `attenuatedPermissions=<t/f live-grant cap at accept>`. No `keyringEntries`
   row is created for `T`: the user's keyring is per-account and already holds
   `S`; the target attachment is a saved/view entry owned by `T` and appears in
   `T`'s controller `listCapabilities`/revocation UI. `T` must be a grain owned
   by the accepting account (not merely shared with it), must be live (not
   trashed) and must not equal `S`; reject the rest with clear messages.
   Cross-account means the target owner differs from the accepting account; an
   offering grain shared by another account is still allowed when the user
   holds its grant and the offered object is saved by `S`.
2. **Target delivery and restore are an append-only app-facing extension.**
   The accepted attachment is usable by `T`'s app through a new
   `SandstormApi.listAttachedCapabilities @12 () -> (attachments :
   List(AttachedCapability))` and the existing `SandstormApi.restore @4`.
   `AttachedCapability` has `token @0 :Data`, `label @1 :Util.LocalizedText`,
   `sourceGrainId @2 :Text`, `permissions @3 :Identity.PermissionSet`; token is
   the bearer token sealed in the row and is returned only to the owning
   grain's container. `SandstormApi.Restore` must resolve a grain-owned row
   whose `grainId` differs from the calling grain by restoring `objectId` on
   the source grain's `MainView` and returning an attenuated UiView membrane.
   This is a Tempest-only extension: record no Sandstorm source mapping in the
   M7-05a parity table and `doc/migrate-from-sandstorm.md`.
3. **Claim attenuation is a UiView membrane on a non-zero mask (Q2 option A,
   reject over-broad masks past the app's cached permission list).** The mask
   is `requiredPermissions`; an empty or all-false mask keeps current behavior
   (existing `tiedHook`, no attenuation registry entry). Any true bit makes the
   mask active: the claimed capability is returned through an attenuating
   membrane that resolves the user's live grant on every session-creating call
   and rewrites forwarded `UserInfo.permissions` to
   `live grant ∩ mask ∩ session permissionCap`, never widening past the mask;
   a later live-grant widening increases the effective set up to the mask.
   At claim, reject bits outside the live grant or session permissionCap with
   the existing clear refusal, and reject a mask longer than the app's cached
   `ViewInfo` permission list (when the list is known) with a clear
   "permission mask is broader than the app's permission list" refusal. This
   membrane applies to UiView capabilities (picked-grain request entries);
   non-UiView request capabilities get the tied gate with the mask intersected
   into its cap and refuse when a mask bit is no longer held. Outstanding
   attenuated capabilities live in an in-memory per-session registry released
   by `SessionContext.close`, `SessionContext.Shutdown`, and the wrapper's own
   shutdown; revocation/drop of the saved attachment or loss of the source
   grant refuses the next call. No new schema field is needed for claim
   attenuation.
4. **Transport and shell picker are additive (Q3 option A).** Add
   `ExternalApi.acceptOfferInto @9 (token :Text, action :Text,
   targetGrainId :Text) -> (viewId :Data)` (next free `ExternalApi` ordinal is
   `@9`); leave `acceptOffer @4` unchanged for ordinary attachments.
   `POST /shell/api/powerbox/offers/{token}/accept` gains optional
   `"targetGrainId" :Text`; an empty value is exactly today's behavior. The
   offer modal gains a target-grain select built from `st.grains` filtered to
   owned live grains other than the offering grain; `shellGrainDTO` gains
   `"owned":bool`. `targetGrainId` is valid only with `add`/`save` (reject
   with `open`/`dismiss`); `add`/`save` with a target create the attachment and
   return an empty `viewId`. New UI strings go through the shell `en.json`
   catalog; any literal added to shell JS must be allowlisted in
   `jstest/string-allowlist.txt`.

| Question | Choice | Sub-choices |
| --- | --- | --- |
| Cross-grain target persistence | A: grain-owned sturdyRef; migration 24 | target owned-only; same grain rejected; no keyringEntries row; source shared allowed |
| Claim attenuation | A: UiView membrane; mask = requiredPermissions | empty/all-false = current behavior; reject mask longer than cached app list; non-UiView gate-only |
| Target transport/UI | A: `acceptOfferInto @9` + JSON `targetGrainId` + picker | `targetGrainId` only for add/save; picker uses owned live grains; additive `owned` DTO flag |

## Goal

A user can accept a powerbox offer into a chosen owned grain (or keep the
existing account-keyring acceptance), and an app can attenuate a claimed
capability to a subset of permissions with persisted grain-owned sturdy
references obeying the same ownership, expiry/revocation, and live-grant rules.

## Requirements

R1. Allow an offer to name an optional target grain (or let the user choose
   from owned grains) in the shell. `ExternalApi.acceptOfferInto @9` and the
   shell accept route carry `targetGrainId`. Acceptance validates, in this
   order: the offer token's existing account/grain/session binding
   (`takeOfferForShell` semantics; a wrong session leaves the entry in place);
   non-empty target is owned by the accepting account (`Tx.GrainOwner(T) ==
   accountID`), live (not trashed), and `T != offering grain S`; the user can
   open `T` (`lookupPermissions(accountID, T)` succeeds); `S` is live/not
   trashed and the offered object is still saved by `S` (owner-scoped
   `FindGrainObjectRef(S, S, objectID)` exists); the offered capability is a
   `UiView` offer (its descriptor contains the `Grain.UiView` type-id tag;
   reject other capabilities for target attachment with a clear message).
   Cross-account target/grantee is rejected; a shared offering grain is
   allowed when the accepting user has a live grant. The offer registration
   keeps its original offering-session binding until acceptance; accepting
   consumes and releases it on every outcome. `add`/`save` with a target
   attaches to `T` (not the account keyring and not the offering grain);
   `open`/`dismiss` with a non-empty target is refused. Cross-grain acceptance
   never creates an account keyring entry.

R2. Persist accepted cross-grain attachments in `sturdyRefs` with explicit
   ownership and ordering:
   - **Migration 24** (new `upgradeSturdyRefPermissions` or similarly named
     entry in `migrations.go`): `ALTER TABLE sturdyRefs ADD COLUMN
     attenuatedPermissions VARCHAR` (nullable t/f string; NULL for existing and
     non-attenuated rows), then drop and recreate
     `sturdyrefs_grain_object` as
     `CREATE UNIQUE INDEX sturdyrefs_grain_object ON sturdyRefs(owner, grainId,
     objectId) WHERE ownerType = 'grain' AND objectId IS NOT NULL`.
     `upgradeSturdyRefPermissions` must be idempotent (use
     `addColumnIfMissing` and `DROP INDEX IF EXISTS` before `CREATE UNIQUE
     INDEX`). A target attachment row is `ownerType='grain'`, `owner=T`,
     `grainId=S`, `objectId=<canonical copied AppPersistent object id>`,
     `label=<offer title>`, `token=<SealToken(fresh token)>`,
     `expires=math.MaxInt64` (never time-expires after acceptance),
     `attenuatedPermissions=<permissionsString(live grant on S at accept, length
     = offer permissionCount)>`, `createdAt=now`. If an identical
     `(owner, grainId, objectId)` row already exists, reuse its token/row and
     set its cap to the bitwise intersection of the existing cap and the new
     live cap (never widen; do not create a duplicate).
   - Update `database.SturdyRefValue` with `AttenuatedPermissions string`
     (store NULL when empty) and `SaveSturdyRef`/`RestoreSturdyRef` selects;
     add `GrainAttachedCapabilities(grainID)`, `GrainAttachmentByHash(owner,
     hash)`, and `DeleteGrainAttachmentsByOwner(grainID)` queries in
     `queries_keyring.go`. Scope `FindGrainObjectRef` and
     `GrainSavedCapabilities` by `owner` as well as `grainId` as specified in
     Design (do not break own-grain save reuse). `RestoreSturdyRef` continues
     to require `expires > now`.
   - Expiry/revocation removes both the view and any sturdy reference, and
     releases capabilities: pre-accept offer expiry/sweep releases the
     registry cap and leaves no row; revoking an attachment (target controller
     `RevokeCapability` path, `DeleteGrainRefByHashPrefix(owner=T, prefix)`)
     deletes the row; target grain purge deletes rows with `owner=T, grainId !=
     T`; source grain deletion cascades on the `grainId` FK; lazy revocation
     in the restore/list/membrane check deletes a row when the owning account
     no longer has a live grant on `S` (`ErrNoAccess`); losing a mask bit but
     retaining access narrows effective permissions rather than deleting the
     row. Never write a raw capability id, token, or descriptor bytes to a log
     or error message; hash/prefix and grain IDs only.

R3. Add claim attenuation: `claimRequest` accepts the required-permission mask
   (the existing `requiredPermissions` argument) and returns a capability whose
   authorization is capped to the intersection of the user's live grant and
   the requested mask; subsequent permission changes re-check and may widen
   only up to the cap. Empty or all-false mask keeps current behavior. Reject
   an over-broad mask at claim time with a clear refusal rather than silently
   widening: a true bit outside the live grant or the session permissionCap,
   or (when cached `GrainViewInfo` exists) `len(requiredPermissions) >
   len(ViewInfo.permissions)`. Validate against the live database grant at
   claim, not the session snapshot, and again on every membrane call. Do not
   cache only the mask; the live grant must be resolved on each call.

R4. Ensure `tieToUser`/tied permissions honor the attenuation cap on every
   call; revocation or drop of the saved attachment/view invalidates the
   capability on the next call. Add an in-memory registry of outstanding
   attenuated caps on `sessionCtxImpl` so `SessionContext.close` and
   `Shutdown` release them (including the inner capability references); the
   wrapper's `Shutdown` unregisters itself. The membrane must forward
   `getViewInfo`, `newSession`, `newRequestSession`, `newOfferSession` and
   never leak capability contents in `String()`/errors/logs.

R5. Extend the shell offer UI (target picker for owned live grains, existing
   actions, decline), app-facing error handling and docs. Append-only schema:
   `ExternalApi.acceptOfferInto @9`, `SandstormApi.listAttachedCapabilities
   @12`, and top-level `AttachedCapability` fields `token @0`, `label @1`,
   `sourceGrainId @2`, `permissions @3`. `OfferInfo` needs no new field.
   Record the schema additions in the step's Implementation notes and the
   import parity table as no Sandstorm source mapping.

## Design

### Central types and constants

- In `powerbox.go`, extend `offerEntry` only if needed; keep original
  offering `bindings` unchanged until acceptance. Add
  `type crossGrainAttachment struct { TokenHash [32]byte; SourceGrain types.GrainID; ObjectID capnp.Struct; Label string; Cap []bool }`
  for internal return values.
- In `requestEntry`, add `isUiView bool` (true when created by
  `beginPowerboxRequestForGrain` for a picked grain's MainView; false for
  network/other caps); `addRequest` gains that parameter or a sibling helper.
- In `tied.go`/new `attenuation.go`, define:
  - `permissionMask(required []bool) (mask []bool, active bool)`: `active` is
    true iff at least one `true` bit; copy the slice; empty/all-false returns
    `active=false`.
  - `intersectPermissions(a, b []bool) []bool` sized to the longer input,
    missing bits false; `effectiveAttenuation(live, mask, sessionCap []bool) []bool`
    = `live[i] && mask[i] && (sessionCap == nil || sessionCap[i])`, sized to
    `max(len(live), len(mask), len(sessionCap))`.
  - `attenuatedUiView` implementing `grain.UiView_Server` with fields:
    `inner capnp.Client`, `db database.DB`, `accountID types.AccountID`,
    `sourceGrain types.GrainID`, `mask []bool`, `sessionCap []bool`,
    `attachmentOwner types.GrainID`, `attachmentHash []byte` (both zero/nil for
    claim membrane; set for cross-grain restore), `server *server`,
    `log *slog.Logger`, `registry *attenuatedCapRegistry`,
    `owner *attenuatedCapEntry`.
  - `attenuatedCapRegistry` with mutex, entries keyed by server pointer (and
    an index by attachment hash), `register(server, innerClient)`,
    `unregister`, `revokeAll(op)` (marks entries closed/revoked, releases
    inner clients, clears map), idempotent.
- `sessionCtxImpl` gains `caps *attenuatedCapRegistry`; initialize a fresh
  registry in every `sessionCtxImpl` construction in `server.go` (line ~1375)
  and `inbound.go` (line ~392), and pass it through
  `powerboxSessionCtxImpl`. `Close` and `Shutdown` call `c.caps.revokeAll`
  after existing cleanup; `Shutdown` remains idempotent. Unit tests that
  construct `sessionCtxImpl` with nil registry must tolerate nil (no
  registration, still enforce checks).

### Migration 24 and database queries

In `internal/server/database/migrations.go` add version 24 after 23:

```
{Version: 24, Description: "sturdyRefs.attenuatedPermissions", Up: upgradeSturdyRefPermissions},
```

`upgradeSturdyRefPermissions`:
1. `addColumnIfMissing(tx, "sturdyRefs", "attenuatedPermissions", "VARCHAR")`;
2. `DROP INDEX IF EXISTS sturdyrefs_grain_object`;
3. `CREATE UNIQUE INDEX sturdyrefs_grain_object ON sturdyRefs(owner, grainId, objectId) WHERE ownerType = 'grain' AND objectId IS NOT NULL`.

Also add the column to the fresh-schema `CREATE TABLE sturdyRefs` definition
as nullable `attenuatedPermissions VARCHAR` after `token` (new databases run
migrations on top of the base schema; keep both paths identical).

`database.SturdyRefValue` gains `AttenuatedPermissions string` (scan with
`sql.NullString`; write `nullString(v.AttenuatedPermissions)` in
`SaveSturdyRef`). `SaveSturdyRef` inserts the new column; `RestoreSturdyRef`
selects it. `FindGrainObjectRef` changes to
`FindGrainObjectRef(owner, grainID types.GrainID, objectID capnp.Struct)
(SturdyRefValue, bool, error)` with `WHERE ownerType='grain' AND owner=? AND
grainId=? AND objectId=?`; update all callers (`sandstorm-api.go`,
`powerbox.go`, `viewregistry.go`, tests) to pass the grain that owns the row:
own-grain save/open uses `(g.grainID, g.grainID, objectID)`; cross-grain
checks use `(source, source, objectID)` or `(target, source, objectID)`.
`GrainSavedCapabilities(grainID)` changes its predicate to `WHERE
ownerType='grain' AND owner = ? ORDER BY createdAt DESC, sha256` so a target
grain's controller lists its attachments alongside its own saved capabilities
(`SavedCapability.GrainID` already reports the source grain; add
`AttenuatedPermissions string` to `SavedCapability` if the shell wants to show
the cap, optional). Add:
- `GrainAttachedCapabilities(grainID types.GrainID) ([]AttachedCapabilityRow, error)`
  selecting rows `ownerType='grain' AND owner=? AND grainId IS NOT NULL AND
  grainId <> ? AND objectId IS NOT NULL AND expires > now`, newest first;
  row fields `SealedToken []byte, Label string, SourceGrain types.GrainID,
  ObjectID capnp.Struct, AttenuatedPermissions string, CreatedAt time.Time,
  Expires time.Time`.
- `GrainAttachmentByHash(owner types.GrainID, sha []byte) (SturdyRefValue, bool, error)`
  matching `ownerType='grain' AND owner=? AND sha256=? AND grainId IS NOT
  NULL AND grainId <> owner AND objectId IS NOT NULL AND expires > now`.
- `DeleteGrainAttachmentsByOwner(grainID types.GrainID) (int, error)` deleting
  `ownerType='grain' AND owner=? AND grainId IS NOT NULL AND grainId <> ?`;
  call it in the grain purge/delete transaction (same transaction that removes
  the grains row) so target attachments cannot outlive `T`.
- `DeleteGrainAttachmentByHash(owner, sha)` (or direct delete helper) for lazy
  grant-revocation cleanup; test it.
`CountRefsToObject` and `DeleteRefsToObject` keep counting/deleting every
`grainId/objectId` row (including target attachments) because target
attachments are incoming references to the source object; `DeleteRefsToObject`
must retain `ownerType='grain'` scope and now may delete attachments owned by
other grains when the source object is deleted — document this in the code
comment.

### Cross-grain acceptance path

Extend the shared acceptance body:

```
resolveShellOffer(ctx, srv, accountID, sessionID, token, action, targetGrainID) (viewID, error)
```

Validate action as today; if targetGrainID != "" require action in
{"add", "save"} (reject open/dismiss with a user-facing error, not consuming
the offer: check action/target compatibility before `takeOfferForShell`). Then
take the offer as today and `defer entry.release()`.

For targetGrainID == "" call the existing path unchanged (`attachView` to
`entry.bindings.grainID`). For a non-empty target:
1. Validate target (`Tx.GrainOwner(T) == accountID`, not trashed, `T != S`,
   `lookupPermissions(accountID, T)` succeeds) and source (`S` not trashed;
   `entry.cap` valid; descriptor contains `Grain.UiView` type-id tag — reuse a
   helper in `internal/common/powerbox` if one exists, else add
   `DescriptorIsUiView`; reject other types).
2. Ask the offered capability for its persistent object id with
   `grain.AppPersistent(entry.cap).Save` exactly as today; copy the id with
   `copyCapnpStruct`; require `FindGrainObjectRef(S, S, objectID)` exists
   (same refusal text as `attachView` for unsaved views).
3. Resolve live permissions for `accountID` on `S` using `permissionCount =
   len(entry.perms)` or cached `grainPermissionCount` fallback (existing
   logic); encode as t/f with `permissionsString`; store as
   `attenuatedPermissions` (this is the attenuation cap at accept).
4. Mint a fresh token `tokenutil.Gen128Base64()`, seal with
   `srv.sessions.SealToken` (same pattern as `sandstorm-api.go:135-140`), and
   in one write transaction (first statement a write to avoid SQLite upgrade
   busy):
   - reuse an existing `(T, S, objectID)` row if `FindGrainObjectRef(T, S,
     objectID)` finds one: intersect its stored cap with the new live cap,
     update `attenuatedPermissions` only (and optionally label), keep token;
   - else `SaveSturdyRef` key `{OwnerType:"grain", Owner:types.AccountID(T),
     Token:[]byte(token)}` value `{Expires: time.Unix(math.MaxInt64,0),
     GrainID:S, ObjectID: objectID, Label: offer title default text,
     SealedToken: sealed, AttenuatedPermissions: encoded}`;
   - commit; on any error roll back, release the capability and return a
     sanitized error. Never log the token or object id.
5. Return empty viewId for target acceptance (the shell does not navigate).
The account keyring is not touched. Existing `attachView` stays for ordinary
accept; factor shared permission/object-id resolution into small helpers
rather than duplicating them.

### Target app-facing list/restore

Add to `capnp/grain.capnp`, append-only:
- inside `SandstormApi`, after `schedule @11`:
  `listAttachedCapabilities @12 () -> (attachments :List(AttachedCapability));`
- top-level struct after `ScheduledJob` (or after SandstormApi, preserving no
  renumbering):
  ```
  struct AttachedCapability {
    token @0 :Data;
    label @1 :Util.LocalizedText;
    sourceGrainId @2 :Text;
    permissions @3 :Identity.PermissionSet;
  }
  ```
Method behavior on `sandstormApiImpl` (per container; add `server *server`
field wired in `containerset.go:172` and test factories):
- Read `tx.GrainAttachedCapabilities(api.grainID)`. For each row unseal the
  token with `api.sessions.UnsealToken(row.SealedToken)` (if unseal fails,
  skip at debug with sanitized fields, do not log token/ciphertext), parse
  `attenuatedPermissions` with `parsePermissions` (empty/NULL -> size to source
  cached permission count or zero list), and return `token`, `label`,
  `sourceGrainId`, `permissions` (padded/truncated to the app permission
  count if known). If no server pointer, return a clear Failed error.
- `SandstormApi.Restore`: after `RestoreSturdyRef` with ownerType='grain',
  owner=api.grainID:
  - if `ref.GrainID == api.grainID` or `ref.GrainID == ""`: existing
    own-grain `MainView.restore(objectID)` path unchanged;
  - else (cross-grain attachment): verify `api.server` non-nil, source grain
    live/not trashed, target owner has live access to source (`GrainOwner` +
    `resolvePermissions`), obtain source grain's current `MainView` via the
    server's existing `currentGrainView`/container helper (starting the source
    container lazily as other grain activity does and ending standby activity
    with `beginGrainActivity`), call `MainView.Restore(objectID)` to get the
    offered view capability, release the temporary refs, then wrap it in an
    `attenuatedUiView` membrane with:
    - account = owner of target grain (`Tx.GrainOwner(api.grainID)`),
    - sourceGrain = `ref.GrainID`,
    - mask = parsed `ref.AttenuatedPermissions` (if empty, use live permissions
      resolved for the source permission count),
    - sessionCap = nil,
    - attachmentOwner = target grain (`api.grainID`) and attachmentHash =
      sha256 of token (the row's primary key), with `db`/`server`/`log` for
      per-call `GrainAttachmentByHash(api.grainID, hash)` checks,
    - registry = an `attenuatedCapRegistry` owned by the target grain's
      container/SandstormApi lifetime (or a process-level registry keyed per
      target grain; release on container shutdown / grain purge). Return the
      membrane client as `cap`. Cross-grain attachments are UiView-only per R1.
- `SandstormApi.Drop(token)` on a cross-grain attachment deletes the row
  through existing owner-scoped `DeleteGrainRefByToken` (already scoped by
  `owner=api.grainID`; no change needed but add a test that target drop only
  removes target row and not source's own saved row thanks to the new unique
  index).
- `UiView.Controller.listCapabilities` (owner UI) now naturally includes the
  target's attachments via the updated `GrainSavedCapabilities`; revocation by
  hash prefix uses existing `revokeCapability` and deletes the row, and every
  live membrane checks `GrainAttachmentByHash` on its next call.

### Attenuation membrane and claim

In `session-context.go` `ClaimRequest`:
- Copy `requiredPermissions` into `required` as today. After the existing live
  grant/session-cap validation loop, if `mask, active := permissionMask(required); active`:
  1. Read cached `GrainViewInfo` for `c.grainID` (helper returning `(n, known,
     err)`, same transaction style as `grainPermissionCount`); if `known &&
     len(required) > n`, return `exc.New(exc.Failed, "SessionContext.claimRequest",
     "the requested permission mask is broader than the app's permission list")`.
  2. Build the mask check/tied check: for a UiView entry (`entry.isUiView`),
     create `attenuatedUiView` using the snapshot client, `db`, `accountID =
     c.accountID`, `sourceGrain = c.grainID`, `mask = append([]bool(nil),
     required...)`, `sessionCap = c.permissionCap`, `attachmentOwner = ""`,
     `attachmentHash = nil`, `server = c.server`, `log`, `now = c.now`, and
     register in `c.caps` if non-nil. For a non-UiView entry, wrap in existing
     `tiedHook` with `required = mask` and `cap = intersectPermissions(c.permissionCap,
     mask)` (if sessionCap nil, use mask); log sanitized, do not register as a
     UiView.
  3. If `active == false`, use the existing `tiedHook` construction unchanged
     (so all-false/empty masks keep current behavior and no registry entry).
- Claim remains single-use: token consumed before work; every failure releases
  the capability; `p.AllocResults`/`SetCap` ownership rules as today.

`attenuatedUiView` server methods:
- `GetViewInfo`: check alive (see below); forward to inner `grain.UiView` and
  copy results; errors sanitized.
- `NewSession`/`NewRequestSession`/`NewOfferSession`: call `checkAndEffective()`
  first; on refusal return a Failed exception with a clear message (e.g.
  "this capability's access has been revoked" or "you no longer have access
  to this grain"), no ids/tokens/capability contents. On success, build a
  forwarded call to the inner view:
  - copy `userInfo` fields (`displayName`, `preferredHandle`, `pictureUrl`,
    `pronouns`, `identityId`), replacing `permissions` with the effective
    bool slice (pad/truncate to the incoming userInfo permission list length
    or max of effective lengths; every bit outside `live ∩ mask ∩
    sessionCap` is false);
  - `AddRef` and set `context`, copy `sessionType`, `sessionParams`, `tabId`;
  - for `newRequestSession` deep-copy the `requestInfo` descriptor list
    (use existing descriptor copy helpers); for `newOfferSession` `AddRef`
    the `offer` capability and deep-copy `descriptor`;
  - await the inner call, read the returned `UiSession` capability, copy it
    into the results, release temporary refs. Do not rewrite the returned
    session's methods; attenuation is applied to the permissions the view sees
    when creating the session.
- `checkAndEffective()` (no caching): begin read transaction; if
  `attachmentHash != nil`, verify
  `GrainAttachmentByHash(attachmentOwner, attachmentHash)` exists and not
  expired; if absent return revoked (and delete stale row if found expired).
  Resolve `resolvePermissions(tx, accountID, sourceGrain, n)` where `n = max(len(mask),
  len(sessionCap), cachedSourcePermissionCount if known, len(incoming userInfo
  permissions if a session call))`; `ErrNoAccess` => if `attachmentHash != nil`,
  delete the attachment row in a write transaction (lazy revocation), then
  return revoked; other errors return a sanitized failure. For `GetViewInfo`
  only require a successful live grant and row existence (no effective slice).
  Note: reading live grant on every session-creation call is deliberate (no
  TTL) so narrowing/widening and revocation are immediate; ordinary
  `tiedHook` keeps its 5s TTL.
- `Shutdown`: unregister from registry and release inner capability once
  (idempotent); `String()` returns `"attenuatedCapability"`.

Registry release semantics:
- `sessionCtxImpl.Close` calls `c.caps.revokeAll("close")` after removing
  opened keyring entries; `Shutdown` calls `c.caps.revokeAll("shutdown")`
  alongside `subs.close()`. `revokeAll` marks every entry revoked (so methods
  refuse even if an app holds a reference), releases the registry's inner
  client references, and clears the map; idempotent. Wrapper `Shutdown`
  removes its own entry; no lock held while calling inner Shutdown.
- `SandstormApi` restore registry entries for cross-grain attachments are
  released on container shutdown and on attachment revocation (next call or
  registry sweep); ensure no goroutine/poller leaks.

### Shell DTO, bridge and UI

- `shellGrainDTO` add `Owned bool json:"owned"` filled in
  `shellGrainDTOs` from `tx.GrainOwner(id) == accountID` (inside the existing
  read transaction; handle missing owner as false). Do not expose the owner
  account id. Update `jstest` shell snapshot fixtures/expectations if they
  assert exact JSON.
- `ExternalApi.acceptOfferInto @9` in `capnp/external.capnp`:
  `acceptOfferInto @9 (token :Text, action :Text, targetGrainId :Text) ->
  (viewId :Data);`. Implement `externalApiImpl.AcceptOfferInto` with the same
  login/error pattern as `AcceptOffer@4`, passing `targetGrainId`;
  `AcceptOffer @4` calls `resolveShellOffer(..., "")`. Shell bridge
  `shellAcceptOfferRequest` adds `TargetGrainID string json:"targetGrainId"`
  and `handleShellAcceptOffer` forwards it; error sanitization in
  `sanitizeShellLogPath`/existing error mapping unchanged (never log tokens or
  capability ids).
- JS shell (`internal/server/embed/shell/views/powerbox.js`):
  - In `buildOfferModal`, render a labelled `<select class="offer-dialog__target">`
    with an empty option `t("offer.target_none")` and one option per
    `st.grains` entry where `owned === true` and `id !== offer.grainId` and
    not trashed (st.grains is the live list; trashed is separate), text
    `grain.title || grain.id`. Show it next to add/save controls; capture its
    value when add/save clicked.
  - The add/save `AcceptOffer` dispatch carries `targetGrainId` only when a
    target is selected; open/dismiss never carry it. `acceptOffer(token,
    grainId, action, targetGrainId)` in `shell/powerbox.js` sends
    `{action, targetGrainId}` for add/save when non-empty and `{action}`
    otherwise; the response with empty `viewId` still dispatches
    `OfferResolved` (clears offer; no navigation).
  - Add `offer.target_none` (and any target-picker label/key) to the shell
    locale catalog (`internal/server/embed/shell/en.json` or the existing
    catalog) and run `go generate ./internal/browser/intl/...` if browser intl
    is touched; add any literal to `jstest/string-allowlist.txt` only if it
    cannot go through the catalog. Keep DOM stub tests' modal stack, focus
    trap and `aria-modal` contract intact; select must be focus-trappable or
    use the shared dialog markup.

### Docs (code commit)

Update `doc/powerbox.md` (remove "cross-grain offers refused"; document target
picker, grain-owned attachment, `listAttachedCapabilities`/restore and
attenuation mask), `doc/develop/api-compat.md` (cross-grain offers supported,
claim attenuation caps UiView `newSession` with caveats for non-UiView),
`doc/develop/shell-bridge.md` (accept body `targetGrainId`, `owned` DTO field,
`acceptOfferInto @9`), `doc/develop` capability notes for the append-only
`SandstormApi` extension, and `doc/migrate-from-sandstorm.md` parity row.

## Steps

1. Schema + migration 24: add `sturdyRefs.attenuatedPermissions`, rebuild
   owner-scoped unique index, update `SturdyRefValue`/`SavedCapability`, add
   attachment queries, and update owner/scoping in `FindGrainObjectRef`/
   `GrainSavedCapabilities`/grain purge cleanup.
2. Cross-grain acceptance: target validation, source saved-object check,
   `resolveShellOffer`/`AcceptOfferInto @9`, shell-bridge JSON field, grain-owned
   sturdyRef persistence with token sealing/intersection, and tests.
3. Target delivery: `SandstormApi.listAttachedCapabilities @12` +
   `AttachedCapability`, cross-grain `SandstormApi.Restore` via source
   `MainView.Restore`, attachment membrane and revocation/drop cleanup.
4. Claim attenuation: `permissionMask`/`intersectPermissions`,
   `attenuatedUiView`, over-broad validation, per-session
   `attenuatedCapRegistry`, wire `sessionCtxImpl` initialization/Close/Shutdown,
   update `ClaimRequest` and `requestEntry.isUiView`.
5. Shell UI: `owned` DTO field, target picker in offer modal, add/save transport
   and tests; i18n catalog/allowlist.
6. Docs + legacy import parity rows/fixture; run the Definition of done.

## Tests

Required tests (names are normative):

- `TestPowerboxOfferCrossGrainAcceptedIntoChosenGrain`: offer from S, accept
  with target T owned by the same account, `add` and `save`; verifies a
  grain-owned sturdyRef row `owner=T, grainId=S, objectId=view, label,
  attenuatedPermissions=live cap`, no `keyringEntries` row, empty viewId, offer
  consumed/released; also `AcceptOfferInto @9` and shell route body.
- `TestPowerboxCrossAccountOfferRejected`: target grain owned by another
  account (shared with the user) or wrong target/session binding is refused,
  leaves no sturdyRef/keyring row, and for wrong session leaves the offer
  registration intact; test cross-grain with shared offering grain owned by
  another account succeeds.
- `TestPowerboxCrossGrainPersistsAndRevokes`: attachment survives a fresh
  server/DB reopen (ownership `owner=T` intact), `listAttachedCapabilities`
  returns token/label/sourceGrainId/permissions, `SandstormApi.restore`
  restores through source grain's MainView, target controller revocation (hash
  prefix) removes the row and next `restore`/membrane call refuses; source
  grain deletion cascades; target purge deletes attachments; no token or object
  id in logs.
- `TestClaimAttenuationCapsPermissionsAndRechecks`: non-zero mask caps
  `attenuatedUiView.newSession` `UserInfo.permissions` to live ∩ mask ∩
  sessionCap; changing the live grant in the DB narrows on the next call and
  later widens only up to the mask; zero/all-false mask preserves exact current
  behavior and registers no attenuated cap; non-UiView request cap gates
  required bits.
- `TestClaimAttenuationRejectsOverBroadMask`: true bit outside live grant,
  outside API-token permissionCap, or mask length greater than cached
  `ViewInfo.permissions` returns a clear refusal and does not consume or leak
  the capability; unknown cached ViewInfo does not falsely reject a valid mask.
- `TestCrossGrainCancelExpireReleasesCapability`: dismissing/cancelling an offer
  with any target (and offer expiry sweep) releases the capability, leaves no
  keyring/sturdyRef row; `targetGrainId` with `open`/`dismiss` refused without
  consuming the offer; revoked/dropped attachment releases cap on next call;
  session `Close`/`Shutdown` revokes registered attenuated caps and releases
  inner refs.
- Additional tests: `TestCrossGrainAttachRejectsSameGrainAndNonUiView`,
  `TestCrossGrainTargetMustBeOwnedAndLive` (not trashed),
  `TestCrossGrainSturdyRefUniqueIndexIsOwnerScoped` (source save and target
  attachment coexist; `FindGrainObjectRef` owner-scoped),
  `TestSandstormApiListAttachedCapabilitiesReturnsNoForeignToken`,
  `TestMigration24PreservesExistingSturdyRefs` (existing rows keep NULL cap /
  old token; migration rerun idempotent), legacy import fixture asserting a
  Sandstorm snapshot creates no attachments and the M7-05a/doc rows match.
- JS tests: extend `jstest/powerbox.test.js`/view tests for the target select
  (owned-only options, excluded offering grain, add/save sends targetGrainId,
  open/dismiss does not), `owned` DTO in shell snapshot tests, and
  `jstest/string-allowlist.txt` if any literal is added.
- Protocol/security tests: `ClaimRequest` copy/ownership of mask/results;
  family of calls on membrane (getViewInfo/newSession/newRequest*/newOffer*)
  all refuse after revocation; no token/capability ids in error strings/logs;
  `go test ./internal/server/database` for query/migration changes.

## Legacy import parity

Schema changes require an explicit no-source-mapping entry: add a row to the
M7-05a parity table and matching `doc/migrate-from-sandstorm.md` table for
`sturdyRefs.attenuatedPermissions` / grain-owned cross-grain target attachments
(Sandstorm stores saved capabilities/roles/requirements in its own `apiTokens`
and `apiTokenRequirements` collections; there is no cross-grain target
attachment with an attenuation cap). Record that imported saved capabilities
remain non-importable (already documented), that the importer creates no
target attachment rows, and add/update a fixture assertion in the legacy import
tests covering a Sandstorm snapshot with saved tokens/roles: it must import
successfully and leave `attenuatedPermissions` NULL/no target rows. Keep
`TestMigrateDocMatchesParityTable` passing.

## Definition of done

`make build`; `./scripts/run-tests.sh -count=1 -timeout 30m`;
`./scripts/run-js-tests.sh` (shell changed); `go generate
./internal/browser/intl/...` (if catalog touched); `./scripts/doc-check.sh`.
No `design_choices.md` remains; no secrets/tokens in logs or errors.

## Pitfalls

- Do not attach the view to the offering grain when the user chose another;
  the target attachment row has `owner=T` and `grainId=S`, and no
  `keyringEntries` row is created for it.
- `sturdyrefs_grain_object` must include `owner`; without that, a target
  attachment collides with the source grain's own saved ref and the second
  insert fails (or worse, `FindGrainObjectRef` returns the wrong row). Every
  `ownerType='grain'` query/delete must be owner-scoped; check
  `GrainSavedCapabilities`, `DeleteGrainRefByHashPrefix`,
  `DeleteGrainRefByToken`, and `CountRefsToObject`/`DeleteRefsToObject`
  deliberately.
- An attenuation mask must be checked against the user's live grant at claim
  and again on every membrane call; caching only the mask is a privilege bug.
  Do not TTL-cache the live grant inside `attenuatedUiView`; others may keep
  their existing 5s tied cache, but attenuation is checked fresh.
- Empty and all-false masks mean *no attenuation* (current behavior); don't
  accidentally return a cap that denies all permissions for an empty mask.
- A cancelled/expired/failed cross-grain offer must not leave an orphan
  sturdyRef or keyring entry; create the DB row only after all validation and
  in one transaction; release the registry capability on every outcome.
- Tokens are bearer secrets: never log or return them outside the owning
  grain's `listAttachedCapabilities`; seal with `session.Store.SealToken` and
  store only `sha256` as the key. Never log raw capability ids, object ids, or
  descriptor bytes.
- `SandstormApi` is per container, not per user session; target restore/list
  must resolve the target grain's owner account for live grants and must not
  start a container without ending standby activity (`beginGrainActivity`).
- `ExternalApi.acceptOffer @4` stays unchanged; do not silently add a field to
  its existing parameter list. New method is `acceptOfferInto @9`; new
  SandstormApi method is `listAttachedCapabilities @12`; no existing ordinal
  moves.
- Shell literals fail `TestJSNoHardcodedStrings` unless routed through the
  catalog or allowlisted; the DOM stub's modal stack/focus trap/aria contract
  must remain intact. `contrast_test.go`/style rules apply if new classes use
  colors.
- Node >= 20 is required for JS tests; do not prepend the Sandstorm bundle's
  old Node 14. Go tests needing `spk` still want
  `~/Documents/projects/sandstorm_code/bundle/bin` on PATH.

## Implementation notes

All requirements R1-R5 are implemented. Ordinals/schema: `ExternalApi`
@0-@9 are taken (`acceptOfferInto @9` appended last), `SandstormApi` @0-@12
are taken (`listAttachedCapabilities @12` appended), and `AttachedCapability`
is a new top-level struct (`token @0`, `label @1`, `sourceGrainId @2`,
`permissions @3`). Generated `*.capnp.go` files remain gitignored and were
regenerated by `make build`. Migration 24 (`upgradeSturdyRefPermissions`) adds
`sturdyRefs.attenuatedPermissions`, drops and recreates `sturdyrefs_grain_object`
as `UNIQUE(owner, grainId, objectId)`, and is idempotent. The base schema
statement in `migrations.go` was also updated so a fresh database's schema
matches the migrated shape.

Files: `internal/server/database/{migrations.go, queries_keyring.go,
queries_grains.go}` (column, owner-scoped index/ref lookups,
`GrainAttachedCapabilities`, `GrainAttachmentByHash`,
`DeleteGrainAttachmentsByOwner`, `DeleteGrainAttachmentByHash`,
`UpdateGrainAttachmentAttenuation`, purge cleanup);
`internal/common/powerbox/capabilities.go` (`DescriptorIsUiView`);
`internal/server/main/{powerbox.go, powerbox_session.go,
shell_bridge_powerbox.go, shell_bridge_grains.go, session-context.go,
attenuation.go, sandstorm-api.go, viewcontroller.go, viewregistry.go,
containerset.go, server.go, inbound.go}`; the JS shell
(`internal/server/embed/shell/{powerbox.js, views/powerbox.js}`),
`internal/browser/intl/locales/en.json` (two new keys) plus `go generate
./internal/browser/intl/...`; and the legacy parity documents.

Deviations / clarifications:

1. **`claimRequest` mask validation order.** The over-broad mask checks use
   the existing live-grant/API-token validation loop first (its clear
   "you no longer hold a permission this request requires" / "the API token
   does not grant..." messages), then the cached `ViewInfo.permissions` length
   check ("the requested permission mask is broader than the app's permission
   list") before the membrane is built. A refused claim still consumes the
   single-use request token and releases the picked capability, as the step's
   claim-consistency rule requires.
2. **`FindGrainObjectRef` signature** gained the owning grain as its first
   parameter (`owner, grainID, objectID`); `grainID` is the source/offering
   grain and `owner` is the grain holding the row (equal for a grain's own
   save). `GrainSavedCapabilities` is now owner-scoped (returns both a grain's
   own saved refs and its cross-grain attachments). All existing callers and
   tests were updated; `SavedCapability` gained `AttenuatedPermissions`.
3. **Cross-grain attachment `Drop`/`revokeCapability`.** Deleting an attachment
   row uses the row's `grainId` (the source grain) for the last-reference
   count, the `MainView.drop` notification and the audit path, rather than the
   target grain that owns the control plane. `DeleteGrainRefByToken` and
   `DeleteGrainRefByHashPrefix` now return the row's stored `grainId` so this
   is possible. `PermanentlyDeleteGrain` explicitly calls
   `DeleteGrainAttachmentsByOwner` before the existing sturdyRefs delete.
4. **Target ownership vs. shared offering grain.** A target must be owned by
   the accepting account (not merely shared). The *offering* grain may be owned
   by another account when the caller has a live grant; the stored cap is the
   caller's live grant on the offering grain.
5. **Attenuation membrane scope.** `attenuatedUiView` forwards `getViewInfo`,
   `newSession`, `newRequestSession` and `newOfferSession`. For
   `newRequestSession` the request-info list is deep-copied by `SetRequestInfo`;
   for `newOfferSession` the offered capability and descriptor are forwarded.
   Non-UiView claims keep the existing `tiedHook` gate with the mask
   intersected into its cap. The membrane uses no TTL cache (the live grant and
   attachment row are re-read on every call).
6. **Attachment membrane lifetime.** `sandstormApiImpl` carries a per-container
   `attenuatedCapRegistry` so cross-grain restore membranes are 1:1 with that
   container; the session's `close` and `Shutdown` revoke the session-scoped
   membranes. An attachment row expired/deleted or a lost grant makes the next
   call refuse (and lazily deletes the stale attachment row on the grant-loss
   path).
7. **Shell bridge error mapping.** The accept route now maps
   `powerboxValidationError` through `shellPowerboxErrorStatus`, so target/action
   refusals are 400 with their user-facing message; unknown token remains 404
   and the offer remains unconsumed for wrong session/account.
8. **`shellGrainDTO.owned`** is filled inside the existing read transaction
   with `tx.GrainOwner(id) == accountID` (missing owner is false), and the
   created-grain DTO is `owned: true`. The offer modal shows the target select
   only when at least one owned live grain other than the offering grain
   exists, so the existing no-owned-grains dialog body is unchanged.

Tests added: `TestPowerboxOfferCrossGrainAcceptedIntoChosenGrain`,
`TestShellAcceptOfferIntoGrain`, `TestPowerboxCrossAccountOfferRejected`,
`TestPowerboxCrossGrainPersistsAndRevokes`,
`TestCrossGrainAttachRejectsSameGrainAndNonUiView`,
`TestCrossGrainTargetMustBeOwnedAndLive`,
`TestCrossGrainCancelExpireReleasesCapability`,
`TestCrossGrainDroppedAttachmentReleasesCapability`,
`TestSandstormApiListAttachedCapabilitiesReturnsNoForeignToken`,
`TestClaimAttenuationCapsPermissionsAndRechecks`,
`TestClaimAttenuationRejectsOverBroadMask`,
`TestShellGrainsSnapshotOwnedFlag` (Go), plus database tests
`TestSturdyRefUniqueIndexIsOwnerScoped`, `TestGrainAttachmentQueries`,
`TestMigration24PreservesExistingSturdyRefs`, legacy
`TestImportFixtureCreatesNoCrossGrainAttachments`, and JS shell tests in
`internal/server/embed/jstest/powerbox.test.js` (target picker, owned-only
options, add/save `targetGrainId`, open/dismiss no target, no-owned-grains
body unchanged). RED was not reconstructed by mutation for each test; the
behaviour was added with the tests (the full suite, JS suite and build pass).

Legacy import parity: `sturdyRefs.attenuatedPermissions` and cross-grain
attachments have no Sandstorm source mapping; a row was added to the M7-05a
parity table and `doc/migrate-from-sandstorm.md`, and
`TestImportFixtureCreatesNoCrossGrainAttachments` covers the fixture. No
`design_choices.md` remains.
