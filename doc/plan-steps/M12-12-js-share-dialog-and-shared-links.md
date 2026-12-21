# M12-12 - Build the JS share dialog and shared-links page

Milestone: M12 - JavaScript web client migration
Plan item: M12.12
Depends on: M12-03, M12-05, M12-11
Blocks: M12-20
Size: two days
Status: implemented

## Context

M12-11 provides the sharing/grants/accounts bridge endpoints and the grain DTO
with `viewInfo` already in the snapshot. M12-05 provides the grain list and
local grain state; M12-03 provides the modal focus trap and shell core.

The Go shell's sharing UI is:

- `internal/browser/main/messages_sharing.go`: `ShareDialog` state
  (`GrainID`, `Inited`, `Checked` sized to the permission list, `Role`
  (`ShareRoleFullAccess = -1`, `ShareRoleCustom = -2`, else role index),
  `Note`, `Expiry`, `Link`, `Grants`/`GrantsLoaded`, `AddQuery`/`AddMatches`);
  permission toggles set `Role = ShareRoleCustom`; role selection resets the
  checked bits to full access/role permissions; `truncateRunes(note, 255)`;
  `ConfirmShare` snapshots checked/note/expiry, posts `makeSharingToken`, sets
  `Link = ServerAddr.Root() + "/#/shared/" + token`, refreshes the grain's
  token list; `EditGrantQuery` ignores late replies whose query differs;
  `AddGrant`/`RemoveGrant` reload grants; `LoadSharingLinks` calls
  `UserSession.listSharingTokens` and fills `SharingLinks`/`SharingLinksLoaded`.
- `internal/browser/main/view_dialogs.go`: `viewShareGrainDialog` (modal
  `aria-label` `share.title` with grain title, close button `share.close`);
  `viewShareForm` (no-permissions text, role select, permission checkboxes
  with `obsolete` hidden but bits preserved, People section, note input
  `maxlength=255` placeholder, expiry select with 0/1d/7d/30d options,
  create button disabled when no permissions checked and the app declares
  permissions, classes `share-dialog`, `share-role`, `share-permissions`,
  `share-permission`, `share-people*`, `share-note`, `share-expiry`,
  `share-create`); `viewShareLink` (read-only `.share-link__url`,
  `.share-link__copy`, single-show warning, note); `viewSharePeople`
  (grants rows with display name fallback handle/id, permission summary,
  remove button; add input `#share-add-person`; match buttons
  `.share-people__match` with displayName/handle/email/id fallback).
- `internal/browser/main/view_sharing.go`: `viewSharedLinks` (visitor notice
  `share.visitor_notice`, help paragraphs `share.full_only_once`,
  `share.revoke_help`, loading, empty `share.no_links`, grouped sections
  `.shared-links__grain` with `.shared-link` rows showing note
  (`share.no_note`), permission summary (`sharePermissionSummary`: no
  permissions, permission count when ViewInfo unknown, permission titles with
  unknown/index fallback), created date (`common.unknown` when zero), revoke
  button with `share.revoke_confirm` confirmation), and
  `ShareLinkCreated`/`RevokeSharingToken` local state updates.
- `messages_sharing.go`'s `ShareLinkCreated` only stores the link when the
  dialog still refers to the same grain; `RevokeSharingToken` removes the row
  from the open grain and from the grouped shared-links list (dropping an
  empty group).

## Goal

With `WEBUI_SHELL=js`, `#/share-grain/<id>` opens the share modal (or its
not-run message when ViewInfo is unknown), lets the user pick roles/permissions,
create a link (show once + copy), manage named grants with autocomplete, and
the `#/sharing` page lists all live links grouped by grain with revoke, with
the same classes, labels and state rules as the wasm shell.

## Requirements

R1. Share dialog state/actions:
   - On route enter `#/share-grain/<id>`: focus the grain (open tab if needed),
     initialise the dialog from the grain's `viewInfoKnown`: if known, set
     `Inited=true`, `Checked = all true` length = permissions, `Role =
     ShareRoleFullAccess`; always load grants (`GET .../grants`) and, when the
     grain arrives later from the snapshot (deep link), initialise then.
   - Permission checkbox toggles keep all permission bits (including obsolete
     ones) in their original indexes and set `Role = ShareRoleCustom`.
   - Role select: full access -> all true, an offered non-obsolete role ->
     `rolePermissions(role, n)` (copy role bits, truncate/pad with false);
     changing to custom leaves checkboxes as edited. Render obsolete roles
     skipped, labels verbatim from `title`/`verbPhrase` (fallbacks
     `share.role_index`).
   - Note input updates state; expiry select options 0/86400/604800/2592000
     with labels `share.expiry_never/1day/7days/30days`; on create, clamp note
     to 255 Unicode code points (`Array.from(note).slice(0,255).join("")`) and
     send `{permissions, note, expiresInSeconds}`; while a create is in flight
     or after `Link` is set, a second click is ignored (guard as in
     `ConfirmShare`).
   - On success set `Link` from `location.origin` (or scheme/host) +
     `/#/shared/` + token, only if the dialog still refers to that grain;
     refresh the grain's sharing-token list; on failure append error.
   - People: load grants on open; remove calls `POST .../grants/remove` with
     the row account id then reloads; add-query input calls
     `GET /shell/api/accounts?query=` (trimmed, skip empty), ignores replies
     for stale query text, shows match buttons; clicking a match calls
     `POST .../grants` with current checked permissions and note, then clears
     query/matches and reloads grants.
   - Closing (`close` button, Escape, or navigating away) resets the dialog
     (the old shell navigates to `#/grain/<id>` on close; mirror that) and
     drops the one-time link from state.

R2. Share modal view: use `.modal-dialog` (M12-03 focus trap/modal key:
`share:<focusedGrain>`), title/aria-label `share.title` with grain title,
close button `.close-button` with aria-label `share.close`; render the
not-run view when `!grain.viewInfoKnown` (`share.not_run`,
`share.not_run_help`), the form with all classes above, or the link view.
People section shows loading/empty/rows exactly like `viewSharePeople`;
`describeGrant`/`sharePermissionSummary` helpers reproduce the Go logic
(full access when all non-obsolete permissions held or when the app declares
none; no permissions when none; otherwise permission labels joined `, `;
title/name/index fallback).
   - `sharePermissionSummary` for the shared-links page uses ViewInfo when
     known, otherwise `share.permission_count`, with unknown permission for
     indexes past the current list.

R3. Shared links page (`#/sharing`):
   - If `!hasUser`, render the visitor notice `share.visitor_notice` (no
     request). Otherwise load `GET /shell/api/sharing-links` on route enter;
     state `sharingLinks`, `sharingLinksLoaded`.
   - Render headings/help (`share.full_only_once`, `share.revoke_help`),
     loading (`common.loading`), empty (`share.no_links`) and grouped
     `.shared-links__grain` sections (`h3` grain title from dto or local
     grain, `.shared-links__tokens`, `.shared-link` rows with note/fallback,
     permission summary, `share.created_at` date `YYYY-MM-DD` or
     `common.unknown`, revoke button with `window.confirm(share.revoke_confirm
     ...)`). Revoke calls `POST /shell/api/grains/<grainId>/sharing-tokens/revoke`
     with `{id}`; on success remove from state locally and reload? mirror
     the old local removal (drop the row and empty group) and optionally
     refresh.
   - The per-grain share dialog also shows the grain's links after creation
     (the old `OpenGrain.SharingTokens` field); where it renders them in the
     dialog, mirror the existing markup (check `view_dialogs.go` for any
     `share-link`/token list in the form; if the old dialog does not render
     the list, keep the state refresh only).

R4. Tests in `internal/server/embed/jstest/sharing.test.js`:
   - role/permission/note/expiry state transitions, including custom role and
     obsolete bit preservation;
   - create link payload, one-shot guard, URL construction, error handling;
   - grants load/add/remove, match query stale-reply rule, label fallbacks;
   - dialog view markup classes and not-run branch;
   - shared links page grouping, permission summaries, revoke flow, visitor
     notice.

## Design

Keep `ShareDialog` state in the shell state object keyed by grain id (there is
only one dialog open at a time but a route/modal close must reset it). The
shared-links page is an independent snapshot page; revoke updates both the
page and any open grain's token list (if M12-10 added one). Use helper pure
functions (`allPermissions`, `rolePermissions`, `describeGrant`,
`sharePermissionSummary`, `truncateRunes`) in `views/sharing_format.js` with
unit tests.

## Steps

1. Add sharing state/actions and pure helpers.
2. Implement the share modal (form, people, link result) and wire
   `#/share-grain/<id>`.
3. Implement the shared-links page and wire `#/sharing`.
4. Add JS tests; run `scripts/run-js-tests.sh`.
5. Manually smoke-test (if available): create a link, copy it, add/remove a
   grant, revoke on the shared-links page; record the check. Run the
   Definition of done, commit on `step/M12-12-js-sharing-ui`, flip the index
   row, merge to `main`.

## Tests

JS: `sharing.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-12: add JS share dialog and shared-links page` on branch
  `step/M12-12-js-sharing-ui`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Permission indexes are stable: obsolete permissions are hidden in the UI but
  their booleans must remain in `Checked`; dropping them shifts every later
  permission and mints a link granting the wrong rights.
- A second create click while the first request is in flight (or after the
  link is shown) must not mint another token.
- The link is a bearer secret shown once; never log it or persist it in
  localStorage. Clear it when the dialog closes or navigates away.
- Grants can only be removed by their grantor; the server enforces it and the
  button sends the grantee id. Do not add client-side optimistic removal
  without reloading grants on error.
- Late autocomplete replies must be ignored when the query changed; compare
  trimmed query text.
- The shared-links page hides non-owned grains server-side; keep the page
  driven by the server list rather than local `Grains` (titles may be missing
  for a grain not in the snapshot).

## Implementation notes

- Status: implemented. New
  `internal/server/embed/shell/views/sharing_format.js` (pure helpers
  `allPermissions`, `rolePermissions`, `anyChecked`, `truncateRunes`,
  `permissionLabel`, `roleLabel`, `describeGrant`, `sharePermissionSummary`,
  `grantLabel`, `matchLabel`) and
  `internal/server/embed/shell/views/sharing.js` (`createShareDialogView`,
  `createShareForm`, `createPeopleSection`, `createSharedLinksView`, the
  `share-grain` and `sharing` routes); `main.js` side-effect imports the
  module. `state.js` gained the `share` dialog state, `sharingLinks` /
  `sharingLinksLoaded`, `openGrains[id].sharingTokens`, the actions/helpers
  and message handlers (`openShareDialog`, `loadGrants`, `editGrantQuery`,
  `addGrant`, `removeGrant`, `loadSharingTokens`, `confirmShare`,
  `loadSharingLinks`, `revokeSharingToken`, `closeShareDialog`; `Navigate`
  resets the dialog when leaving `share-grain`, loads grants on enter and
  starts the shared-links load for a user session; `EscapeKey` closes the
  share dialog; `GrainsLoaded` initialises a deep-linked dialog). `a11y.js`
  `modalKey` maps `share-grain` to `share:<focusedGrain>`.
- The share dialog keeps the modal, form, note input, add-person input and
  permission/role/people rows stable per document and updates them in place
  (`syncChildren`) so typing keeps focus and caret, and the route view returns
  the same `.modal-dialog` node every render. The shared-links page renders
  the server snapshot (membership comes from the server list, not local
  `grains`) and removes revoked rows and emptied groups locally, matching the
  wasm shell.
- Deviations/corrections:
  1. The old shell's `ServerAddr.Root()` was built from `window.location`
     (`protocol`/`host`) in `initModel` (M12-03), not from a configured root,
     so `location.origin` (with a `protocol`+`host` fallback) is the same root
     and keeps proxy links correct. `doc/develop/shell-bridge.md` and
     M12-11's Pitfall/note 4 were corrected.
  2. R1's in-flight guard: the wasm `ConfirmShare` only checked `Link` and the
     dialog's grain id, so `state.share` adds `creating` (a second click while
     the POST is in flight or after `Link` is set is ignored; a failure resets
     it so the user can retry). `grantsLoading` was added so the deep-link
     `GrainsLoaded` initialisation does not start a duplicate grants GET while
     the route-entry request is in flight.
  3. R3's dialog link list: `view_dialogs.go` renders no token list in the
     form or link view, so only the state refresh is kept
     (`openGrains[id].sharingTokens` refreshed after a created link and
     updated by `SharingTokenRevoked`; the dialog itself shows no list).
  4. R1's note clamp uses `truncateRunes` (code points) at create and add-grant
     time, matching the client-side 255-rune cap the bridge documents.
  5. `share.revoke_confirm` in `en.json` contains backslash-escaped quotes
     (pre-existing catalog text); the JS shell renders the catalog string
     unchanged like the wasm shell and tests compare via `t()`.
  6. Manual browser check not run (no dev server/browser); the dialog, form,
     people, link view, shared-links page and controls are covered by the JS
     tests.
- Tests: `internal/server/embed/jstest/sharing.test.js` (14 tests): pure
  helpers (allPermissions/rolePermissions/truncateRunes/labels, describeGrant
  full/no/partial/obsolete-only, sharePermissionSummary known/unknown/
  unknown-index, label fallbacks); dialog init on route enter and modal node
  identity; deep-link init on snapshot arrival and ignored pre-init role edit;
  permission/role/note/expiry state transitions (custom role, obsolete bit
  preservation, role pad/truncate); create payload (255-code-point clamp),
  in-flight and after-link guards, URL from origin/scheme+host, error retry,
  stale `ShareLinkCreated`; grants load/add/remove with payloads and reload
  counts, trimmed autocomplete query and email privacy, stale-reply discard,
  error paths without optimistic mutation; dialog markup (not-run, form
  roles/permissions/people, loading/empty/rows, match fallbacks, note, expiry,
  create disabled with the obsolete bit, no-permissions app, link view,
  close/Escape/navigate-away reset); shared-links visitor notice without a
  request, loading/empty states with help, grouped rows/permission summaries/
  dates/title fallback, confirm text and local revoke removal dropping empty
  groups. RED proven by 15 compiling mutations (role custom bit, obsolete bit
  preservation, note clamp, creating guard, share origin, stale query guard,
  empty-group drop, modal key, obsolete permission skip, checkbox state, note
  fallback, create disabled, note input dispatch, describeGrant
  zero-permission, permission_count fallback); each failed the expected test
  and was restored.
- DoD: `./scripts/run-js-tests.sh` passes (79 tests), `./scripts/run-tests.sh
  -count=1 -timeout 30m` passes (all packages), `make build` passes,
  `./scripts/doc-check.sh` passes (67 commands, 299 references). No database
  schema change, no legacy-import parity mapping. `M12-13` has since been
  implemented, and `M12-14` followed; `M12-15` has since been implemented,
  `M12-16` has since been implemented, and `M12-17` has since been
  implemented; `M12-18` has since been implemented, `M12-19a` has since been
  implemented, and `M12-19b` has since been implemented; `M12-21` and `M12-22`
  followed and closed the M12 plan.
