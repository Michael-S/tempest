# M2-01 - Share dialog: permissions, roles, note

Milestone: M2 - Sharing and collaboration
Plan item: M2.1
Depends on: M0-04, M0-09, M2-03 (for the redemption path)
Blocks: M2-02
Size: 2-3 days
Status: implemented (2026-12-12); see Implementation notes.

## Context

`internal/browser/main/message.go:349-379` (`ShareGrain.Update`) creates a token
with an empty params builder:

```go
fut, rel := ctrl.MakeSharingToken(ctx, func(p external.UiView_Controller_makeSharingToken_Params) error {
    // TODO: fill in permissions and note.
    return nil
})
```

and then stashes the token in `m.OpenGrains[id].SharingToken` and (per
`view.go`) displays it as text. There is no permission picker, no role picker,
no note, and no copy-to-clipboard.

The data the picker needs comes from the app:
`Grain.UiView.ViewInfo` (`capnp/grain.capnp:228-...`) with
`permissions :List(PermissionDef)` (`name`, `title`, `description`, `obsolete`)
and `roles :List(RoleDef)` (`title`, `verbPhrase`, `permissions`, `default`,
`obsolete`). `external.UiView` has a `viewInfo @4 :Grain.UiView.ViewInfo` field
that `M0-04` now populates in `Sync` and `Restore` from
`grains.cachedViewInfo` (`setUiViewViewInfo`, `external-api.go:202`). The shell
currently keeps only the permission **count** in `Grain.PermissionCount`
(`model.go:79`), which is enough for the M0-04 share button but not for names,
tooltips or roles.

## Goal

Opening the share dialog shows the app's permission list (and its named roles if
any), lets the sharer pick a subset bounded by what they hold, add a note, and
get a link with a copy button. The link carries exactly those permissions.

## Requirements

R1. **Done in `M0-04`.** `UiView.viewInfo` is populated in `Sync` and
   `Restore` from `grains.cachedViewInfo`; when it is NULL (grain never opened)
   the field is left empty and the UI says "open the grain once to see its
   sharing options" - no container is started during a keyring sync. Verify
   this still holds and add the tests named below.
R2. Server: populate `cachedViewInfo` at grain creation too, right after the
   container starts in `pkgController.Create`, so a brand-new grain has a
   `ViewInfo` before first open. Reuse the `GetViewInfo` call already made in
   `getWebSession`. (`M0-04` can only tell "no permissions" from "unknown" when
   this cache exists; until then an owner who has never opened the grain gets
   an empty permission set from the share button.)
R3. Server: `MakeSharingToken` (from `M0-04`) clamps the requested set to the
   caller's own permissions and rejects an empty request when the caller holds
   permissions (R6 of `M0-04`).
R4. Shell: dialog with
   - a role dropdown when `viewInfo.roles` is non-empty: "Full access (same as
     me)" plus each non-obsolete role; selecting a role sets the permission
     checkboxes to that role's set
   - a checkbox per non-obsolete `PermissionDef`, labelled `title.defaultText`,
     tooltip `description.defaultText`
   - checkboxes start at "all permissions the caller holds" (the server clamps
     anyway)
   - a note text field (max 255 chars)
   - an optional expiry dropdown: never / 1 day / 7 days / 30 days
   - "Create link" -> shows the URL with a copy button and the note
R5. URL shape: `https://<root>/shared/<token>` (the shell already routes
   `shared/` to `FocusLoadShared`, `message.go:408-409`).
R6. After creating a link, refresh the share-links list (`M2-02`) so the new
   entry appears.
R7. No `Unimplemented` reaches the UI: if `viewInfo.permissions` is empty
   because the app declares none, show "this app does not define permissions;
   recipients get full access" and create the token with the caller's set.

## Design

Model additions (`internal/browser/main/model.go`):

```go
type ShareDialog struct {
    GrainID     types.GrainID
    Permissions []PermissionRow   // name, title, description, checked
    Roles       []RoleRow
    Note        string
    Expiry      int    // seconds, 0 = never
    Result      string // link, once created
}
```

`ShareGrain.Update` becomes: read `m.Grains[id].ViewInfo` (populated by Sync),
open the dialog, and only call `MakeSharingToken` when the user confirms.

Permission list ordering matters: permission ids are indexes, and
`Identity.PermissionSet` is a `List(Bool)` of that length. Always build the
requested set from `viewInfo.permissions` order, never from the checkbox DOM
order.

## Steps

1. `external-api.go`: verify `setUiViewViewInfo` (added in `M0-04`) in `Sync`
   and `Restore`; add the tests below.
2. `external-api.go` `pkgController.Create`: fetch and store `ViewInfo` after
   start.
3. `internal/browser/main/model.go`: dialog state; store the full `ViewInfo` in
   `Grain` (deep copy it into its own message - the struct returned by
   `view.ViewInfo()` points into the pusher's message. `PermissionCount` from
   `M0-04` is only a stopgap).
4. `internal/browser/main/message.go`: `ShareGrain` opens the dialog;
   new `ConfirmShare` message builds the params (permissions, note, expiry) and
   calls the controller.
5. `internal/browser/main/view.go`: dialog rendering + copy button
   (`navigator.clipboard.writeText`, with a fallback `document.execCommand`).
6. `make build`.

## Tests

Server-side:

- `TestSyncIncludesViewInfo`: grain with cached `ViewInfo` -> `UiView.viewInfo`
  has the same permission names.
- `TestSyncWithoutCachedViewInfoIsEmpty`: no panic, empty list.
- `TestCreatePopulatesViewInfo`.
- `TestMakeSharingTokenClampsRoles`: role "viewer" -> only viewer permissions in
  the token (covered in `M0-04`; add the role-expansion case here).

Shell logic is wasm-only; verify by `make build` and manually.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual with the test app (which declares two permissions): share with only the
  first checked; open the link in a private window; the app's
  `X-Sandstorm-Permissions` (after `M4-01`) or the session's `UserInfo` shows
  only the first permission. Until `M4-01`, verify with a temporary debug log.

## Pitfalls

- `ViewInfo` is a capnp struct that lives in a message owned by the package
  row's decode buffer. `decodeCapnp` returns a struct pointing into a
  `SingleSegment` arena that must stay alive. Copy it into the outgoing message
  with `pogs`/`SetViewInfo` (which copies) - never keep the decoded struct in a
  long-lived Go value.
- `PermissionDef.obsolete` permissions must still be *counted* in the permission
  set length (ids are indexes) but must not be offered in the UI.
- `RoleDef.default` marks the role to use for shares created before roles
  existed. If no role is marked default and the user shares with "no role", the
  recipient gets zero permissions. Prefer "full access" as the UI default.
- Do not generate the share URL from `req.Host` in the shell: use
  `m.ServerAddr.Root()` so it is correct behind a proxy.
- Pass expiry through the `expiresInSeconds` field added to `makeSharingToken`
  in `M0-04` (`UInt32` seconds, 0 = never); do not invent a new parameter.
- `ShareGrain` still builds an all-true permission set sized by
  `Grain.PermissionCount` (the `M0-04` stopgap). Replace that with the picker's
  set; do not layer the picker on top of "all true".

## Implementation notes

Status: implemented on 2026-12-12; branch merged to `main` (`a0b7974`).

Post-step line map:

- `capnp/external.capnp:175` - `viewInfoKnown @9 :Bool` (an addition; see
  Deviations). Ordinals 0-9 are now taken on `UiView`; append from `@10`.
- `internal/server/main/external-api.go`
  - `:208` `setUiViewViewInfo` sets `viewInfoKnown` together with the cached
    `viewInfo`, in `Sync` and `Restore`.
  - `:233` `cacheGrainViewInfo` fetches `GetViewInfo` from an already-running
    main view, writes `grains.cachedViewInfo`, and copies the info into the
    `Create` result view. It never starts a container.
  - `:632` `pkgController.Create` calls it right after `start(...)`, so a new
    grain is shareable before its first open (R2). A failure is logged as a
    warning and the grain is still returned; `getWebSession` retries the write
    on the first web request.
- Shell model: `model.go:239` `GrainViewInfo`, `:246` `ShareDialog`, `:64`
  `Model.Share` (one dialog at a time), `:305` `newShareDialog`, `:320`
  `OpenShareDialog`. `Grain.ViewInfo`/`Grain.ViewInfoKnown` (`:145`, `:151`)
  replace the `PermissionCount` stopgap; `OpenGrain.SharingToken` (the singular
  one-time link) is gone.
- Shell conversion: `grainpusher.go:62` `uiViewToGrain`, `:94`
  `viewInfoToModel` deep-copies permissions (name, title, description,
  obsolete) and roles (title, verb phrase, description, permission bits,
  default, obsolete) out of the sync message.
- Shell messages: `message.go:685` `EditSharePermission`, `:695`
  `EditShareRole`, `:726` `ConfirmShare` (sends the checked set, note and
  `expiresInSeconds`), `:884` `ShareLinkCreated`. `ShareGrain` and
  `HaveSharingToken` are removed; `Navigate` on `share-grain/<id>` opens the
  dialog directly.
- Shell view: `view.go:174` `viewShareGrainDialog`, `:212` `viewShareForm`,
  `:283` `viewShareRoleSelect`, `:341` `viewSharePermissionRow`, `:391`
  `viewShareExpirySelect`, `:421` `viewShareLink`, `:465`
  `copyTextToClipboard`. Styles for these classes are at the end of
  `internal/server/embed/style.css`.
- Tests added: `share_test.go` `TestSyncIncludesViewInfo` (`:126`),
  `TestSyncWithoutCachedViewInfoIsEmpty` (`:162`), `TestCreatePopulatesViewInfo`
  (`:175`); `viewcontroller_test.go` `TestMakeSharingTokenClampsRoleSelection`
  (`:135`). `fakeMainView` (`server_test.go:27`) gained `permissionNames`, so a
  fake app can report named permissions.

Behaviour worth knowing:

- Checkbox state starts all-true ("full access"), even for a non-owner sharer;
  the server clamps to what the caller holds (`makeSharingToken`, `M0-04`).
  The shell cannot show the caller's own grant: the keyring `UiView` carries
  the app's `ViewInfo`, not the recipient-side `deniedPermissions`.
- Picking a role sets the checkboxes to that role's bits; editing a checkbox
  afterwards switches the dropdown to a "Custom selection" entry
  (`ShareRoleCustom`, `model.go`), so the dropdown never misreports the set.
- Obsolete permissions are not rendered but keep their bit in the requested
  set (ids are indexes). Obsolete roles are not offered.
- An app that declares no permissions shows "this app does not define
  permissions; recipients get full access" (R7); the token is then empty, and
  the server's sizing rules turn that into "no bits", which is all such an app
  can honour.
- The note is capped at 255 runes in the shell (`maxShareNoteLen`); the server
  does not validate its length.

### Deviations and follow-ups

- **URL shape (R5).** Links are `https://<root>/#/shared/<token>`, not
  `https://<root>/shared/<token>`. The shell only routes the hash fragment
  (`Navigate` parses `msg.Fragment`; `navigateMessage` ignores the path), and
  the root host is a static `http.FileServer`, so a `/shared/...` path would
  404. Decided with the user on 2026-12-12. If path routing is wanted later it
  is a server route plus `Navigate` learning to read `msg.Path` - do it in one
  change, not by changing only the generator.
- **The header's `Depends on: ... M2-03` is wrong.** `M2-03` depends on this
  step, not the other way round, and the critical path in `00-index.md` puts
  `M2-01` first. This step was implemented with the plan's ordering; the only
  thing that needs `M2-03` is the DoD's private-window redemption check
  (`ExternalApi.Restore` still attaches no keyring entry, so a recipient gets
  403). Deferred to `M2-03` with the user's agreement on 2026-12-12; `M2-03`
  landed the attach-on-redeem and covers the path with automated tests, but its
  manual DoD (two accounts, private window) is still outstanding.
- **`viewInfoKnown @9` is an addition.** R1 wants "open the grain once" when the
  cache is NULL, and R7 wants "this app does not define permissions" when the
  app declares none; both states have an empty permission list, so the shell
  cannot tell them apart from `viewInfo` alone. The flag is set by
  `setUiViewViewInfo` and by `cacheGrainViewInfo`.
- **R6 is wired, but invisible.** `ConfirmShare` sends `ListSharingTokens`
  after a successful mint, which fills `OpenGrain.SharingTokens`; `M2-02` is
  what renders it. Until then the dialog only shows the link it just created.
  (`M2-02` rendered it as a grouped `#/sharing` page driven by its own
  `UserSession.listSharingTokens`, leaving `OpenGrain.SharingTokens` without a
  renderer; see its Implementation notes.)
- **Imported and pre-`M2-01` grains** have `cachedViewInfo = NULL`, so their
  dialog says "open the grain once" until the grain is opened (which writes
  the cache) or re-created. No importer change: this step changes no database
  column or meaning, only when an existing column is written.
- **Manual DoD not run.** It needs a privileged `make dev` with containers and a
  second account redeeming the link, which is `M2-03`. Covered automatically by
  `TestCreatePopulatesViewInfo` (permissions present at creation) and
  `TestMakeSharingTokenClampsRoleSelection` (picker bits reach the token).
