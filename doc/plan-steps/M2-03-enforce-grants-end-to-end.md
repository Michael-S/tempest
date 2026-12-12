# M2-03 - Enforce grants end-to-end (share redemption)

Milestone: M2 - Sharing and collaboration
Plan item: M2.3
Depends on: M0-02, M0-04, M2-01, M2-02
Blocks: M2-04, M2-05, M4-01
Size: 2-3 days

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
