# M0-02 - Permission resolution and enforcement

Milestone: M0 - Correctness and security foundation
Plan item: M0.2
Depends on: M0-01
Blocks: M0-03, M0-04, M2-01, M2-03, M4-01, M4-02a
Size: 2-3 days
Status: implemented. Line references in **Context** describe the tree before
this step (commit `54663de`); the **Implementation notes** section at the end
records post-step line numbers and deviations.

## Context

`internal/server/main/server.go:317-413` (`getWebSession`; `server.go:332-454`
after this step) builds the
`grain.UiView_newSession_Params` for every app session. At lines 374-383 it
(`server.go:418-423` after this step) sends **all permissions = true**:

```go
// For now, just give the user all permissions.
permissions, err := userInfo.NewPermissions(int32(viewInfoPermissions.Len()))
for i := 0; i < permissions.Len(); i++ { permissions.Set(i, true) }
```

Consequences: a share-link recipient with read-only access can do anything the
app allows. This is the security bug the plan calls out in section 4.2.

Two structural problems block a naive fix:

1. `getWebSession` has only `session.GrainSession` (`internal/server/session/grain.go`),
   which carries `GrainID` and `SessionID`. It has **no account id**, and there
   is no server-side session table, so the account cannot be recovered from the
   cookie. The cookie must carry it.
2. `state.grainSessions` is keyed by
   `grainSessionKey{userSessionID, grainID, basePath, userAgent, acceptableLanguages}`
   (`server.go:84-92`). If permissions change (a share is revoked) the cached
   `WebSession` keeps the old permission set. The key must include the resolved
   permissions.

Grain session cookies are minted in three places, all of which have the account
available: `external-api.go:104-109` (`Restore` on a share token; `:106-112`
after this step), `external-api.go:238-243` (`viewsPuller.Sync`; `:241-247`)
and `external-api.go:389-394` (`pkgController.Create`; `:393-399`).

## Goal

Every app session is created with exactly the permissions the requesting
account holds: all of them for the grain owner, the union of live grants
otherwise, and none if the account has no grant at all. A permission change is
visible on the next request without a server restart.

## Requirements

R1. `cookie.GrainSession` gains `accountId @2 :Text` (append only). Set it at
   all three mint sites. Existing cookies without the field unseal as empty
   string; treat empty account id as "no access" and return 403 rather than
   falling back to all-true.
R2. New `database` query `GrainOwner(grainID) (types.AccountID, error)`
   (there is already an unexported `getGrainOwner` at `queries.go:403-413` as
   of `54663de`; `queries.go:404-414` after this step; export it).
R3. New helper in `internal/server/main`:
   `func resolvePermissions(tx database.Tx, accountID types.AccountID, grainID types.GrainID, n int) ([]bool, error)`
   - if account is the grain owner: `make([]bool, n)` all `true`
   - else `AccountGrainPermissions`; pad/truncate the union to length `n`
     (`n` is `viewInfo.Permissions().Len()`)
   - `database.ErrNoGrant` maps to "not authorized" (a typed error, see R5)
   Keep it in `permissions.go`, unit-testable without a server.
R4. `getWebSession` uses `resolvePermissions` and writes the real set into
   `userInfo.NewPermissions`. The `viewInfoPermissions` list is still needed for
   its length only.
R5. Session creation is refused with HTTP 403 (not 500) when the account has no
   grant on the grain. Add `ErrNoAccess = errors.New("no access to grain")` in
   `permissions.go` and map it to 403 in the `ui-` host handler
   (`server.go:162-178`).
R6. `grainSessionKey` includes a stable digest of the resolved permissions so a
   cached session is not reused after a grant changes. Simplest correct key:
   append `permissionsKey string` computed as the `t`/`f` string.
R7. The owner still gets every permission even if `keyringEntries` holds a
   narrower entry (schema comment at `schema.go:152-153` requires this).
R8. No behaviour change for `SessionContext` here; `M0-03` consumes the same
   helper.

## Design

Cookie change (`internal/capnp/cookie.capnp`):

```capnp
struct GrainSession {
  grainId @0 :Text;
  sessionId @1 :Data;
  accountId @2 :Text;   # NEW: account that owns sessionId at mint time
}
```

Mint sites become:

```go
sessionToken, err := session.GrainSession{
    GrainID:   info.ID,
    SessionID: api.userSession.SessionID,
    AccountID: string(accountID),   // resolved via tx.CredentialAccount(...)
}.Seal(api.sessionStore)
```

`Restore` already opens a transaction, so `tx.CredentialAccount(api.userSession.Credential)`
is one extra call. `Sync` already has `accountID` at line 223. `Create` already
has `accountID` at line 357.

`permissions.go`:

```go
func resolvePermissions(tx database.Tx, account types.AccountID, grain types.GrainID, n int) ([]bool, error) {
    owner, err := tx.GrainOwner(grain)
    if err != nil { return nil, err }
    if owner == account {
        perms := make([]bool, n)
        for i := range perms { perms[i] = true }
        return perms, nil
    }
    perms, err := tx.AccountGrainPermissions(account, grain)
    if errors.Is(err, database.ErrNoGrant) { return nil, ErrNoAccess }
    if err != nil { return nil, err }
    out := make([]bool, n)
    copy(out, perms)
    return out, nil
}
```

Keying: compute the string once in `getWebSession` before taking the state
mutex, so the key is available for the map lookup:

```go
type grainSessionKey struct {
    userSessionID string
    grainID       types.GrainID
    permissions   string   // "tftt..."
    basePath, userAgent, acceptableLanguages string
}
```

Note the subtlety: the key must be computed from the *database* permissions, so
`getWebSession` needs a short read transaction before the thunk. Do the lookup,
then take the mutex; do not hold the mutex across database I/O.

## Steps

1. `internal/capnp/cookie.capnp`: append `accountId @2 :Text`.
2. `internal/server/session/grain.go`: add `AccountID string \`capnp:"accountId"\``.
3. `internal/server/database/queries.go`: export `GrainOwner` (rename
   `getGrainOwner`; keep a thin wrapper if other code calls the old name).
4. `internal/server/main/permissions.go` (new): `ErrNoAccess`,
   `resolvePermissions`.
5. `internal/server/main/server.go`: add `permissions` to `grainSessionKey`;
   read account from `sess.AccountID`; resolve permissions before the mutex;
   replace the all-true loop; return 403 on `ErrNoAccess`.
6. `internal/server/main/external-api.go`: set `AccountID` at the three mint
   sites (lines ~104, ~238, ~389).
7. `make build` to regenerate capnp Go code; commit generated files.

## Tests

`internal/server/main/permissions_test.go` (new), in-memory DB:

- `TestResolvePermissionsOwnerGetsAll`
- `TestResolvePermissionsUnionPadded`: grant `[true,false]`, n=3 -> `[true,false,false]`
- `TestResolvePermissionsTruncated`: grant `[true,true,true]`, n=2 -> `[true,true]`
- `TestResolvePermissionsNoGrantIsErrNoAccess`

`internal/server/main/server_test.go` (new or extend):

- `TestGetWebSessionSendsRealPermissions`: build a `server` with a stubbed
  container (see `M0-05`, which introduces the `containerFactory` seam) whose
  `MainView` records the `UserInfo.permissions` it receives; assert a viewer
  gets `[true,false]`, not `[true,true]`.
- `TestGetWebSessionRejectsNonGrantee`: cookie with an account that has no
  grant -> 403.
- `TestGrainSessionCacheInvalidatedOnPermissionChange`: call `getWebSession`
  twice with different grants; assert two distinct entries in
  `state.grainSessions` (or that the second call produced a different session
  pointer).

## Definition of done

- `./scripts/run-tests.sh` passes.
- `make build` passes (not `go build ./...`; see `00-index.md` Ground rules).
- Manual: install `_build/test-app.spk`, create a grain as user A, share to
  user B with only the first permission, open as B, and confirm the app logs
  `X-Sandstorm-Permissions` reflecting the grant (header lands in `M4-01`; until
  then check the `newSession` params in a debug log line you add temporarily and
  remove before commit).
- `git diff --stat` shows no unrelated files.

## Pitfalls

- Do not read the account from the cookie and trust it blindly for
  authorization *of the grain*: the cookie is sealed, but it can be old. Always
  re-resolve permissions against the database on each request. The cookie
  supplies identity, the database supplies authority.
- `viewInfo.Permissions()` length comes from the app and can change when the app
  is upgraded. Always size the result from the app's current list, and pad or
  truncate. Never index past it.
- `sess.SessionID` is `[]byte`; the map key uses `string(sess.SessionID)` today.
  Keep that convention.
- If you skip R6 (cache key), tests still pass but revocation silently does
  nothing until restart. Do not skip it.
- `errgroup`-style concurrency is not needed; `mutex.With1` in
  `internal/server/main/server.go` already serialises state access.
- **Share links interact with this step.** Redeeming a share link
  (`ExternalApi.Restore`) mints a grain session for the redeemer but does not
  add a keyring entry, so after R5 such a request has `ErrNoGrant` and gets 403.
  That is the correct end state *only* once `M2-03` attaches the token's
  permissions on redemption. Land `M2-03` (or at minimum its attach-on-redeem
  part) in the same release, or share links regress. Do not "fix" it here by
  falling back to all-true.

## Implementation notes

- `internal/capnp/cookie.capnp`: appended `accountId @2 :Text`. The generated
  `*.capnp.go` files are gitignored in this repository, so nothing generated is
  committed; `make build` regenerates them.
- `internal/server/session/grain.go`: added `AccountID` to `GrainSession`;
  `TestGrainSealUnseal` now also asserts the round trip (it previously only
  asserted no error).
- `internal/server/database/queries.go`: `getGrainOwner` is now the exported
  `GrainOwner`.
- `internal/server/main/permissions.go` (new): `ErrNoAccess`,
  `resolvePermissions`, and `permissionsDigest` (both built on an unexported
  `lookupPermissions`; the digest is computed before the app's permission count
  is known, which is why it is separate from `resolvePermissions`).
- `internal/server/main/server.go`: `grainSessionKey` gained `permissions`;
  `getWebSession` rejects an empty `sess.AccountID` and missing grants with
  `ErrNoAccess`, resolves permissions from the database inside the session
  thunk, and the `ui-` handler maps `ErrNoAccess` to 403.
- `internal/server/main/external-api.go`: all three mint sites set `AccountID`.
- Tests: `permissions_test.go` has the four `TestResolvePermissions*` tests plus
  `TestPermissionsDigest`; `server_test.go` has
  `TestGetWebSessionSendsRealPermissions`,
  `TestGetWebSessionOwnerGetsAllPermissions`,
  `TestGetWebSessionRejectsNonGrantee`, and
  `TestGetWebSessionRejectsCookieWithoutAccount`. The last two go through the
  real HTTP handler.
- Deviation: `TestGrainSessionCacheInvalidatedOnPermissionChange` is not
  implemented end to end. No database API currently changes or revokes a live
  keyring grant (that arrives with `M0-04`'s grant lifecycle), so a test cannot
  mutate the grant between two `getWebSession` calls. `TestPermissionsDigest`
  pins the key inputs (`owner`, `tf`, `ErrNoAccess`) instead. Add the
  end-to-end test with `M0-04`.
- Deviation: `TestGetWebSessionSendsRealPermissions` seeds
  `state.containers.containersByGrainID` with a fake container rather than
  introducing `M0-05`'s `containerFactory` seam early. It asserts exactly the
  `newSession` permissions the manual check in the Definition of done asks for.
- Manual DoD: not run, because it needs `sudo make dev` and a privileged
  sandbox. The equivalent assertion (viewer B receives `[true,false]`, owner
  receives all) is covered by the two `TestGetWebSession*Permissions` tests
  against a fake container.
- This step does not change the database schema, so no legacy import mapping
  applies.
- Share links: `ExternalApi.Restore` now mints a cookie with an account id but
  still adds no keyring grant, so redeeming one gets 403 until `M2-03` attaches
  the token's permissions on redemption. That is the correct end state per the
  Pitfalls section above; do not fall back to all-true.
