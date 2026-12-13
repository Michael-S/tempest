# M2-03 - Enforce grants end-to-end (share redemption)

Milestone: M2 - Sharing and collaboration
Plan item: M2.3
Depends on: M0-02, M0-04, M2-01, M2-02
Blocks: M2-04, M2-05, M4-01
Size: 2-3 days
Status: implemented (2026-12-12); see Implementation notes.

## Context

`M0-02` makes `getWebSession` resolve permissions from the database and 403 when
the account has no grant. That is correct for grains in your keyring, and it
**breaks share links** unless redemption attaches a grant:

`ExternalApi.Restore` (`external-api.go:75-137` as of M2-02) takes a sharing
token, reads the grain id and the token's permissions out of the
`SystemObjectId`, and mints
a `GrainSession` - but never touches `keyringEntries`. So the recipient has a
session token, hits `ui-<id>.<root>/_sandstorm-init`, and `getWebSession` finds
`ErrNoGrant`.

Sandstorm's behaviour: opening a share link shows the grain immediately and adds
it to the recipient's grain list, with the link's permissions. Revoking the link
stops new redemptions; the existing grant is a separate concept.

There is also a second enforcement gap: the token's permissions are never
consulted at session time, only the keyring's. Today that does not matter
because the keyring grant would carry them; after attach-on-redeem it will.

## Goal

Redeeming a link gives the recipient exactly the token's permissions, adds the
grain to their list, and the permissions they get are the union of all their
grants (keyring plus any other links). Revoking a link stops redemption but does
not retroactively change an existing grant. Everything above the grant is
refused.

## Requirements

R1. **Attach on redeem.** In `ExternalApi.Restore`, inside the same transaction
   that reads the token, call `tx.AccountKeyring(accountID).AttachGrain(grainID, tokenPerms)`
   (the upsert from `M0-04`, so redeeming twice is safe and unions).
   Account comes from `tx.CredentialAccount(api.userSession.Credential)`.
R2. Refuse redemption when the token is expired or unknown (already the case via
   `RestoreSturdyRef`'s `expires > now`), with a clear message: "this link has
   expired or been revoked".
R3. Refuse redemption when the recipient's role is `visitor` and the grain
   belongs to a different account **only if** the deployment disables outside
   collaboration; that setting arrives with organizations (`M3-08`). Until then,
   visitors may redeem (Sandstorm default). Leave a `TODO` referencing `M3-08`.
R4. The session created after redemption must carry the token's permissions
   clamped to the app's current permission count. Since R1 writes them into the
   keyring, `M0-02`'s resolution already does this - add a test that proves it
   rather than a second code path.
R5. Union across grants: two links with different permissions -> the session
   gets the union (`M0-01`/`M0-04` handle the SQL; prove it here).
R6. The shell must not need a resync to show the grain: after a successful
   restore, `FocusLoadShared` navigates to `grain/<id>` and the grain list
   refreshes. Verify the existing flow (`message.go:1460` onward in
   `Navigate.Update`, as of M2-02) still works.
R7. A recipient must not be able to escalate by editing the token's permission
   bits client-side: the permissions come from the sealed sturdyRef, not from
   the request. Add a test that a tampered token string fails to restore (it
   will, because the hash is the key - state it in the test name).
R8. Log at info: `share link redeemed`, grain id, account id, permission count.

## Design

```go
// inside ExternalApi.Restore's transaction, after decoding the SharingToken
accountID, err := tx.CredentialAccount(api.userSession.Credential)
throw(err)
perms := make([]bool, st.Permissions().Len())
for i := range perms { perms[i] = st.Permissions().At(i) }
throw(tx.AccountKeyring(accountID).AttachGrain(types.GrainID(id), perms))
```

Then `tx.Commit()` before minting the session token (the existing code commits
early for the email-token path; keep the transaction boundaries explicit).

## Steps

1. `external-api.go`: attach-on-redeem, logging, error messages.
2. `internal/browser/main/message.go`: confirm the shared-grain flow refreshes
   the list; fix if it relies on the old behaviour.
3. Tests.

## Tests

- `TestRedeemAddsGrainToKeyring`: redeem, then `AllUiViews` for the recipient
  contains the grain with the token's permissions.
- `TestRedeemTwiceUnionsPermissions`: two links `[true,false]` and
  `[false,true]`; after both, session permissions are `[true,true]`.
- `TestRedeemThenSessionHasTokenPermissions`: end-to-end through
  `getWebSession` with the M0-05 fake container; assert `UserInfo.permissions`.
- `TestRevokedLinkCannotBeRedeemed`.
- `TestTamperedTokenRejected`.
- `TestRedeemDoesNotGrantMoreThanToken`: token `[true,false]`, app declares 3
  permissions -> session `[true,false,false]`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: create a link with one permission, open in a private window as a
  different user, grain opens, appears in the list, and the app sees one
  permission. This is also the redemption check `M2-01` deferred here (its
  share dialog can now produce the link, with a note and expiry, but nothing
  attaches a grant until R1).

## Pitfalls

- `Restore` currently does `defer tx.Rollback()` and commits nothing; adding a
  write means you must `Commit` explicitly before returning the capability.
- `AttachGrain` mints a sturdyRef; doing it on every redemption leaks a ref per
  redemption if the upsert reuses the existing row's `sha256` incorrectly. `M0-04`
  specifies reuse - verify with `SELECT count(*) FROM sturdyRefs`.
- Do not remove the `external-api` sturdyRef on redemption: the link must stay
  valid for other recipients.
- The recipient's `keyringEntries.id` is the grain id, which means their grain
  list shows one entry even with two links - that is the intended dedupe.
- Anonymous users cannot redeem until `M2-05`; today `Restore` requires a
  `UserSession` credential. Do not silently create accounts here.
- Pass the token's permission slice exactly, even when every bit is false.
  `AttachGrain(nil)` stores an empty `appPermissions` string, and
  `AccountGrainPermissions` reports `ErrNoGrant` for that - so a nil slice makes
  a redeemed zero-permission link look like no grant at all (see `M0-04`
  Implementation notes).

## Implementation notes

Status: implemented on 2026-12-12; merged to `main` (`e46e89d`).

Post-step line map:

- `internal/server/main/external-api.go:40` `ErrSharingLinkInvalid`; `:82`
  `Restore`. The anonymous guard is `:90`; the token bits are read at `:117`
  and attached at `:140`; the transaction commits at `:175` before the `UiView`
  is returned; the info log (`share link redeemed`, grain/account/permissions)
  is at `:176`.
- `internal/server/main/external-api.go:426` `viewsPuller.Attach`: still calls
  `AttachGrain(ctrl.GrainID, nil)` (`:451`), with the comment explaining that it
  is an idempotent re-attach after `Restore` wrote the bits. The RPC carries no
  permissions and must not overwrite.
- Tests: `internal/server/main/redeem_test.go` - `TestRedeemAddsGrainToKeyring`
  (`:35`), `TestRedeemTwiceUnionsPermissions` (`:56`),
  `TestRedeemThenSessionHasTokenPermissions` (`:82`),
  `TestRedeemDoesNotGrantMoreThanToken` (`:112`),
  `TestRedeemExpiredLinkRejected` (`:142`), `TestTamperedTokenRejected`
  (`:168`), `TestAnonymousCannotRedeem` (`:196`), `TestRedeemLogsAtInfo`
  (`:215`). `TestRevokedTokenCannotBeRedeemed` already existed
  (`sharing_links_test.go:276`) and still passes. The new file reuses
  `restoreSharingToken`, `mintTestToken`, `installFakeContainer` and
  `fakeMainView` from the existing server tests.

What changed, and why:

1. **Attach-on-redeem (R1).** In the sharing-token case, `Restore` reads the
   token's permission list, resolves the caller's account, and calls
   `AccountKeyring(account).AttachGrain(grain, perms)` before building the view.
   The upsert unions with any existing grant and reuses the row's sturdyRef, so
   redeeming twice yields one list entry, one `sturdyRefs` row, and the union
   (R5, verified by `TestRedeemTwiceUnionsPermissions`).
2. **One message for bad links (R2).** `RestoreSturdyRef` filters
   `expires > now` and a revoke deletes the row, so unknown, expired and revoked
   all return `sql.ErrNoRows`. `Restore` maps that (via `errors.Is`, which
   survives `exc.WrapError`) to `ErrSharingLinkInvalid`, "this link has expired
   or been revoked". A tampered token is the same case and the same message,
   because the key is `sha256(token)` (R7).
3. **Anonymous callers are refused (not in the step text; see Deviations).**
   Redemption now writes a grant, and `CredentialAccount` creates a visitor
   account for an unseen credential. `Restore` therefore returns
   `ErrNotLoggedIn` when the credential type is empty, before any lookup, so a
   share link cannot mint accounts (Pitfall 5). `M2-05` R3 narrows this guard:
   with guest identities implemented, `Restore` refuses only a caller with no
   credential at all and a minted anonymous credential redeems normally.
4. **No clamping at attach (R4).** The bits are stored exactly as the token has
   them; `getWebSession` sizes the keyring union to the app's current
   permission list, and `sessionCtxImpl` reports the same list. There is no
   second code path, only tests: `TestRedeemThenSessionHasTokenPermissions`
   (app declares 2) and `TestRedeemDoesNotGrantMoreThanToken` (app declares 3;
   the third bit stays false).
5. **R6 needed no shell change.** `Navigate`'s `shared/` branch already
   restores, then `UpsertGrain` is applied: `message.go:343` navigates from
   `FocusLoadShared` to `#/grain/<id>`, and the sidebar renders `Model.Grains`
   (`view.go:73`), so the grain is listed immediately - the keyring sync is not
   needed for the redeemed grain to appear. The post-restore `attach()` call is
   now a no-op union (see above).
6. **R8 logging** is one `Info` line after the commit, so a rolled-back
   redemption logs nothing.

Behaviour worth knowing:

- The owner redeeming their own link unions the token's bits into their existing
  (possibly empty) keyring row. Harmless: owner resolution ignores the row and
  grants every permission.
- A recipient's `keyringEntries.id` is the grain id (one row per account per
  grain), so two links on the same grain produce one list entry with the union,
  not two.
- `Restore` now commits on the sharing-token path. The `defer tx.Rollback()` is
  still there and is a no-op after a commit; error paths still roll back.
- Returning `ErrNotLoggedIn` in `Restore` also covers the (unused) non-system
  object path, since the guard is before the lookup. Nothing calls `Restore`
  anonymously today.

### Deviations and follow-ups

- **The anonymous guard is an addition.** The step's Pitfall 5 says "today
  `Restore` requires a `UserSession` credential", which was not quite true: it
  called `CredentialAccount` unconditionally and would create an account for an
  empty credential. With R1 that becomes a real vulnerability (unauthenticated
  grant writes), so `Restore` now refuses empty credentials explicitly.
  `M2-05` R3 is updated to say it removes this guard rather than "verify" that
  restore works anonymously.
- **R3 policy check was deferred, as specified, and is now closed.** The
  `TODO(M3-08)` at `external-api.go` was replaced by `M3-08`: `Restore` now
  refuses a redeemer outside the grain owner's organization when the
  "disallow outside collaboration" policy is on. Until then visitors could
  redeem any link, matching Sandstorm's default.
- **Manual DoD not run.** It needs a privileged `make dev`, a second account
  and a private window (it is the deferred check from `M2-01` as well). The
  restore -> keyring -> `getWebSession` -> app-permission path is covered by
  the tests above; the browser step (navigate + list) is unchanged code
  verified by reading `message.go`/`view.go`, not by running a browser.
- **Legacy import parity: not applicable.** No schema change and no column
  meaning changed; `import.go` is untouched. M0-04's rule that an
  all-false token must still be passed as an explicit slice is honoured
  (`external-api.go:119-126`).
