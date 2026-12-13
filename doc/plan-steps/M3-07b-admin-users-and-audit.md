# M3-07b - Admin users, audit log, and account lookup

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.7 (part b of three; parts a/c are `M3-07a`/`M3-07c`)
Depends on: M3-07a, M3-01, M3-02, M3-03, M1-02b (deleting a user's grains)
Blocks: M2-04 (account lookup), M3-08, M3-09
Size: 3 days

## Context

There is no `/admin`, and the `admin` role has no privileges in code beyond
passing `role.Encompasses(types.RoleUser)`. There is no audit log, and
`M2-04` needs an account lookup query for named grants.

## Goal

An admin can open `/admin`, list/search users, change roles, disable users, and
delete users (with a grain transfer/delete choice). Every mutation is audited,
and `UserSession.findAccounts` exposes the same lookup `M2-04` needs.

## Requirements

R1. `GET /admin` serves an admin-only page. Guard with a real check:
   `role.Encompasses(types.RoleAdmin)`, resolved from the session credential on
   every request (not from a cached client-side flag). Non-admins get 403.
   Use server-rendered HTML; it is admin-only and does not need the wasm bundle.
R2. `GET /admin/users` (paginated, searchable).
R3. `POST /admin/users/{id}/role` (`visitor|user|admin`);
   `POST /admin/users/{id}/disable` (adds `accounts.disabledAt`);
   `DELETE /admin/users/{id}`.
   Rules:
   - an admin cannot demote or delete themselves
   - deleting a user with grains requires confirmation and offers "delete
     grains" vs "transfer to me"
   - disabled users' sessions are revoked (`M3-01`)
R4. Audit log: table
   `auditLog(id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER, actorId TEXT, action TEXT, target TEXT, detail TEXT)`.
   Every mutating admin endpoint in this part and in `M3-07c` writes one row
   through a shared `writeAudit` helper. `M3-02`'s invite create/revoke
   currently log via `slog`; route those through `writeAudit` too.
   `GET /admin/audit?limit=100`.
R5. Account lookup for `M2-04`: `UserSession.findAccounts @4` backed by
   `database.FindAccounts` (prefix on handle/displayName, exact on email), with
   the privacy rules from `M2-04` R6.
R6. CSRF: every state-changing form carries a per-session token stored in
   `sessions` (or a double-submit cookie); `SameSite` alone is not enough.

## Design

Deletion order matters. Write it as one explicit transaction:

```text
if mode == transfer:
    UPDATE grains SET ownerId = actor WHERE ownerId = target
    reassign keyring/sturdyRef owner rows as needed
else:
    for each grain: purgeGrain(id)   // M1-02b: stops+waits, removes dir, deletes rows
UPDATE invites SET createdBy = NULL WHERE createdBy = target
DELETE credentials, sessions, keyringEntries.accountId]
DELETE accounts row
INSERT auditLog(actor, "user.delete", target, mode)
```

`invites.createdBy` is nullable (M3-02), so deleting a user must NULL it, not
delete the invites: an unused invite link created by the deleted admin must keep
working, and it stays revocable by the remaining admins.

The `grants` table does not exist until `M2-04`; if it exists, handle
`grantorId`/`granteeId` here too (guard with a migration-version check, or
write the delete after `M2-04`; see Pitfalls).

## Steps

1. `schema.go`: `auditLog`, `accounts.disabledAt`.
2. `queries.go`: user admin queries (list/search/role/disable/delete),
   `FindAccounts`, audit insert/list.
3. `internal/server/main/admin.go`: `/admin`, `/admin/users*`,
   `/admin/audit`, auth guard, CSRF.
4. `capnp/external.capnp`: `UserSession.findAccounts @4`.
5. Tests.
6. `make build`.

## Tests

- `TestAdminRoutesRequireAdmin` (visitor/user -> 403).
- `TestAdminCannotDemoteSelf`.
- `TestDisableUserRevokesSessions`.
- `TestDeleteUserWithGrainsRequiresChoice`.
- `TestDeleteUserTransfersGrains`.
- `TestAuditLogWrittenForEveryMutation` (table-driven over endpoints).
- `TestFindAccountsPrivacy` (duplicated from `M2-04`, keep one).
- `TestAdminCSRFRequired`.

## Legacy import parity

`accounts.disabledAt` is nullable; the importer leaves it NULL. Sandstorm's
"deleted" users (if any) should be imported as disabled - check the export. Add
a `M7-05` row for that mapping; it can be a negative mapping ("no deleted users
in the export").

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: as admin, change a user's role, disable them (their session stops
  working), delete a user with grains choosing transfer; see each action in
  `/admin/audit`. As a normal user, `/admin` is 403.

## Pitfalls

- Deleting a user must handle `grains.ownerId`, `keyringEntries.accountId`,
  `grants.grantorId/granteeId` (when present), `credentials`, `sessions`,
  `invites.createdBy` (NULL it: the column is nullable, and the invite links
  survive). Write the delete as an explicit ordered transaction; do
  not rely on cascades. Mark each of the account's session ids revoked in
  `server.sessionValidator` as well as deleting the rows (`M3-01`): a deleted
  row is rejected, but the validator may still hold a cached positive for up to
  30 s, and a dangling `sessions.accountId` would otherwise authenticate a
  cookie whose account no longer exists.
- `auditLog.detail` must not contain secrets or full request bodies. Log ids and
  field names only.
- The admin page is server-rendered; do not add a second auth check that trusts
  a cookie field other than the sealed `UserSession`.
- `M2-04` depends on this part; land `findAccounts` before named grants.
