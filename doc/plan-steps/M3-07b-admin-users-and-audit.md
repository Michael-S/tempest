# M3-07b - Admin users, audit log, and account lookup

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.7 (part b of three; parts a/c are `M3-07a`/`M3-07c`)
Depends on: M3-07a, M3-01, M3-02, M3-03, M1-02b (deleting a user's grains)
Blocks: M2-04 (account lookup), M3-08, M3-09
Size: 3 days
Status: implemented (2026-12-13, commit `3012654`)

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

## Implementation notes

Implemented as specified. Post-step line map (symbols this step added or
moved; the Context section above is unchanged and still describes the tree
before the step):

- `internal/server/database/schema.go`: `accounts` CREATE now ends with
  `disabledAt` (line 105-119) plus `addColumnIfMissing` for pre-existing
  databases; `sessions.csrfToken` (line 300) likewise; `auditLog` table and
  `auditLog_at` index (lines 316-335).
- `internal/server/database/queries.go`: `Session.CSRFToken` (1891-1903),
  `CreateSession` includes it (1942), new `SetSessionCSRFToken` (1960);
  `sessionColumns`/`scanSession` changed shape.
- `internal/server/database/admin.go` (new): `AccountSummary` and the lookup
  helpers. `accountSummaries` 36-81, `ListAccounts` 104-130, `AccountByID`
  131-152, `FindAccounts` 153-186, `SetAccountRole` 187-205,
  `SetAccountDisabled` 206-226, `AccountDisabled` 227-238, `GrainsOwnedBy`
  239-259, `TransferGrains` 260-273, `AccountSessionIDs` 274-299,
  `DeleteAccount` 300-351, `AuditEntry`/`WriteAudit` 352-361, `ListAudit`
  362-396.
- `internal/server/main/admin.go` (new): `writeAudit` 30-59, route handlers
  84-628, four templates 632-781.
- `internal/server/main/sessions.go`: `startSession` now refuses a disabled
  account and mints a CSRF token (112-156); `csrfToken` 370-396; `checkCSRF`
  397-416.
- `internal/server/main/invites.go`: `requireAdmin` unchanged at 57; the
  invite create/revoke handlers gained CSRF checks and `writeAudit` rows
  (421, 570), and both templates carry the hidden token.
- `capnp/external.capnp`: `findAccounts @4` (line 143) and `struct
  AccountInfo` (`id@0`, `displayName@1`, `handle@2`, `email@3`);
  implementation in `internal/server/main/external-api.go:584`.
- `internal/server/main/server.go`: `/admin`, `/admin/users`,
  `/admin/users/{id}/role|disable|enable|delete`, `DELETE /admin/users/{id}`,
  `/admin/audit` routes (after the invite routes).

Tests added: `TestAdminRoutesRequireAdmin`, `TestAdminCannotDemoteSelf`,
`TestDisableUserRevokesSessions`, `TestEnableUserAllowsLogin`,
`TestDeleteUserWithGrainsRequiresChoice`, `TestDeleteUserTransfersGrains`,
`TestDeleteUserDeletesGrains`, `TestAdminRoleChangeIsAudited`,
`TestAuditLogWrittenForEveryMutation`, `TestAdminCSRFRequired`,
`TestFindAccountsEmailPrivacy`, `TestFindAccountsNeverCreatesAccounts`
(`internal/server/main/admin_test.go`); `TestFindAccountsPrivacy`,
`TestFindAccountsExactEmail`, `TestListAccountsSearchAndPaging`
(`internal/server/database/admin_test.go`); `TestImportLeavesAccountsEnabled`
(`legacy/import_test.go`). `TestFindAccountsPrivacy` lives in the database
package because that is where the privacy rule (prefix limit, exact-only for
visitors) is testable without capnp plumbing; M2-04 should drive the same
helper rather than add a second copy. RED was proven by disabling
`checkCSRF` (TestAdminCSRFRequired fails) and by disabling the session revoke
plus validator marking (TestDisableUserRevokesSessions returns 200).

Deviations and choices:

1. **CSRF token storage.** R6 allows "sessions or a double-submit cookie"; the
   token is a `sessions.csrfToken` column. A double-submit cookie is weak here
   because grain apps are served from `ui-*.root` subdomains and can set a
   root-domain cookie. Sessions minted before the column existed get a token
   lazily on their first admin page load, so an upgrade needs no re-login.
   Scope: admin HTML forms (including the invite forms). `/logout` and the
   JSON `/account/*` routes are unchanged; they are not form posts with
   attacker-controllable fields.
2. **Delete routes.** R3 says `DELETE /admin/users/{id}`; an HTML form cannot
   send DELETE, so both `DELETE /admin/users/{id}` and
   `POST /admin/users/{id}/delete` are registered and share one handler. `mode`
   is `transfer` or `delete`; a bare delete of a user with grains answers 409
   with the confirmation page (the same page `GET /admin/users/{id}/delete`
   serves) and deletes nothing.
3. **Disable/enable** are two endpoints (`POST .../disable`,
   `POST .../enable`) rather than one toggle. Disabling revokes every session
   row and marks the ids in `server.sessionValidator`; `startSession` refuses a
   disabled account, so a fresh login fails with 403 and a provider login with
   a 403 page.
4. **Self-protection** covers disabling as well as demoting and deleting: a
   self-disable would revoke the acting admin's own session, so it is refused
   like the other two.
5. **Deletion details.** `invites.usedBy` is NULLed as well as
   `invites.createdBy` (both reference `accounts(id)`); transferred grains are
   attached to the acting admin's keyring with `AttachGrain` (ownership alone
   resolves permissions, but `AllUiViews` lists keyring entries). `DeleteAccount`
   refuses while grains remain (`ErrAccountHasGrains`). `grants` did not exist
   at that time; `M2-04` has since added deletion of the account's grant rows
   (grantor and grantee directions) to `DeleteAccount`.
6. **findAccounts privacy.** Exact email and exact handle always match; prefix
   on display name/handle is capped at 10 and only for role user or higher.
   Emails are returned only to admins or for the exact address searched, per
   M2-04 R6. `M3-09` R4 proposes making `UserSession.findAccounts` exact-only
   and moving prefix lookup to `AdminSession.lookupAccounts`; that would break
   M2-04's autocomplete for normal users. The implementation follows M2-04
   (the owning step) and M3-09's doc has been amended to match.
7. **Audit detail** carries ids and field names only (`user.role`,
   `user.disable`, `user.enable`, `user.delete`, `invite.create`,
   `invite.revoke`). A role change to the role the account already has writes
   no row (nothing mutated).
8. **Manual DoD not run** (no privileged `make dev` here). The four manual
   actions are covered at the handler level by the tests above: role change,
   disable (session stops working, login refused), delete with transfer, and
   every action appearing in `/admin/audit` plus a non-admin getting 403.
