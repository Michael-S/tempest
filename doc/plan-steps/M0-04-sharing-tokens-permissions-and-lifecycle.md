# M0-04 - Sharing tokens: permissions, duplicates, listing, revocation

Milestone: M0 - Correctness and security foundation
Plan item: M0.4
Depends on: M0-01, M0-02
Blocks: M2-01, M2-02, M2-03
Size: 2-3 days
Status: implemented (2026-12-11); see Implementation notes.

## Context

Three defects, all in the share path:

1. **Tokens get empty permissions.** `internal/browser/main/message.go:349-379`
   (`ShareGrain.Update`) calls `ctrl.MakeSharingToken` with a params builder that
   sets nothing (`// TODO: fill in permissions and note.`). Server side,
   `internal/server/main/viewcontroller.go:20-47` intersects the caller's
   permissions with the *requested* set, and then truncates to the requested
   length:

   ```go
   if len(perms) < wantPerms.Len() { perms = perms[:wantPerms.Len()] }
   ```

   With `wantPerms.Len() == 0` the result is an empty slice, so the token grants
   nothing. Combined with M0-02 this now matters: apps will report "no
   permissions" to the recipient.

2. **Sharing the same grain twice to the same account fails.**
   `Keyring.AttachGrain` (`queries.go:198-235`) inserts a row into
   `keyringEntries`, which has `UNIQUE (id, accountId)` (`schema.go:156`) and
   `id` is the grain id for root views. The FIXME at `queries.go:213-219`
   documents it. Opening a share link twice, or `attach` after `sync`, inserts a
   duplicate and errors.

3. **No listing or revocation.** `sturdyRefs` rows with
   `ownerType = 'external-api'` and a `sharingToken` object id are invisible:
   nothing queries them. `DeleteSturdyRef` has exactly one caller today
   (`server.go:239`, redeeming an email login token); nothing ever deletes a
   share token.

4. **The permission clamp can panic.** `viewcontroller.go:37-39` reads:

   ```go
   if len(perms) < wantPerms.Len() { perms = perms[:wantPerms.Len()] }
   ```

   The condition is inverted. When the caller holds fewer permissions than were
   requested, the reslice is out of range and the RPC panics; when the caller
   holds more, the following loop indexes `wantPerms` past its end. The correct
   operation is to resize to `min(len(perms), wantPerms.Len())`. This is
   reachable today with any app that declares more permissions than the caller
   was granted, and it becomes reachable in normal use once `M2-01` sends real
   permission sets.

Also: `sturdyRefs` has no creation timestamp, so a share list cannot show "created".

## Goal

A share link carries the permissions the sharer chose (bounded by what the
sharer holds), attaching the same grain to the same account twice succeeds and
takes the union, and the owner can list and revoke outstanding links.

## Requirements

R0. Fix the clamp in `viewcontroller.go` (`min`, not a one-sided reslice) and
   add the regression test from defect 4 before anything else.
R1. `Keyring.AttachGrain` is an upsert: on conflict of `(id, accountId)`, set
   `appPermissions` to the element-wise OR of the existing and new values.
   SQLite syntax: `INSERT INTO ... ON CONFLICT(id, accountId) DO UPDATE SET
   appPermissions = ?` with the union computed in Go after reading the existing
   row inside the same transaction.
R2. `sturdyRefs` gains a nullable `createdAt INTEGER` column. Add it to the
   `CREATE TABLE` statement **and** apply an idempotent
   `ALTER TABLE sturdyRefs ADD COLUMN createdAt INTEGER` guarded by a
   `PRAGMA table_info(sturdyRefs)` check, because existing databases were
   created with the old statement. `SaveSturdyRef` writes `time.Now().Unix()`.
R3. New `database` method
   `SharingTokensForGrain(grainID types.GrainID) ([]SharingTokenInfo, error)`
   returning `{Token string, Note string, Permissions []bool, CreatedAt time.Time}`.
   Implementation: select `sha256, objectId, createdAt` from `sturdyRefs` where
   `ownerType='external-api' AND expires > now`, decode each `objectId` as
   `system.SystemObjectId`, keep `sharingToken` entries whose `grainId` matches,
   and read `note`/`permissions`.
   **Problem:** the token itself is not stored (only its sha256, by design -
   see `schema.go:86-92`). The listing therefore cannot return the token
   string. Return `sha256` as the handle instead and call it `ID`, plus a
   `Revoke(token)` that takes the sha256. The UI shows note/permissions/date
   and a revoke button; it cannot re-display the URL. Document that in the UI
   text ("link was shown once at creation").
R4. New `database` method `RevokeSharingToken(id []byte) error` deleting by
   `sha256` and `ownerType='external-api'`. Idempotent.
R5. New `external.UiView_Controller` methods (append only, ordinals `@1`, `@2`):
   `listSharingTokens @1 () -> (tokens :List(SharingTokenInfo));`
   `revokeSharingToken @2 (id :Data);`
   with `struct SharingTokenInfo { id @0 :Data; note @1 :Text; permissions @2
   :Identity.PermissionSet; created @3 :UInt64; }` (Unix seconds).
R6. `MakeSharingToken` refuses (typed error) when the requested set is empty and
   the caller holds at least one permission: an empty request almost always
   means a UI bug, and silently creating a useless link is what caused this bug.
   Exception: if the caller genuinely holds zero permissions on the grain,
   return the empty-permission token.
R7. Expiry policy: default is no expiry (`time.Unix(math.MaxInt64,0)`, as today).
   `MakeSharingToken` gains an optional `expiresInSeconds :UInt32` (append to
   the params struct, ordinal `@1`); 0 means never. The UI exposes it in
   `M2-01`.
R8. `AllUiViews` must not emit duplicate rows per grain once multiple entries
   exist. It already joins keyring entries; with R1 the upsert keeps one row per
   `(id, accountId)`, so duplicates cannot arise for a single account. Add a
   regression test anyway (two accounts sharing to the same viewer is `M2-04`).

## Design

Upsert in `AttachGrain`:

```go
func (kr Keyring) AttachGrain(grainID types.GrainID, perms []bool) error {
    // 1. read existing entry (if any) inside tx
    var existing string
    err := kr.tx.sqlTx.QueryRow(
        `SELECT appPermissions FROM keyringEntries WHERE id = ? AND accountId = ?`,
        grainID, kr.id).Scan(&existing)
    if err != nil && err != sql.ErrNoRows { return err }
    merged := perms
    if err == nil {
        old, perr := parsePermissions(existing)
        if perr != nil { return perr }
        merged = union(old, perms)
    }
    // 2. mint the sturdyRef only if there is no row yet (one ref per grant row)
    ...
    // 3. upsert the entry
}
```

Important: the sturdyRef row is what makes the grant live. If you mint a new
ref on every attach you leak refs; if you skip minting when a row exists you
must reuse the existing `sha256`. Read the existing row's `sha256` in step 1 and
reuse it.

Schema migration helper (`M5-03` later kept it as the column guard):

```go
func addColumnIfMissing(tx *sql.Tx, table, column, decl string) error {
    rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
    // scan names; if column absent, ALTER TABLE ... ADD COLUMN
}
```

Call it right after the `CREATE TABLE IF NOT EXISTS sturdyRefs` statement in
`InitDB`. Keep it unexported and generic; `M5-03` kept it as the guard each
column migration wraps (`migrations.go:698`) rather than deleting it.

## Steps

1. `internal/server/database/schema.go`: add `createdAt INTEGER` to the
   `sturdyRefs` DDL and the idempotent ALTER.
2. `internal/server/database/queries.go`: `SaveSturdyRef` writes `createdAt`;
   rewrite `AttachGrain` as an upsert; add `SharingTokenInfo`,
   `SharingTokensForGrain`, `RevokeSharingToken`.
3. `capnp/external.capnp`: append `listSharingTokens`/`revokeSharingToken` to
   `UiView.Controller` and the `SharingTokenInfo` struct. Append
   `expiresInSeconds` to `makeSharingToken`'s params.
4. `internal/server/main/viewcontroller.go`: implement both new methods;
   R6/R7 validation in `MakeSharingToken`.
5. `internal/browser/main/message.go`: request the caller's full permission set
   as the default (a real picker is `M2-01`); add `ListSharingTokens` and
   `RevokeSharingToken` messages and model fields.
6. `make build`; commit generated files.

## Tests

`internal/server/database/query_test.go`:

- `TestAttachGrainUpsertUnion`: attach twice with `[true,false]`, `[false,true]`
  -> one row, `[true,true]`; `AccountGrainPermissions` returns `[true,true]`.
- `TestAttachGrainReusesSturdyRef`: after two attaches, `SELECT count(*) FROM
  sturdyRefs` for that grain/owner is 1.
- `TestSharingTokensForGrain`: create two tokens with different notes and
  permissions; list returns both with correct note/permissions/created; a token
  for another grain is excluded.
- `TestRevokeSharingToken`: revoke, then `RestoreSturdyRef` fails; revoking
  again is a no-op.

`internal/server/main/viewcontroller_test.go`:

- `TestMakeSharingTokenRejectsEmptyRequest` (caller holds perms)
- `TestMakeSharingTokenClampsToCaller`: caller `[true,false]`, request
  `[true,true]` -> token `[true,false]`.

## Legacy import parity

`sturdyRefs.createdAt` is nullable and the importer does not create sturdyRefs
for sharing (Sandstorm sharing import is `M7-05`). No importer change is
required in this step; record that in `M7-05`'s parity table. The `keyringEntries`
upsert changes no columns, so `importGrains`/`AddGrain` keep working unchanged -
but add an import test that a grain whose owner keyring entry exists is not
duplicated when the same grain is attached again.

## Definition of done

- `./scripts/run-tests.sh` passes.
- `make build` passes (not `go build ./...`; see `00-index.md` Ground rules).
- Manual: create a grain, generate a link twice, redeem it twice as the same
  user; the second redemption must not error, and the grain list must contain
  exactly one entry.
- A fresh DB and a DB created before this change both start (proves the ALTER
  path).

## Pitfalls

- `keyringEntries.sha256` is `UNIQUE NOT NULL REFERENCES sturdyRefs(sha256)`;
  deleting a sturdyRef with `ON DELETE CASCADE` from `grains` will cascade, but
  `keyringEntries` has no `ON DELETE` clause - delete the entry first when
  revoking a *grant*, and remember token revocation only removes the
  `external-api` ref, not the recipient's keyring entry.
- `fmtPermissions(nil)` is `""`; a union with an empty old value must not grow
  the slice.
- `ON CONFLICT ... DO UPDATE` requires the exact unique index to exist; with
  `UNIQUE(id, accountId)` it does. Do not drop that constraint - the upsert
  depends on it, and `M2-04` adds a *separate* grants table rather than
  loosening this one.
- `RestoreSturdyRef` filters `expires > now`; listing must use the same filter
  or it will show dead links.

## Implementation notes

Status: implemented on 2026-12-11.

- `database/schema.go:136` adds the nullable `createdAt` column;
  `addColumnIfMissing` (`schema.go:182`) runs right after the `sturdyRefs`
  DDL, so databases created before this change are migrated in place. `M5-03`
  kept it as the `PRAGMA table_info` guard inside migration 2-15
  (`migrations.go:698`), so its behaviour is unchanged.
- `Keyring.AttachGrain` (`queries.go:199`) is now an upsert: it reads the
  existing `sha256` and `appPermissions`, unions in Go (`unionPermissions`,
  `queries.go:591`), reuses the ref, and writes the row with
  `ON CONFLICT(id, accountId) DO UPDATE`. A second attach mints no new ref.
- `SaveSturdyRef` (`queries.go:684`) writes `createdAt = now`.
- `SharingTokenInfo`, `SharingTokensForGrain` (`queries.go:379`; newest first,
  expired entries filtered, malformed/non-sharing `objectId`s skipped) and
  `RevokeSharingToken` (`queries.go:457`) are implemented as specified;
  `SharingTokenInfo.ID` is the sha256 (R3).
- `GrainViewInfo` (`queries.go:644`) reads `grains.cachedViewInfo`. It is the
  source of the app's permission count used to size the caller's set.
- `capnp/external.capnp`: `makeSharingToken` gained `expiresInSeconds @1`;
  `listSharingTokens @1`, `revokeSharingToken @2` and the `SharingTokenInfo`
  struct are appended (new ordinals only).
- `internal/server/main/viewcontroller.go`: the permission logic is factored
  into `makeSharingToken` (`:54`) so it can be tested with a `database.Tx`. It
  resolves the caller with `lookupPermissions` (owner = all permissions),
  sizes that set to `max(len(want), len(held), cached ViewInfo permissions)`,
  rejects an empty request when the caller holds any permission
  (`ErrEmptySharingTokenPermissions`), and clamps element-wise with `min`.
- Authorization (an addition, the spec did not say): listing and revoking are
  restricted to the grain owner (`ErrNotGrainOwner`, `:36`). There is no
  "share" permission bit yet, so anyone else managing links would be
  surprising. Revisit with `M2-04`.
- Server now populates `external.UiView.viewInfo` in both `Sync` and `Restore`
  from `cachedViewInfo` (`setUiViewViewInfo`, `external-api.go:202`). `M2-01`
  R1 had planned this; the shell needs the permission count, so it moved here.
- Shell: `Grain.PermissionCount` (`model.go:79`) comes from
  `viewInfo.permissions` (`grainpusher.go:52`). `ShareGrain` asks for that many
  permissions, all true; the server clamps. The list/revoke messages and
  `OpenGrain.SharingTokens` model field are declared at `message.go:63-87` and
  implemented at `message.go:413-497` for `M2-02` (no UI at the time; `M2-02`
  added the grouped `#/sharing` page - see its Implementation notes).
- Tests added:
  - database: `TestAttachGrainUpsertUnion`, `TestAttachGrainReusesSturdyRef`,
    `TestAllUiViewsNoDuplicates`, `TestSharingTokensForGrain`,
    `TestRevokeSharingToken`, `TestGrainViewInfoRoundTrip`,
    `TestInitMigratesSturdyRefsCreatedAt`.
  - server/main: `TestMakeSharingTokenRejectsEmptyRequest`,
    `...ForOwner`, `TestMakeSharingTokenEmptyRequestAllowedWhenCallerHoldsNothing`,
    `TestMakeSharingTokenClampsToCaller`, `TestMakeSharingTokenOwnerGetsAll`,
    `TestMakeSharingTokenExpiry`, `TestRequireGrainOwner`.
  - legacy: `TestImportGrainAttachIsIdempotent` (second attach does not
    duplicate the imported owner's keyring entry).

### Deviations and follow-ups

- **Empty grants are invisible.** `AttachGrain(nil)` stores `""` in
  `appPermissions`, and `AccountGrainPermissions` reports `ErrNoGrant` for an
  empty permission string. This predates the step, but `M2-03` must pass the
  token's permission slice (even all-false) and never `nil`, or a redeemed
  zero-permission link looks like no grant at all. (Done in `M2-03`:
  `external-api.go` builds a `[]bool` of `permissions.len`.)
- **Never-expiry is `time.Unix(math.MaxInt64, 0)` in the DB, but that `Time`
  compares as the past in Go** (it overflows the internal seconds-since-year-1
  representation). Compare `.Unix()` values only; SQL integer comparisons are
  correct. The unit test asserts on `Unix()` for this reason.
- `makeSharingToken` can only distinguish "the app declares no permissions"
  from "the grain was never opened" when `cachedViewInfo` exists. For an owner
  who has never opened the grain, an empty request is allowed and mints an
  empty token. `M2-01` R2 closed that for grains created from then on
  (`cacheGrainViewInfo` in `Create`, `external-api.go:233`) and added
  `UiView.viewInfoKnown` so the shell can tell the two states apart; imported
  and older grains still report "unknown" until their first open.
- Manual DoD (create a link twice, redeem twice as the same user) was not run
  in this environment: it needs a privileged `make dev` with containers. The
  same path is covered by `TestAttachGrainUpsertUnion` and
  `TestAllUiViewsNoDuplicates`.
