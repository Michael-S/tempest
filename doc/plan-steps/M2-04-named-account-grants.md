# M2-04 - Share with named accounts

Milestone: M2 - Sharing and collaboration
Plan item: M2.4
Depends on: M3-07b (account lookup), M2-03, M0-02
Blocks: M3-08
Size: 3-4 days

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

**Required in this commit.** Sandstorm exports sharing in the `grains`
collection (`users` / `sharingTokens` sub-structures) and in
`roles`/`permissions` documents depending on version. `importGrains`
(`legacy/import.go:292-316`) currently ignores all of it.

Implement: for each grain document, read the `users` array (each entry has
`userId`/`identityId`, `permissions` or `role`), map each to a `grants` row with
`grantorId` = the grain owner and `appPermissions` = the encoded set; map
sharing tokens to `sturdyRefs` + `keyringEntries` only if you can recover the
token (you cannot - Sandstorm stores only hashes too), so import the *grants*
and skip the links, recording that in `M7-05`.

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
