# M3-09 - Enforce the admin role distinctly

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.9
Depends on: M3-07b
Blocks: nothing (M6.3 builds on it)
Size: 2 days
Status: implemented

## Context

`GetSessions` (`external-api.go:48-81`) returns `Visitor` and (for role >= user)
`User`, and sets the presentation bits `Sessions.isAdmin @2 :Bool` (added by
`M1-07`) and `Sessions.isAnonymous @3 :Bool` (added by `M2-05`) so the shell can
show admin controls and the guest banner. There is still no admin
*capability*: the `// TODO(M3-09)` marker at the end of `GetSessions` waits for
one, and user-facing APIs therefore carry no admin operations.
`types.Role.Encompasses` (`internal/common/types/types.go`) makes `admin`
encompass `user`, so admins get the user session. `M3-08` added organizations;
for release 1 an organization's administrators are ordinary server admins, so
this step adds no org-scoped role or org-scoped API.

`external.capnp` has no `AdminSession` interface. Ordinals 0-3 of `Sessions` are
already used (`visitor`, `user`, `isAdmin`, `isAnonymous` from `M2-05`), so the
new field must be `@4`.

## Goal

Admin is a distinct capability with its own API surface. User APIs stop carrying
admin-only data. Every admin operation goes through `AdminSession`, so a
compromised user session cannot perform admin actions.

## Requirements

R1. Append to `capnp/external.capnp`:

```capnp
struct Sessions { visitor @0 :VisitorSession; user @1 :UserSession; isAdmin @2 :Bool; isAnonymous @3 :Bool; admin @4 :AdminSession; }
interface AdminSession {
  users @0 (into :Collection.Pusher(Text, AccountInfo));
  setRole @1 (accountId :Text, role :Text);
  disable @2 (accountId :Text, disabled :Bool);
  deleteUser @3 (accountId :Text, deleteGrains :Bool);
  stats @4 () -> (users :UInt32, grains :UInt32, packages :UInt32, diskBytes :UInt64);
}
```

   (Adjust to match the `Collection.Pusher` shape already used by
   `listPackages`.)
R2. `GetSessions` sets `Admin` only when `role.Encompasses(types.RoleAdmin)`.
   `User` is still set for admins (they are users too).
R3. Move every admin-only operation from the HTTP `/admin` routes (`M3-07b`) to
   `AdminSession` where the shell needs it; keep the server-rendered HTML admin
   panel as-is for settings/audit (it is not exposed to the shell). The
   `AdminSession` is the programmatic surface; do not duplicate logic.
   `M3-07b`'s handlers (`internal/server/main/admin.go`) are thin over
   `database.Tx` methods: `SetAccountRole`, `SetAccountDisabled` +
   `RevokeAllSessions`/`AccountSessionIDs`, `GrainsOwnedBy`/`TransferGrains`/
   `purgeGrain`/`DeleteAccount`, and `server.writeAudit`. `AdminSession` should
   call the same methods and the same audit helper; the self-demotion,
   self-disable and self-delete guards are in `adminTarget`, so extract or
   replicate that one check rather than re-deriving it.
R4. User-facing APIs must not expose admin data:
   - `ListPackages` returns only the caller's/global packages (`M1-07`), never
     other users' packages.
   - `findAccounts` (`M2-04`, implemented by `M3-07b`) already applies the
     privacy rule: exact email and handle for everyone, a capped prefix on
     display name/handle for role user and above, and email exposed only to
     admins or for the exact address searched. **Do not restrict
     `UserSession.findAccounts` to exact-only**: normal users need the prefix
     search to address a named grant by name, and `M2-04` R6 requires it.
     `AdminSession.lookupAccounts` may add the full admin listing by reusing
     `database.ListAccounts`.
R5. Role changes take effect on the next request: permission resolution is
   per-request (`M0-02`), but the *capabilities* in `Sessions` are minted once
   per websocket connection. The shell must re-fetch sessions after a role
   change, or the server must drop the connection. Simplest: `setRole` on self
   is forbidden; for others, their existing connection keeps old capabilities
   until reload - document it, and have the admin UI say "changes apply on the
   user's next page load".
R6. Server-rendered admin routes and `AdminSession` both require the same
   `authorizeAdmin(tx, accountID)` helper.

## Design

```go
func (api externalApiImpl) GetSessions(...) {
    ...
    if role.Encompasses(types.RoleUser) { results.SetUser(...) }
    if role.Encompasses(types.RoleAdmin) {
        results.SetAdmin(external.AdminSession_ServerToClient(adminSessionImpl{api}))
    }
}
```

## Steps

1. `capnp/external.capnp`: `AdminSession` + `Sessions.admin @4` (do not reuse
   `isAdmin @2` from `M1-07` or `isAnonymous @3` from `M2-05`).
2. `internal/server/main/admin.go`: factor operations into plain functions taking
   `(tx, actor, args)`; call from both HTTP and capnp.
3. `external-api.go`: `adminSessionImpl`; `GetSessions` wiring.
4. `internal/browser/main/{model,message,view}.go`: store `Admin` capability,
   guard admin UI on validity (same pattern as `HasUser`, `M0-05`).
5. `make build`.

## Tests

- `TestGetSessionsAdminHasAllThree`.
- `TestGetSessionsUserHasNoAdmin`.
- `TestAdminSessionRejectsNonAdmin`: construct `adminSessionImpl` with a user
  credential -> permission error (defence in depth; the capability should not be
  handed out, but a forged client must not work).
- `TestUserListPackagesExcludesForeignPackages` (regression for R4).
- `TestUserFindAccountsExactOnly`.
- `TestAdminSetRoleAppliesOnNextRequest`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: admin sees an admin nav item; a user does not, and calling the admin
  routes directly returns 403.

## Pitfalls

- `Sessions` is a capnp struct; adding a field is compatible, but the shell
  compiled against the old schema will see a null `admin` client. Rebuild the
  wasm bundle with the server (they are versioned together in this repo).
- Do not make `AdminSession` persistent or savable - it is per-connection and
  must not leak into `SandstormApi.save`.
- An admin acting on their own account must be blocked for destructive actions
  (delete, disable, demote) - enforce in the shared operation function, not only
  in the UI.

## Implementation notes

Implemented 2026-12-13. The TODO(M3-09) in `GetSessions` is gone.

Schema (`capnp/external.capnp`, regenerated by `make build`):

- `Sessions.admin @4 :AdminSession` (line 59) - ordinals 0-3 were taken by
  `visitor`, `user`, `isAdmin` (M1-07) and `isAnonymous` (M2-05).
- `interface AdminSession` (line 68) with `users @0`, `setRole @1`,
  `disable @2`, `deleteUser @3`, `stats @4`. It is a plain interface: not
  persistent, not savable, and `SandstormApi.save` never sees it.
- `AccountInfo.role @4` and `.disabled @5` (lines 220-221), filled only by
  `AdminSession.users`; `UserSession.findAccounts` leaves them at their
  defaults (a share dialog has no use for them).

Server (`internal/server/main`):

- `external-api.go:48-91`: `GetSessions` still sets `Visitor` always, `User`
  for role >= user, and now sets `Admin` (line 84) for role >= admin.
- `admin_session.go` holds `adminSessionImpl`: `actor` (line 27) resolves the
  credential's account and calls `authorizeAdmin` on every method, then
  `Users` (41), `SetRole` (98), `Disable` (122), `DeleteUser` (147) and
  `Stats` (174). `SetRole`/`Disable` mirror the HTTP handlers' audit rows;
  `DeleteUser` resolves the actor in a short transaction, releases it, then
  runs the shared delete (purges write in their own transactions).
- `admin_ops.go` holds the operations both surfaces share: `authorizeAdmin`
  (37, the single admin check R6 asks for, also used by `requireAdmin` in
  `invites.go:57`), `checkAdminSelf` (54), `adminChangeRole` (63),
  `adminChangeDisabled` (93), `server.adminDeleteUser` (136),
  `server.adminDeleteSnapshot` (192, the short read `handleAdminDelete` also
  uses for its 404/409 preview) and `dataDiskBytes` (220, a best-effort walk
  of `grainsDir`/`packagesDir` for `stats.diskBytes`).
- `database/admin.go:349-372`: `database.ServerStats` / `Tx.ServerStats` (the
  three counts in one transaction).
- `admin.go`: `handleAdminSetRole`, `setAdminDisabled` and
  `handleAdminDelete` (393) are now thin over those functions; the HTML
  panel itself (routes, pages, templates) is unchanged.

Shell (`internal/browser/main`):

- `model.go:146` stores the `Admin` capability; `HasAdmin()` (182/188) is the
  validity check, the same pattern as `HasUser`. `main.go` AddRefs it only
  when the server sent a non-null client.
- `view.go:1042` gates the "Install for everyone" checkbox and `view.go:1337`
  adds an "Administration" nav link to `/admin`; both use `HasAdmin()`, not
  the `isAdmin` bit. There is no wasm admin page: `/admin` is the
  server-rendered panel, so the nav item is an ordinary link.

Tests (`internal/server/main/admin_session_test.go`):
`TestGetSessionsAdminHasAllThree`, `TestGetSessionsUserHasNoAdmin`,
`TestAdminSessionRejectsNonAdmin` (forged client with a user credential),
`TestAdminSessionSetRoleAppliesOnNextSession` (also asserts the audit row),
`TestAdminSessionRefusesSelfRoleChange`,
`TestUserListPackagesExcludesForeignPackages`,
`TestUserFindAccountsAllowsPrefixSearch`,
`TestAdminSessionUsersListsEveryAccount`, `TestAdminSessionStatsCounts`.

Decisions and deviations:

- **`deleteUser(accountId, deleteGrains)`**: `true` purges the account's
  grains; `false` transfers them to the calling admin (the HTML panel's
  "Transfer grains to me"), so the boolean is never ambiguous and no
  ownerless grain can result. Documented in the schema.
- **`AccountInfo` was extended rather than gaining an `AdminAccountInfo`
  struct**, keeping R1's literal `Pusher(Text, AccountInfo)` shape. The two
  new fields are additive and meaningless outside `AdminSession.users`.
- **The `TestUserFindAccountsExactOnly` test was not written.** R4 was
  corrected (the index already records it): users need prefix search for
  named grants, so the test asserts the opposite -
  `TestUserFindAccountsAllowsPrefixSearch` pins prefix matching plus the
  email privacy rule, and `TestFindAccountsEmailPrivacy` (M3-07b) covers the
  rest.
- **R5 is documented, not enforced at the websocket**: a role change is
  visible to the target's *next* `GetSessions` (their current connection
  keeps the capabilities it was minted with), and every `AdminSession` call
  re-reads the role, so a demotion stops admin RPCs immediately. The shell
  re-fetches sessions on page load. A `setRole` on self is refused by
  `checkAdminSelf`, which also covers disable and delete.
- **No new wasm admin UI.** The DoD's "admin nav item" is the `/admin` link;
  building a second admin surface in the shell would duplicate the panel that
  R3 says to keep server-rendered.
- No schema column or table changed, so the legacy importer needs no mapping.
- `./scripts/run-tests.sh` and `make build` pass. The manual DoD check (a
  real admin and user in a privileged `make dev`) was not run; the role
  gates are covered at the capnp level and the existing HTTP tests cover the
  403 path.

Next step in plan order is `M4-01`.
