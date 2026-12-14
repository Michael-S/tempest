# M2-02 - Share links page

Milestone: M2 - Sharing and collaboration
Plan item: M2.2
Depends on: M0-04 (list/revoke API), M2-01
Blocks: M2-03
Size: 1-2 days
Status: implemented (2026-12-12); see Implementation notes.

## Context

`M0-04` added `UiView.Controller.listSharingTokens` and `revokeSharingToken`,
backed by `SharingTokensForGrain` / `RevokeSharingToken` on `database.Tx`.
Nothing in the shell calls them yet, but `M0-04` already added the
`ListSharingTokens` / `RevokeSharingToken` messages and the
`OpenGrain.SharingTokens` model field (`M0-04` wrote `message.go:413-497`;
after `M2-01` they are at `ListSharingTokens` `message.go:127`/`:791`,
`SharingTokensResult` `:842`, `RevokeSharingToken` `:849`, and
`OpenGrain.SharingTokens` `model.go:173`), so this step is mostly `view.go`
plus wiring. `M2-01` now dispatches `ListSharingTokens` after a successful
link creation, so the model field is already being filled when a share is
made; the singular `OpenGrain.SharingToken` (the one-time link) no longer
exists - the just-created URL lives on `Model.Share` (`model.go:246`).

Because `sturdyRefs` stores only `sha256(token)` (`schema.go:86-92`), a listed
token cannot be re-displayed as a URL. The list identifies entries by the hash
and shows note, permissions, and creation time. `SharingTokensForGrain`
already returns newest-first and filters expired rows.

## Goal

A "Shared links" view lists every active link per grain (or across grains) with
its note, permissions, and age, and lets the owner revoke one. Revoking takes
effect on the next request from a recipient.

## Requirements

R1. Shell: a "Shared" focus (or a section on the grain page) listing links for
   the focused grain, plus an "All shared links" view across the user's grains.
   For the cross-grain view, add `UserSession.listSharingTokens @3` that returns
   `List(GrainSharingTokens { grainId, grainTitle, tokens })`; implement it by
   iterating `AllUiViews` for the account and calling
   `SharingTokensForGrain` per grain. Keep the per-grain controller method for
   the grain page.
   **Ownership:** `M0-04` restricts `listSharingTokens`/`revokeSharingToken` to
   the grain owner (`ErrNotGrainOwner`). In the cross-grain view, skip grains
   the account merely has grants on (compare `Grain.Owner` from `AllUiViews` to
   the account id), or surface the error as a per-row "not yours" state. If
   `M2-04` later grants share rights to non-owners, relax it there.
R2. Each row shows: grain title (cross-grain view), note (or "(no note)"),
   permission names resolved from the grain's cached `ViewInfo` (fall back to
   "N permissions" when unknown), created date, and a revoke button.
R3. Revoke requires a confirmation and is idempotent; after revoking, the row
   disappears without a full reload.
R4. Explain the "link cannot be shown again" limitation in the empty/help text:
   "For security, the full link is only shown when it is created."
R5. Revocation must also drop cached grain sessions that were created from that
   token: the token's hash is not in `grainSessionKey`, so instead rely on
   `M0-02`'s permission re-resolution. Confirm with a test that a revoked
   token's recipient is denied on the next request.
   **Important:** revocation deletes the `external-api` sturdyRef but does not
   remove the recipient's `keyringEntries` row (created by attach-on-redeem in
   `M2-03`). Decide and implement one rule: revoking a *link* stops new
   redemptions but does not remove an existing grant; "remove access" is a
   separate action (a grant row deletion, `M2-04`). State this in the UI text.
R6. Sorting: newest first. Empty state: "No links have been created for this
   grain."

## Design

Cross-grain listing:

```go
func (s userSessionImpl) ListSharingTokens(ctx context.Context, p external.UserSession_listSharingTokens) error {
    // tx: account := CredentialAccount; views := AccountKeyring(account).AllUiViews()
    // for each view: tokens := tx.SharingTokensForGrain(view.Grain.ID)
}
```

## Steps

1. `capnp/external.capnp`: `UserSession.listSharingTokens @3` + structs.
2. `external-api.go`: implementation.
3. `internal/browser/main/view.go`: list view + revoke action. The messages and
   model fields already exist from `M0-04`; wire them to the new view and
   dispatch `ListSharingTokens` when the view opens (and after a revoke).
4. `make build`.

## Tests

- `TestListSharingTokensCrossGrain`: two grains, three tokens -> grouped
  correctly, newest first.
- `TestRevokeRemovesFromList`.
- `TestRevokedTokenCannotBeRedeemed`: `ExternalApi.Restore` with the revoked
  token fails.
- `TestRevokeDoesNotAffectOtherTokens`: same grain, two tokens, revoke one.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: create two links with different notes, see both, revoke one, confirm
  the other still redeems and the revoked one does not.

## Pitfalls

- Do not return the token hash as if it were the token; the UI must not offer
  "copy link" on listed rows.
- `SharingTokensForGrain` decodes each `objectId`; a malformed or non-sharing
  `SystemObjectId` must be skipped, not fatal (a future object type will land in
  the same table).
- Permissions in `SharingTokenInfo` have the length the token was created with,
  which may differ from the app's current `ViewInfo` after an upgrade. Render
  by index with bounds checks, and say "unknown permission" for indexes past
  the current list.
- `created` is 0 for rows written before `M0-04` added the column (and for
  imported data): render "unknown" rather than the Unix epoch.
- After `revokeSharingToken` returns, refresh with `ListSharingTokens` (or apply
  `SharingTokenRevoked`, already handled by the `M0-04` message) rather than
  mutating the slice in place from the view.

## Implementation notes

Status: implemented on 2026-12-12; merged to `main` (`bfe24d3`).

Deviations:

1. **One page, not two.** R1 allowed "a *Shared* focus (or a section on the
   grain page) ... plus an *All shared links* view". The step implements a
   single cross-grain page (`#/sharing`) that groups rows by grain, which
   covers both requirements without a second surface. The per-grain
   `UiView.Controller.listSharingTokens` method is retained and still used by
   the share dialog's post-create refresh (which fills
   `OpenGrain.SharingTokens`); the page itself renders the grouped snapshot
   from `UserSession.listSharingTokens`, so `OpenGrain.SharingTokens` has no
   renderer today.
2. **Owned, live grains only.** The cross-grain call walks `AllUiViews`, so a
   grain in the caller's trash contributes no group (it has no row in that
   list), and groups with no live links are omitted rather than rendered
   empty. Groups are sorted by title then id because `AllUiViews` has no
   `ORDER BY`; within a group `SharingTokensForGrain` already sorts newest
   first.
3. **Revoke semantics (R5).** Revoking deletes only the `external-api`
   sturdyRef; a recipient's `keyringEntries` grant is untouched. The page says
   so ("Revoking a link stops new people from using it. It does not remove
   access that someone already redeemed."). Removing an existing grant stays
   `M2-04`'s job.
4. **Manual DoD not run.** It needs the installed layout and a browser; the
   create/list/revoke/redeem cycle is covered at the capnp level by the tests
   below (each drives the real server objects through a client).

Post-step line map (post-M2-02 tree):

- `capnp/external.capnp:128` `UserSession.listSharingTokens @3` (returns
  `List(GrainSharingLinks)`); `:139` `struct GrainSharingLinks { grainId @0,
  grainTitle @1, tokens @2 }`. Ordinals 0-3 of `UserSession` are now taken;
  `M3-07b`'s planned `findAccounts @4` is unchanged. `M2-05`'s
  `convertAnonymous @5` was not implemented (R5 was skipped), but `@5` could
  not stay free: capnp forbids a hole, and `M4-06a` later took `@5-@7` for
  `activity`, `unreadCount` and `markActivityRead`. A future conversion must
  append after `@7`.
- `internal/server/main/external-api.go:522-583`
  `userSessionImpl.ListSharingTokens`; `:584` `setSharingTokenInfo`, shared
  with the per-grain listing so both report id/note/permissions/created the
  same way.
- `internal/server/main/viewcontroller.go:222` `ListSharingTokens` now calls
  that helper; `:245` `RevokeSharingToken` is unchanged.
- `internal/browser/main/model.go:70` `Model.SharingLinks`, `:75`
  `Model.SharingLinksLoaded`, `:139` `FocusSharedLinks`, `:220`
  `GrainSharingLinks`.
- `internal/browser/main/message.go:149` `LoadSharingLinks`, `:153`
  `SharingLinksResult`, `:802` per-grain `ListSharingTokens` (now decoding via
  `:836` `sharingTokenFromInfo`), `:873` `LoadSharingLinks.Update`, `:945`
  `SharingLinksResult.Update`, `:973` `SharingTokenRevoked.Update` (also drops
  the row from the grouped page), `:1450` the `sharing` route in
  `Navigate.Update`.
- `internal/browser/main/view.go:150` sidebar link, `:464` `viewSharedLinks`,
  `:500` `viewSharingLinkGroup`, `:518` `viewSharingLinkRow`, `:562`
  `sharePermissionSummary` (names permissions by index against the cached
  `ViewInfo`; "unknown permission" past the end, "N permissions" when the
  cache is absent, "No permissions" for an all-false set).
- Styles: `internal/server/embed/style.css:361+`.
- Tests: `internal/server/main/sharing_links_test.go` -
  `TestListSharingTokensCrossGrain` (`:176`),
  `TestListSharingTokensSkipsGrantsAndEmptyGrains` (`:209`, added: proves the
  owner-only filter),
  `TestRevokeRemovesFromList` (`:240`),
  `TestRevokedTokenCannotBeRedeemed` (`:276`),
  `TestRevokeDoesNotAffectOtherTokens` (`:301`).

Behaviour worth knowing:

- `SharingTokensForGrain` has one-second `createdAt` resolution; two links
  minted in the same second keep insertion order, which is oldest first. The
  ordering test sleeps just over a second to exercise the sort.
- The page cannot show a copy control: only `sha256(token)` is stored, so
  `SharingTokenInfo.id` is a handle, not a URL. Rows render note, permissions,
  and `created` (`0` renders as "unknown").
- `expires > now` filtering is done in SQL (`expires > ?`), so an expired link
  never appears in either listing.
- A revoke from the page applies `SharingTokenRevoked` to both the per-grain
  slice and the grouped snapshot; no reload is needed (R3).
