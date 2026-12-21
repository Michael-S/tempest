# M12-11 - Add the sharing, grants and share-link redemption bridge

Milestone: M12 - JavaScript web client migration
Plan item: M12.11
Depends on: M12-04
Blocks: M12-12, M12-13
Size: two days
Status: implemented

## Context

Sharing spans several existing server paths:

- Per-grain tokens: `uiViewControllerImpl.MakeSharingToken/ListSharingTokens/RevokeSharingToken`
  (`internal/server/main/viewcontroller.go`) with shared helpers
  `makeSharingToken`, `requireGrainOwner`, `setSharingTokenInfo`. A minted
  token string is shown once; listings carry the sha256 id, note,
  permission bits and created Unix seconds.
- Named grants: `AddGrant/ListGrants/RemoveGrant` (same file) over the `grants`
  table; `force`/permission clamping and org policy are enforced inside
  `AddGrant`/`makeSharingToken`/`canCollaborate`.
- Cross-grain shared links: `UserSession.ListSharingTokens`
  (`external-api.go`) returns owned grains that have live tokens, sorted by
  grain title/id, tokens newest first.
- Account autocomplete: `UserSession.FindAccounts` (`external-api.go`) with
  `findAccountsLimit = 10`, `tx.FindAccounts(query, limit,
  role.Encompasses(types.RoleUser))` and the email privacy rule (email only
  for admins or an exact email match).
- Share-link redemption: `ExternalApi.Restore` (`external-api.go`), for a
  sturdyRef whose system object is `sharingToken`: looks up the row
  (`RestoreSturdyRef`, `OwnerType: "external-api"`), enforces `canCollaborate`
  (with `LoginRequired` for a guest under the outside-collaboration policy),
  attaches the token's permissions to the caller's keyring
  (`AccountKeyring(accountID).AttachGrain(grainID, perms)`), builds a
  `UiView` with title, cached ViewInfo, a fresh `GrainSession` token,
  subdomain = grain ID, and commits. Unknown/expired/revoked all return
  `ErrSharingLinkInvalid` with the generic message.

The JS shell will call these as JSON endpoints and must keep the same
permission/owner rules and error messages.

## Goal

The bridge exposes JSON endpoints for minting/listing/revoking sharing tokens,
listing cross-grain shared links, listing/adding/removing named grants,
account lookup, and redeeming a share link as the caller; redemption attaches
the keyring grant and returns the same grain data a grain snapshot would so
the JS shell can open it.

## Requirements

R1. Add `internal/server/main/shell_bridge_sharing.go` with (all endpoints
   session-gated; mutations also CSRF):

   - `POST /shell/api/grains/{id}/sharing-tokens` body
     `{"permissions":[bool],"note":"...","expiresInSeconds":0}` -> 200
     `{"token":"<token string>"}`. Use the existing `makeSharingToken` inside a
     transaction; clamp note to 255 runes as the shell does (or let the server
     accept what the old capnp method accepts; mirror the capnp path exactly
     and document whether note truncation is client-only). Map
     `ErrEmptySharingTokenPermissions`/`ErrVisitorCannotShare`/policy refusal
     to 400/403, non-owner admin rules as `makeSharingToken` does.

   - `GET /shell/api/grains/{id}/sharing-tokens` -> 200
     `{"tokens":[{"id":"<unpadded base64url>","note":"...",
     "permissions":[bool],"created":0}]}`; owner-only
     (`requireGrainOwner`), matching `ListSharingTokens`; `created` Unix
     seconds, 0 unknown.

   - `POST /shell/api/grains/{id}/sharing-tokens/revoke` body
     `{"id":"<unpadded base64url>"}` -> 200 `{}`; owner-only; decode strictly
     and reject invalid base64 with 400; reuse
     `tx.RevokeSharingToken` in a transaction.

   - `GET /shell/api/sharing-links` (user role; visitor 403): return the same
     grouped snapshot as `UserSession.listSharingTokens`:
     `{"grains":[{"grainId":"...","grainTitle":"...","tokens":[tokenDTO...]}]}`
     in the same order (groups sorted by grain title then id, tokens newest
     first). Reuse the existing query/sort code via a helper extracted from
     `ListSharingTokens`.

   - `GET /shell/api/grains/{id}/grants` -> 200
     `{"grants":[{"accountId":"...","displayName":"...","handle":"...",
     "permissions":[bool],"note":"...","created":0,"grantorId":"..."}]}`
     owner/admin via the same authorization as `ListGrants`; `created` Unix
     seconds, 0 unknown.

   - `POST /shell/api/grains/{id}/grants` body
     `{"grantee":"<account id>","permissions":[bool],"note":"..."}` -> 200
     `{}`. Reuse the `AddGrant` logic/helper (includes permission clamping,
     grantee-exists check, org policy). Map no-access/unknown account/role
     errors to 403/404/400.

   - `POST /shell/api/grains/{id}/grants/remove` body
     `{"grantee":"<account id>"}` -> 200 `{}`. Reuse `RemoveGrant` logic
     (removes only the caller's own grant).

   - `GET /shell/api/accounts?query=<text>` (user role; visitor 403): return
     `{"accounts":[{"id":"...","displayName":"...","handle":"...",
     "email":"..."}]}` using `tx.FindAccounts(query, findAccountsLimit,
     role.Encompasses(types.RoleUser))` and the exact email privacy rule
     (email only for an admin or `strings.EqualFold(a.Email,
     strings.TrimSpace(query))`). Empty query returns an empty list without a
     query, as `EditGrantQuery` does. Reuse a helper extracted from
     `FindAccounts`.

   - `POST /shell/api/share-links/redeem` body `{"sturdyRef":"<token text>"}`
     (session-gated, CSRF; guest allowed): run the sharing-token branch of
     `ExternalApi.Restore` for `[]byte(sturdyRef)` and return 200
     `{"grain": grainDTO}` where `grainDTO` is the same shape as M12-04's
     snapshot entry (including the freshly minted `sessionToken`, `subdomain`,
     ViewInfo and update fields; if update fields need a query, reuse the
     snapshot builder helper). The redemption must attach the keyring grant
     exactly as `Restore` does and commit before returning. Map
     `ErrSharingLinkInvalid` (unknown/expired/revoked) to 404 with its
     existing message, outside-collaboration policy to 403 (including the
     guest "log in to continue" message when `LoginRequired`), and an empty
     token to 400.

R2. Extract shared logic instead of duplicating it: `makeSharingToken` and the
   grant helpers already exist; extract the redemption body of
   `ExternalApi.Restore`'s sharing-token case into an unexported helper that
   returns the grain DTO, and use it from both the capnp method (which still
   builds the `Util.Getter(KeyValue(Text, UiView))` result) and the bridge.
   Keep the capnp `UiView.Keyring.attach` path unchanged (the JS shell does
   not need a keyring capability; redemption returns the snapshot and the next
   `GET /shell/api/grains` includes the grain).

R3. Tests in `internal/server/main/shell_bridge_sharing_test.go`:
   - `TestShellSharingTokens`: owner mints a token (response token non-empty),
     lists it with base64url id/note/permissions/created, revokes it and lists
     empty; non-owner list/revoke 403; empty permission request refused when
     the caller holds permissions.
   - `TestShellSharedLinks`: two owned grains with links; ordering and token
     fields; unowned/granted grain omitted; visitor 403.
   - `TestShellGrants`: add/list/remove grant; permission clamping; grantee
     visibility; removal only removes caller's own grant; non-owner 403.
   - `TestShellAccountsLookup`: exact email reveals email, prefix hides it for
     a non-admin, admin sees it; limit/cap; empty query; visitor 403.
   - `TestShellRedeemShareLink`: valid token returns grain DTO and attaches a
     keyring grant (next snapshot contains the grain); unknown/expired/revoked
     returns 404 with the generic message; guest redemption works; outside-
     collaboration policy returns 403 with login-required message for a guest.

R4. Document endpoints/DTOs in `doc/develop/shell-bridge.md`.

## Design

The bridge is a thin adapter over the existing server operations: each handler
resolves the caller (`requireShellSession`), checks the role where the capnp
path checks it, and calls the same helper/database transaction. The redemption
endpoint replaces `ExternalApi.restore` + `UiView.Keyring.attach` for the JS
shell: the server still attaches the grant during redemption (security
boundary), and returns a fresh grain DTO so the client need not hold a
capability. The stale capability/keyring concepts disappear from the client,
not from the server API used by apps and the old wasm shell.

## Steps

1. Extract the shared helpers (tokens, grants, accounts lookup, redemption)
   from `viewcontroller.go`/`external-api.go`.
2. Add the handlers and routes.
3. Add the Go tests and doc section.
4. Run the Definition of done, commit on
   `step/M12-11-bridge-sharing`, flip the index row, merge to `main`.

## Tests

Named in R3: `TestShellSharingTokens`, `TestShellSharedLinks`,
`TestShellGrants`, `TestShellAccountsLookup`, `TestShellRedeemShareLink`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(SharingTokens|SharedLinks|Grants|AccountsLookup|RedeemShareLink)' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Commit `M12-11: add shell bridge sharing, grants, accounts and share-link redemption`
  on branch `step/M12-11-bridge-sharing`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- `findAccounts` email privacy is easy to lose: only admins or an exact email
  query see an address. Test both.
- `makeSharingToken` checks owner/user role, org policy and clamps permissions;
  never call `tx.NewSharingToken` directly from the bridge.
- `Restore` refuses a caller with no credential at all; a guest minted at
  bootstrap has a credential and must be accepted. Do not replace it with a
  `requireSession`-style user-role check.
- Redemption commits the keyring attach before returning; do not return the
  DTO from a rolled-back transaction.
- Token ids/hash bytes are binary; use unpadded base64url and strict decoding.
  A wrong-length/invalid id is a 400, not a 500.
- The old shell computed the share URL from `ServerAddr.Root()`, which
  `initModel` built from `window.location` protocol and host (not from server
  configuration); keep the JS URL construction on the same page origin
  (`location.origin` or scheme + host) so links behind a proxy stay correct.

## Implementation notes

- Status: implemented. New `internal/server/main/shell_bridge_sharing.go`
  (handlers, DTOs, strict id decoding) and
  `internal/server/main/shell_bridge_sharing_test.go`; routes registered in
  `shell_bridge.go`.
- Extracted shared helpers: `addNamedGrant`, `listNamedGrants`,
  `removeNamedGrant` in `viewcontroller.go` (used by the capnp
  `UiView.Controller` methods and the bridge); `lookupAccounts`,
  `listSharingLinkGroups`, `redeemedShareLink`/`(server).redeemShareLink` in
  `external-api.go` (used by `UserSession.findAccounts`,
  `UserSession.listSharingTokens` and `ExternalApi.Restore`). `Restore` keeps
  building the `Util.Getter(KeyValue(Text, UiView))` result from the helper's
  grain info and DTO session token; the bridge returns the DTO as
  `{"grain": grainDTO}`. No database schema change, so no legacy-import parity
  mapping.
- `requireGrainOwner` now maps a missing grain (`sql.ErrNoRows`) to
  `database.ErrNoSuchGrain` so the bridge answers 404 for an unknown grain.
  `shellErrorStatus` was extended with `ErrNotGrainOwner` (403),
  `ErrEmptySharingTokenPermissions` (400), `ErrVisitorCannotShare` (403),
  `OutsideCollaborationError` (403 with its message),
  `ErrSharingLinkInvalid` (404), `ErrNotLoggedIn` (401),
  `database.ErrNoSuchAccount` (404) and `sql.ErrNoRows` (404).
- Tests: the five named tests in `shell_bridge_sharing_test.go` pass. RED
  proven by three compiling mutations: always reveal email in
  `lookupAccounts`, disable `requireGrainOwner` in the token listing, and
  disable the keyring `AttachGrain` in `redeemShareLink`; each failed its
  expected test and was restored. `./scripts/run-tests.sh -count=1 -timeout 30m`
  passed (all packages; `internal/server/main` 675s), `make build` passed, and
  `./scripts/doc-check.sh` printed OK on a rerun after the since-fixed
  `is_valid_make_target`/`spk` pipefail flake. The manual browser check was not
  run because this is a bridge-only step with no JS surface; the handlers are
  covered by the Go tests.
- Doc: the endpoints and DTOs are documented in `doc/develop/shell-bridge.md`
  (committed with the code).
- Deviations:
  1. R1/R3 describe `AddGrant` as clamping permissions; it does not. M2-04
     decision 4 deliberately stores the requested bits exactly, so the bridge
     reuses it unchanged and `TestShellGrants` asserts the clamp at
     resolution (`resolvePermissions` sized to the app's current permission
     count).
  2. R1's note question: the 255-rune cap is client-only (wasm
     `maxShareNoteLen`); the capnp path never truncated the note, so the bridge
     stores it as sent. Documented in `doc/develop/shell-bridge.md`.
  3. `requireGrainOwner`'s missing-grain mapping changes the capnp unknown-grain
     error text from a wrapped `sql.ErrNoRows` to `no such grain`; no test
     depended on the old text.
  4. The Pitfall about the share URL: the bridge returns only the token, and
     `M12-12` builds the URL from `location.origin` (scheme + host fallback).
     `ServerAddr.Root()` was built from `window.location` in `initModel`, not
     from a configured root, so this is the same root the wasm shell used;
     `doc/develop/shell-bridge.md` carries the corrected note.
  5. No manual browser check was run (bridge-only step).
