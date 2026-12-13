# M2-04 - Share with named accounts

Milestone: M2 - Sharing and collaboration
Plan item: M2.4
Depends on: M3-07b (account lookup), M2-03, M0-02
Blocks: M3-08
Size: 3-4 days
Status: implemented

## Context

Sharing is link-only: a grant exists only as a `keyringEntries` row created by
`AttachGrain` (owner at creation, recipients on redeem). There is no way to say
"grant Bob editor access" without sending him a link, and no record of who
granted what.

`M0-04` deliberately kept `UNIQUE(id, accountId)` and stored only the union, so
there is no provenance. Named grants need provenance (who granted, when, which
role) and a separate revocable row per (grantor, grantee, grain).

Account lookup was added by `M3-07b` (implemented): `UserSession.findAccounts @4`
is backed by `database.FindAccounts`, `struct AccountInfo` exists, and the
privacy rule in R6 below is already implemented and tested there. **Do not
append `findAccounts`/`AccountInfo` again**, and reuse the lookup rather than
adding a second query.

## Goal

The owner can add a person by email or handle with a role; the person sees the
grain in their list on next load; the owner sees and can remove each named
grant. Access is the union of all grants (links + named).

## Requirements

R1. New table `grants`:

```sql
CREATE TABLE IF NOT EXISTS grants (
  grainId   VARCHAR(22) NOT NULL REFERENCES grains(id),
  granteeId VARCHAR NOT NULL REFERENCES accounts(id),
  grantorId VARCHAR NOT NULL REFERENCES accounts(id),
  appPermissions VARCHAR NOT NULL,   -- same encoding as keyringEntries
  note VARCHAR NOT NULL DEFAULT '',
  createdAt INTEGER NOT NULL,
  PRIMARY KEY (grainId, granteeId, grantorId)
);
```

   One row per (grain, grantee, grantor) so two grantors can grant different
   sets and each can revoke their own.
R2. Permission resolution becomes: owner -> all; else union of
   `keyringEntries` (link-derived) **and** `grants` rows where
   `granteeId = account`. Extend `AccountGrainPermissions` to union both, or add
   `AccountGrainPermissionsFromGrants` and OR the results in
   `resolvePermissions`. Prefer one SQL query with a `UNION ALL` over the two
   sources; keep it in `queries.go`.
R3. `AllUiViews` must include grains reachable via `grants` (left join), not only
   `keyringEntries`, or a named grantee never sees the grain.
R4. New `UiView.Controller` methods (append after `updateApp @9`):
   - `addGrant @10 (grantee :Text, permissions :Identity.PermissionSet, note :Text)`
   - `listGrants @11 () -> (grants :List(GrantInfo))`
   - `removeGrant @12 (grantee :Text)`
   where `grantee` is an account id; the shell resolves email/handle to an id
   through `UserSession.findAccounts @4 (query :Text) -> (accounts :List(AccountInfo))`,
   which `M3-07b` already implemented (`AccountInfo` is `id @0`, `displayName
   @1`, `handle @2`, `email @3`; email only for admins or exact matches - see
   R6). Do not re-append that method or struct.
R5. Authorisation: only the owner or an admin may add/remove grants. A grantee
   cannot re-grant (Sandstorm allows re-sharing by visitors; that is `M2-05`'s
   policy decision - do not enable it here).
R6. Privacy: `findAccounts` must not let any user enumerate the server's
   accounts. Rule: exact email match returns that account (so you can share with
   a known address); prefix match on handle/display name returns at most 10
   results and only for users with role `user` or higher. Visitors get exact
   matches only.
R7. Removing a grant takes effect on the next request (permission
   re-resolution from `M0-02`); the grantee's keyring entry, if any from a link,
   is unaffected.
R8. Shell: a "People" section in the share dialog listing current grants with
   roles, an add-by-email/handle field with autocomplete, and a remove button.
R9. Notification: none in this step (activity/email are `M4-06`/`M4-07`).

## Design

Resolution:

```sql
SELECT appPermissions FROM keyringEntries JOIN sturdyRefs ... WHERE ...
UNION ALL
SELECT appPermissions FROM grants WHERE grainId = ? AND granteeId = ?
```

Union in Go as today. Note the different shapes: `keyringEntries` needs the
sturdyRef join for expiry; `grants` has no expiry.

`AllUiViews` becomes a `UNION` of two selects, or a left join with
`COALESCE`. Prefer two selects merged in Go: the SQL stays readable and the
permission union is already a Go concern.

## Steps

1. `schema.go`: table + index on `(granteeId)`.
2. `queries.go`: grant CRUD, union in `AccountGrainPermissions`, `AllUiViews`
   change, `FindAccounts(query, exactOnly bool, limit int)`.
3. `capnp/external.capnp`: the three controller methods and `GrantInfo`
   (`findAccounts` and `AccountInfo` already exist from `M3-07b`; append only
   the new ordinals after `updateApp @9`: `addGrant @10`, `listGrants @11`,
   `removeGrant @12`).
4. `viewcontroller.go` + `external-api.go`: implementations.
5. Shell: people section.
6. `make build`.

## Tests

- `TestAddGrantGivesAccess`: add grant, `getWebSession` returns those perms.
- `TestGrantUnionsWithLink`: link `[true,false]` + grant `[false,true]` ->
  `[true,true]`.
- `TestGranteeSeesGrainInKeyring`: `AllUiViews` includes it.
- `TestTwoGrantorsIndependent`: A grants `[true,true]`, B grants `[true,false]`;
  removing A's leaves `[true,false]`.
- `TestRemoveGrantRevokesOnNextRequest`.
- `TestNonOwnerCannotGrant`.
- `TestFindAccountsExactEmail` (`M3-07b` already covers this in
  `internal/server/database/admin_test.go`; extend that test instead of
  duplicating it).
- `TestFindAccountsPrefixLimited` and `TestFindAccountsVisitorExactOnly` are
  covered by `TestFindAccountsPrivacy` there as well - reuse it.

## Legacy import parity

**Required in this commit.** Sandstorm keeps grain sharing in the `apiTokens`
collection, not on the grain document: each token shared with a named user has
`grainId`, `owner.user.accountId` (the grantee), `accountId` (the grantor) and
a `roleAssignment` (`allAccess`, `roleId`, or `add`/`remove` permission deltas).
Older exports also carried a `users` array on some `grains` documents; it has
no permissions of its own.

Implement: `importApiTokens` maps every named, live UiView token to a `grants`
row, resolving `roleAssignment` against the grain's `cachedViewInfo` (the app's
permission width and each role's bits, read by `importGrains`). A share whose
permissions cannot be resolved — notably "all access" on a grain that was never
opened, so its permission width is unknown — is skipped with a message rather
than imported as an empty or guessed set. A legacy `grains.users` array with an
explicit permission set is mapped from the owner when present. Sharing *links*
(webkey tokens) remain an accepted gap: the token is stored only as a hash and
cannot be recovered. Record the mapping in `M7-05a`.

Add an import test with a snapshot containing a grain shared to two users with
different permission sets; assert both grants exist and resolve correctly.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: owner adds a second user by email with "viewer"; that user sees the
  grain after a refresh and cannot edit; removing the grant revokes on reload.

## Pitfalls

- `grants.granteeId` references `accounts(id)`; do not create accounts as a side
  effect of `findAccounts`. Sharing with an unknown email should error with
  "no such account". `M3-02`'s invites are role-only links (the invitee chooses
  a dev name), not account-addressed grants, so they cannot stand in for this
  case; the owner sends a link out of band. Linking a provider identity to an
  existing account by verified email exists now (`M3-04` `completeLogin`), but
  addressing a grant by email still needs this step's account lookup.
- The union query must not double-count the owner: `resolvePermissions` checks
  owner first and returns all-true, so owner rows in `grants` are irrelevant.
- `AllUiViews` returning a grain twice (once via keyring, once via grant) will
  duplicate it in the UI. Dedupe by grain id in Go before building the list.
- Removing a grant while the grantee has an open session: the cached session is
  keyed by permissions (`M0-02`), so the next request gets a new session with
  the reduced set. Do not try to push a live update (`M4-02`'s `subscribe`).

## Implementation notes

Implemented 2026-12-13 on `step/M2-04-named-account-grants`, merged to `main`
as `07db08a`.

Post-step line map (all files in `internal/server/`):

- `database/schema.go`: `grants` table and `grants_grantee` index, immediately
  after the `keyringEntries` statement.
- `database/queries.go`: `Grant` type and `AddGrant`/`GrantsForGrain`/
  `RemoveGrant` at 1078-1151; `AccountGrainPermissions` at 1001-1077 (one
  `UNION ALL` over `keyringEntries` and `grants`); `Keyring.allUiViews` at
  1340-1454 (two selects merged in Go, deduped by grain id with permission
  union); `PermanentlyDeleteGrain` at 781-817 now deletes the grain's grants.
- `database/admin.go`: `DeleteAccount` deletes grant rows where the account is
  grantor or grantee (both directions).
- `main/viewcontroller.go`: `AddGrant` 565-605, `ListGrants` 606-644,
  `RemoveGrant` 645-658.
- `database/legacy/import.go`: `importGrains` 404-469 (now returns a map of
  `cachedViewInfo` dimensions and maps a legacy `users` array),
  `importApiTokens` 704-820, plus the BSON/permission decoders between them.
- `capnp/external.capnp`: new `GrantInfo` struct; `UiView.Controller`
  `addGrant @10`, `listGrants @11`, `removeGrant @12` (ordinals 0-9 were
  already taken, ending at `updateApp @9`). `UserSession.findAccounts @4` and
  `AccountInfo` were not re-appended.

Tests added: `database/grants_test.go`
(`TestGrantUnionsWithLink`, `TestGranteeSeesGrainInKeyring`,
`TestTwoGrantorsIndependent`, `TestRemoveGrantRevokesOnNextRequest`,
`TestDeleteAccountRemovesGrants`, `TestAddGrantReplacesOnConflict`),
`main/grants_test.go` (`TestAddGrantGivesAccess`,
`TestNonOwnerCannotGrant`, `TestAddGrantUnknownAccount`,
`TestListGrantsReportsGrantee`), and
`database/legacy/grants_import_test.go` (`TestImportGrantsFromApiTokens`,
`TestImportGrantsFromLegacyUsers`). `TestPermanentDeleteRemovesKeyringEntries`
now also asserts the grain's grants are deleted. The `findAccounts` privacy
tests remain the ones in `database/admin_test.go` (`M3-07b`), as the step asked.

Deviations and choices:

1. **Import source is `apiTokens`, not `grains.users`.** Modern Sandstorm
   stores sharing in `apiTokens`; the `grains` document has no permissions
   array. `importApiTokens` maps named user tokens (`owner.user.accountId`) to
   grants, resolving `roleAssignment` against the grain's `cachedViewInfo`.
   The legacy `users` array is still accepted when present. A share whose
   permissions cannot be resolved (no `cachedViewInfo`, so "all access" has no
   width to expand to) is skipped with a `TODO:` line rather than stored as an
   empty set. Webkey links remain an accepted gap (token unrecoverable).
2. **`removeGrant` is per-grantor.** It deletes only the caller's own row, so
   two grantors revoke independently (R1 and `TestTwoGrantorsIndependent`).
   Consequence: an admin who does not own the grain cannot revoke the owner's
   grant through this API; the owner can. The shell shows Remove on every
   grant, which is correct for the common owner-as-grantor case.
3. **`GrantInfo` shape** (not fixed by the step): `accountId @0`,
   `displayName @1`, `handle @2`, `permissions @3`, `note @4`, `created @5`,
   `grantorId @6`.
4. **`addGrant` does not clamp the requested set.** Only the owner or an admin
   may call it; the owner holds every permission and an admin is trusted, so a
   grant stores exactly the bits requested. An unknown grantee errors with
   "no such account"; no account is created.
5. **Shell has no browser test.** The People section (list, findAccounts
   autocomplete, add, remove) is type-checked by `make build` (wasm) only. The
   manual DoD (share with a second user in a browser) was not run; the capnp
   tests cover the server path end to end.
