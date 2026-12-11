# M2-01 - Share dialog: permissions, roles, note

Milestone: M2 - Sharing and collaboration
Plan item: M2.1
Depends on: M0-04, M0-09, M2-03 (for the redemption path)
Blocks: M2-02
Size: 2-3 days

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
`grains.cachedViewInfo` (`setUiViewViewInfo`, `external-api.go:200`). The shell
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
