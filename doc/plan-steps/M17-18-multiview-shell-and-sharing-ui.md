# M17-18 - Multi-view shell list and sharing UI

Milestone: M17 - Sandstorm parity completion
Plan item: M17.18
Depends on: M17-17
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

M17-17 exposes per-view keyring rows: `Keyring.ViewsForAccount`,
`ViewsForGrain`, `View(id)` and `RenameView(id, title)` in
`internal/server/database/queries_keyring.go` (backed by migration 25's
`keyringEntries` columns and `sturdyRefs`), plus `Keyring.RemoveView(id)`
(drops a non-root entry and its `userkeyring` sturdyRef; refuses the root with
`database.ErrCannotRemoveRootView`). `internal/server/main/shell_bridge_grains.go`
still consumes `AllUiViews`/`AllTrashedViews` (one root summary per grain) and
mints `session.GrainSession` cookies with `GrainID`, `SessionID`, `AccountID`
(`internal/server/session/grain.go`; `internal/capnp/cookie.capnp` fields end
at `powerbox @4`, so the next free ordinal is `@5`). `getWebSessionWithOptions`
(`internal/server/main/server.go:1189`) always calls `newSession()` on the
grain's `MainView`; the shell's open tabs are keyed by grain id
(`state.openGrains`, `grainDomOrder`, `#/grain/<grainId>`) and the grain list is
`grains.js` over `st.grains`. Sharing is grain-level (`doc/sharing.md`):
sharing tokens and named grants bind `grainId`; per-view sharing is not
implemented and is out of scope for this step. Line numbers are as of commit
`3b4df55`. No database migration is added (next free migration version remains
**26**).

Resolved design choices (formerly in `design_choices.md`; the handoff was
applied and deleted, do not recreate it):

1. **Opening a saved view restores the view capability (Q1 option A).** Append
   `viewId @5 :Text` to `cookie.GrainSession` and a `ViewID string` field with
   the `capnp:"viewId"` tag to `session.GrainSession`. Shell view DTOs carry
   their own sealed grain session token: root views have an empty `ViewID` and
   use `MainView`; non-root views carry their keyring view id in `ViewID`.
   `getWebSessionWithOptions` resolves the caller's live keyring view with
   `Keyring.View`, requires it to be non-root, belong to the cookie's grain,
   and still have a valid `ObjectID`, intersects the account's live grant with
   the stored view permissions (empty stored set = live grant), restores the
   saved `UiView` with `MainView.restore(objectId)` and calls `newSession()` on
   that restored `UiView`. Unknown/foreign/dropped/trashed/other-grain views
   return `ErrNoAccess` (403). Root and powerbox sessions keep the current
   path; a powerbox session with a non-empty `ViewID` is `ErrNoAccess`.
2. **One tab per view (Q2 option A).** Root rows keep `#/grain/<grainId>`,
   root tabs keep the grain id as their key (`root viewId == grainId`), and
   non-root views get their own hash route `#/view/<viewId>[/path]`. Open tabs
   (`openGrains`, `grainDomOrder`, tab persistence via `tabs.js`) are keyed by
   the view id; the iframe host/subdomain and API URLs use the view's
   `grainId`. `state.focusedView` tracks the focused tab key, `state.focusedGrain`
   keeps the focused grain id. Two views (or a root and a view) of the same
   grain can be open at once. Tab id validation in `tabs.js` is unchanged
   (view ids are 22-character base64url ids like grain ids), but the visible
   set for tab restore/persist is the keys of `st.views`, not `st.grains`.
3. **Sharing stays grain-level and is labeled (Q3 option A).** Every shell view
   DTO reports `sharingScope: "grain"`. A non-root view's share action/link
   opens the existing grain share dialog via `#/share-grain/<grainId>?view=<viewId>`;
   the dialog shows a visible note (`share.view_grain_scope`) that sharing
   applies to the whole grain, not just this saved view, and keeps using the
   existing grain-id sharing-token/grant endpoints. `doc/sharing.md`,
   `doc/ui-layout-vs-sandstorm.md` and `doc/develop/api-compat.md` document
   this limitation. No per-view tokens, grants, redemption or listing changes.

## Goal

Users see and manage each saved view as its own grain-list entry: can open a
saved view in a tab (the app session starts from that saved `UiView` capability),
rename or drop a non-root view without deleting the grain, and share a view
through the existing share dialog with a clear grain-level scope label. Root
rows keep the existing grain lifecycle actions and grain URLs.

## Requirements

R1. **View entries in the grains snapshot.** `GET /shell/api/grains` keeps the
   existing `grains` and `trashed` arrays byte-for-compatible (same fields and
   semantics) and adds a `views` array of live view entries. Each entry has
   `viewId` (string; the root view uses the grain id, non-root uses the keyring
   entry id), `grainId` (string), `title` (view title or grain-title fallback),
   `isRoot` (bool), `appId` (string, empty when unknown), `iconUrl`
   (`/app-icon/<appId or packageId>/grain`, empty when unknown),
   `permissions` (non-null array of bools; stored keyring permissions, or the
   account's live grant permissions for a grant-only grain), `sharingScope`
   (always `"grain"`), and `sessionToken` (a freshly sealed `GrainSession`; root
   tokens have an empty `ViewID`, non-root tokens carry the view id). Views are
   built with the M17-17 database methods (`ViewsForAccount`), plus a synthetic
   root view for each grain that is visible only through a named grant and has
   no keyring row. No keyring SQL in the handler. The order is parent grain
   title then grain id (matching `shellGrainDTOs`), root row first, then
   non-root view title then view id.
R2. **Per-view rows, tabs and mutations.** The grain list renders one row per
   view with the app icon, title link and root vs non-root actions:
   - Root row: link to `#/grain/<grainId>`; keeps the existing state badge and
     update badge; grain lifecycle actions (share, settings, backup download,
     restart, debug log, trash, update; delete in trash) stay on the existing
     root-tab sidebar menu and trash page. Root rows show no view
     rename/drop controls.
   - Non-root view row: link to `#/view/<viewId>`; offers Share
     (`#/share-grain/<grainId>?view=<viewId>`), Rename (inline form that calls
     `POST /shell/api/views/{id}/rename` with `{"title": "..."}`) and Drop
     (confirm then `POST /shell/api/views/{id}/drop`). Dropping a non-root view
     removes only the caller's keyring entry and its `userkeyring` sturdyRef (the
     `SessionContext.close`-equivalent mutation, `Keyring.RemoveView`), leaves
     the grain row, live state and other accounts' views untouched, revokes the
     saved object's tracked capabilities (M17-16) and notifies `MainView.drop`
     when no reference remains. Dropping or renaming a root view is refused
     (400); trashing/deleting a grain keeps its existing endpoints.
   - Parse `#/view/<viewId>[/path]` and open/focus a tab keyed by the view id;
     the iframe URL uses the grain's subdomain and the view's session token.
     Open tabs can hold a root view and any number of saved views of the same
     grain simultaneously; tab persistence stores view ids and restores only
     ids still present in `st.views`. `#/grain/<id>` and old stored tab ids
     keep working unchanged.
   - Every view action is re-authorized server-side for the caller's account
     and live grain access; an unknown, foreign, dropped or trashed view id is
     a 404 (never reveals existence). A view that cannot be opened (foreign,
     dropped, trashed grain, root/no object id, grain mismatch, revoked grant)
     is refused with 403 by the grain UI session path and never creates or
     reuses a session.
R3. **View-aware sharing presentation.** A non-root view's share link opens
   the grain share dialog with `st.share.viewId` set (only when that view is in
   the caller's `st.views` and matches the grain; otherwise ignored). The
   dialog renders a visible note (`role="note"`, `share.view_grain_scope`)
   saying sharing applies to the whole grain, not just this saved view. Sharing
   continues through the grain-id endpoints
   (`/shell/api/grains/{id}/sharing-tokens`, `/grants`); `shellViewDTO`
   carries `sharingScope: "grain"` so the limitation is explicit in the API and
   documented in `doc/sharing.md`, `doc/ui-layout-vs-sandstorm.md` and
   `doc/develop/api-compat.md`.
R4. **Accessibility, feedback and i18n.** New controls have translated text and
   accessible labels naming the view/row (`grain.rename_view`,
   `grain.rename_view_for`, `grain.drop_view`, `grain.drop_view_for`,
   `grain.share_view_for`), a confirmation (`grain.drop_view_confirm`), and a
   live status line (`role="status"`, `aria-live="polite"`) announcing
   `grain.view_renamed` / `grain.view_dropped` after a successful mutation. All
   new strings live in `internal/browser/intl/locales/en.json`; run
   `go generate ./internal/browser/intl/...`. New JS string literals must be
   added to `internal/server/embed/jstest/string-allowlist.txt` as the
   hardcoded-string gate requires. Add CSS for the row icon/actions/rename
   form/status line and the share scope note in
   `internal/server/embed/style.css` (light and dark tokens only; no layout
   rewrite).
R5. **Tests and docs.** Add the named Go tests and JS view tests below,
   covering multiple rows, root vs non-root actions, drop/rename refresh,
   refusal of unshared/foreign/dropped views, root refusal, and the share
   limitation label. Update `doc/sharing.md`, `doc/ui-layout-vs-sandstorm.md`,
   `doc/develop/api-compat.md`, and `doc/develop/shell-bridge.md` in the code
   commit. No database schema or legacy-import mapping change.

## Design

### Schema and session cookie

`internal/capnp/cookie.capnp`:

```
struct GrainSession {
  ...
  powerbox @4 :PowerboxSession;
  viewId @5 :Text;
  # Empty for the grain's root view. For a saved view, the caller's keyring
  # view id; the server re-resolves and re-authorizes it on every request.
}
```

`internal/server/session/grain.go`: add
a `ViewID string` field with the `capnp:"viewId"` tag to `GrainSession`. Generated capnp
Go is gitignored; `make build` regenerates it. Existing cookies unseal with an
empty `ViewID` and keep behaving as root sessions.

### Shell bridge view DTOs and `GET /shell/api/grains`

In `internal/server/main/shell_bridge_grains.go`:

```go
type shellViewDTO struct {
	ViewID       string `json:"viewId"`
	GrainID      string `json:"grainId"`
	Title        string `json:"title"`
	IsRoot       bool   `json:"isRoot"`
	AppID        string `json:"appId"`
	IconURL      string `json:"iconUrl"`
	Permissions  []bool `json:"permissions"`  // never null
	SharingScope string `json:"sharingScope"` // "grain"
	SessionToken string `json:"sessionToken"`
}
```

Add a `Views []shellViewDTO` field with the `json:"views"` tag to
`shellGrainsResponse` (non-nil). In `handleShellGrains`, after building `liveDTOs`, call
`keyring.ViewsForAccount()` (same tx) and build views:
- Map live grains by id. For each `database.KeyringView` whose grain is in the
  live map, emit a view:
  - `ViewID = string(view.GrainID)` when `view.IsRoot`, else `string(view.ID)`
    (root view id == grain id so old links/tab ids stay valid).
  - `Title = view.Title`; `IsRoot = view.IsRoot`; `GrainID = string(view.GrainID)`.
  - `AppID`, `IconURL`: call `tx.GrainAppInfo(view.GrainID)`; when `appID != ""`
    use `url.PathEscape(appID)`, else `url.PathEscape(string(packageID))` (legacy
    packages have an empty appId and the icon route accepts a package id);
    `IconURL = "/app-icon/" + key + "/grain"` (`appinfo.IconGrain`), or `""` when
    neither is known.
  - `Permissions`: copy of `view.Permissions`, non-nil (`[]bool{}` when empty).
  - `SharingScope = "grain"`.
  - `SessionToken`: seal
    `session.GrainSession{GrainID: view.GrainID, ViewID: tokenViewID, SessionID: sess.SessionID, AccountID: string(accountID)}`
    where `tokenViewID = ""` for root and `string(view.ID)` for non-root.
- For each grain in `liveDTOs` that has no keyring row (grant-only visibility:
  `AllUiViews` merges grants), append a synthetic root view:
  `ViewID/GrainID = dto.ID`, `Title = dto.Title`, `IsRoot = true`,
  `AppID/IconURL` from `tx.GrainAppInfo`, `SessionToken` sealed with empty
  `ViewID`, `SharingScope = "grain"`, and `Permissions` from
  `resolvePermissions(tx, accountID, grainID, n)` where `n` is the cached
  ViewInfo permission count (emit `[]bool{}` on error, not a 500).
- Order: iterate `liveDTOs` (already sorted by grain title then id), emit that
  grain's views with root first, then non-root sorted by title then `ViewID`.
  `Trashed` stays the existing `AllTrashedViews` DTOs; `views` is live only.

### View mutation endpoints (`internal/server/main/shell_bridge_views.go`)

Register in `registerShellBridge` (`shell_bridge.go`):

- `POST /shell/api/views/{id}/rename` — body `{"title": "..."}`.
- `POST /shell/api/views/{id}/drop` — no body.

Shared handler rules:
- `sess, accountID := shellSession(req)` (the guarded shell route wrapper
  already enforces session/CSRF/Origin).
- `id := types.ViewID(mux.Vars(req)["id"])`; empty id → 404 `"no such view"`.
- Begin tx; `view, found, err := tx.AccountKeyring(accountID).View(id)`.
  `!found` (unknown, another account's row, dropped, trashed grain) → 404
  `"no such view"` — do not leak existence. `view.IsRoot` → 400 with the
  `database.ErrCannotRenameRootView` / `database.ErrCannotRemoveRootView`
  message. Re-check live grain access with
  `resolvePermissions(tx, accountID, view.GrainID, n)` where
  `n = max(len(view.Permissions), cached ViewInfo permission count, 1)`;
  `ErrNoAccess` → 403.
- Rename: trim title; empty or >255 bytes → `ErrInvalidTitle` (400). Extract
  the shared validation into a small helper `validateGrainTitle(title string)
  (string, error)` in `viewcontroller.go` and use it from both `renameGrain` and
  this handler. Call `tx.AccountKeyring(accountID).RenameView(id, title)`
  (`ErrCannotRenameRootView`/`ErrNoSuchView` mapped by `shellErrorStatus`:
  400 / 404). Commit. Return `{"viewId": string(id), "title": title}`.
- Drop: call `tx.AccountKeyring(accountID).RemoveView(id)`; then, in the same
  transaction, `remaining, err := tx.CountRefsToObject(view.GrainID,
  view.ObjectID)` (`last := remaining == 0`); commit. After commit:
  `if key := objectIDKey(view.ObjectID); key != "" { s.revokeCapabilities(capFilter{grainID: view.GrainID, objectID: key}) }`
  (M17-16 registry), and if `last`, advisory
  `s.notifyDroppedObject(req.Context(), view.GrainID, view.ObjectID)` (log warn
  on error, like `revokeCapability`). Return `{"ok": true}`. Never touch the
  grain row or container; no trash/delete.
- Add `database.ErrNoSuchView` (404), `database.ErrCannotRenameRootView` (400),
  `database.ErrCannotRemoveRootView` (400) cases to `shellErrorStatus`.

### Opening a saved view (`server.go`)

- Add `viewID string` to `grainSessionKey`; set it to `sess.ViewID` and include
  the view's effective permission bits in `permissionsKey`
  (`"view:"+sess.ViewID+":"+...`) so cached sessions never cross between root and
  view or survive a changed view permission set.
- In `getWebSessionWithOptions`:
  - A powerbox cookie with `sess.ViewID != ""` → `ErrNoAccess`.
  - Keep the trashed and over-quota checks. Then, if `sess.ViewID != ""`, open a
    short read transaction: `view, found, err :=
    tx.AccountKeyring(accountID).View(types.ViewID(sess.ViewID))`; require
    `found && !view.IsRoot && view.GrainID == sess.GrainID &&
    view.ObjectID.IsValid()`, else `ErrNoAccess`. Close the tx.
  - When constructing the session, resolve the live grant via
    `resolvePermissions(tx, accountID, grainID, n)` (`ErrNoAccess` when gone)
    and intersect with `sizePermissions(view.Permissions, n)` when
    `len(view.Permissions) > 0` (empty stored set means the live grant). This
    effective set is what `sessionCtxImpl.perms` receives.
  - Inside the `webSessionThunk`, when `sess.ViewID != ""`: after obtaining
    `mainView` and caching ViewInfo, call
    `fut, rel := mainView.Restore(ctx, func(p grain.MainView_restore_Params) error { return p.SetObjectId(view.ObjectID.ToPtr()) })`,
    `res, err := fut.Struct()`, reject a missing/invalid capability (treat as
    `ErrNoAccess`/error, never panic), take `restored := res.Cap().AddRef()`,
    `defer restored.Release()`, and call `NewSession` on
    `grain.UiView(restored)` in the ordinary browser-session branch instead of
    `mainView`. Release `mainView` after. Request/offer powerbox branches keep
    using `mainView`. `ViewInfo` caching stays on `mainView`.
  - Because the view lookup runs on every request before the `grainSessions`
    cache lookup, dropping the view, revoking the grant or trashing the grain
    makes the next request from an open view iframe fail with 403/410 and
    never returns the cached session.

### JS shell

- `state.js`:
  - `initialShareDialog()` gains `viewId: ""`.
  - `initialState()` gains `views: {}`, `focusedView: ""`, `viewStatus: ""`
    (`focusedGrain` keeps its grain-id meaning).
  - `loadGrains()` passes `views: data.views || []`; add `viewMapFromList`
    keyed by `viewId`, validating `viewId`/`grainId` strings and adding
    `renameInput: ""`. Keep `grainMapFromList` for `grains`/`trashed`.
  - `GrainsLoaded` sets `st.views`, keeps `grainListLoaded`, and calls
    `restoreOpenTabsOn` with visible ids from `st.views`.
  - `openGrainTabOn(st, viewId, path)` keys `openGrains`/`grainDomOrder` by
    `viewId`; the entry stores `viewId`, `grainId` (from `st.views[viewId]` or
    `viewId`), and the existing fields. Focus helpers set
    `focusedView = viewId`, `focusedGrain = grainId`, and route params
    `{id: viewId, path}` (name `"view"` for non-root, `"grain"` for root).
    `closeGrainOn`/`persistOpenTabs`/`restoreOpenTabsOn` use view ids;
    persistence filters against `st.views` keys and stores `{id, path}`
    unchanged.
  - Usage/debug polling stays keyed by tab/view id (`og`), but the fetch URL
    resolves the parent grain id via `st.views[tabId]?.grainId || tabId` and
    focus comparisons use `st.focusedView`.
  - Add `renameView(viewId, title)`: `POST /shell/api/views/<id>/rename` with
    `{title}`, dispatch `ViewRenamed` with the returned title, do **not**
    reload the snapshot (keeps tokens/iframes), return true. Add
    `dropView(viewId)`: `POST /shell/api/views/<id>/drop`; on success dispatch
    `ViewDropped` (delete `st.views[viewId]`, `closeGrainOn(st, viewId)`, set
    `st.viewStatus`), then `await loadGrains()` and return true. Both append
    errors via `AddError` on failure. Register message handlers `RenameView`
    and `DropView`; `ViewRenamed` updates `st.views[viewId].title`, sets
    `st.viewStatus`, and for a root view (or one whose title fell back to the
    grain title) updates the grain title locally too — no snapshot refetch.
    `EditViewTitle` updates `view.renameInput` like `EditGrainTitle`.
  - `GrainRenamed` also updates the root view's title (`st.views[grainId]`).
  - `Navigate`: handle `focus.name === "view"` (open/focus tab keyed by
    `params.id` with `params.path`, start usage); handle `share-grain` params:
    validate `params.viewId` against `st.views` (must exist with matching
    `grainId`), pass it to `openShareDialogOn(st, grainId, viewId)`; when
    leaving `share-grain` reset the dialog as today. `openShareDialogOn` sets
    `dialog.viewId`; grants and permissions stay grain-level
    (`loadGrants(grainId)`, `initShareDialogFromGrain` on `st.grains[grainId]`).
- `router.js`: parse `view/<viewId>[/path]` → `{name:"view", params:{id,
  path}}`; for `share-grain/<grainId>?view=<viewId>` parse the query string
  after the id and include `viewId` in params (empty when absent). Keep
  `grain/`, fixed routes and the unknown-hash fallback unchanged.
- `grains.js`: replace the list data source with sorted `st.views` (sort by
  title then viewId, as `compareGrains` does); render a stable row per view
  with:
  - an icon (`img.app-icon`, `src = view.iconUrl`, `alt=""`, on error add
    `app-icon--missing` and remove `src`; when `iconUrl` is empty render
    `span.app-icon.app-icon--missing`),
  - title link (`#/grain/<grainId>` for root, `#/view/<viewId>` for non-root),
  - state badge and update badge driven by `st.grains[view.grainId]` (existing
    behavior preserved for root),
  - non-root actions: Share link (`#/share-grain/<grainId>?view=<viewId>`) when
    signed in, Rename button that toggles an inline form (input bound via
    `EditViewTitle` to `view.renameInput`, submit dispatches
    `RenameView {viewId, title}` when trimmed non-empty), Drop button with
    `confirmMessage(t("grain.drop_view_confirm", view.title))` dispatching
    `DropView {viewId}`. Accessible labels use `grain.rename_view_for` /
    `grain.drop_view_for` / `grain.share_view_for` with the view title. Root
    rows render no rename/drop/share-view buttons (existing grain menu owns
    those actions).
  - a list-level status line `<p class="grain-list-status" role="status"
    aria-live="polite">` rendering `st.viewStatus`; `t()` messages are set by
    the handlers so tests can assert live feedback.
  - Keep the loading/empty behavior and the trash page unchanged.
- `open_grains.js`: rows keyed by tab/view id; resolve `view = st.views[id]` and
  `grain = st.grains[view.grainId || id]`; link href `#/view/<viewId>` for
  non-root else `#/grain/<grainId>`; title from `view.title` (fallback grain
  title). Iframe URL uses `grain.subdomain` with the view's `sessionToken`
  (fallback `grain.sessionToken`); `updateIframe` active check compares
  `st.focusedView === id` and title uses the view title. Focused menu: root tab
  keeps the existing full menu (share/settings/download/restart/debug/trash/
  update); non-root tab shows Share
  (`#/share-grain/<grainId>?view=<viewId>`), Settings
  (`#/grain-settings/<grainId>`), Debug log (grain-addressed), Rename view
  (input dispatches `RenameView`) and Drop view (confirm + `DropView`);
  download/restart/trash/update are root-only. Close button keeps closing the
  tab only.
- `shell.js`: treat `route.name === "view"` like `"grain"` in `updatePage`
  (placeholder when the tab is open, else the route node/loading placeholder)
  and `currentNavHref` (return `""` as for grain). Sidebar open-tab update
  unchanged otherwise.
- `sharing.js`: `createShareDialogView` reads `dialog.viewId`; when non-empty
  and `st.views[viewId]` belongs to the dialog's grain, render
  `<p class="share-view-scope-note" role="note">t("share.view_grain_scope",
  view.title)</p>` in the dialog (form/link/not-run modes) and include it in
  the render signature so it toggles. Uses the grain title for the dialog
  heading and keeps all grant/token calls on the grain id.
- `style.css`: minimal styles for `.grain-list-item` icon/action layout,
  `.view-actions`, `.view-rename-form`, `.grain-list-status` and
  `.share-view-scope-note` using existing `--sz-*`, `--radius-*` and color
  tokens; keep the 360px narrow layout free of horizontal overflow.
- `internal/browser/intl/locales/en.json`: add the keys
  `grain.rename_view`, `grain.rename_view_for` ("Rename view {0}"),
  `grain.drop_view`, `grain.drop_view_for` ("Drop view {0}"),
  `grain.drop_view_confirm` ("Drop the saved view {0}? The grain and its data
  stay."), `grain.share_view_for` ("Share {0}"),
  `grain.view_renamed` ("Renamed view to {0}."),
  `grain.view_dropped` ("Dropped view {0}.") and
  `share.view_grain_scope` ("Sharing applies to the whole grain, not just this
  saved view."). Run `go generate ./internal/browser/intl/...`.
  `internal/server/embed/jstest/string-allowlist.txt` gets any new JS literal
  the gate reports (class names, attribute names, endpoint fragments).

### Documentation

- `doc/sharing.md`: replace the "per-view sharing is planned for a later step"
  paragraph with the final behaviour: saved views are listed/opened/renamed/
  dropped in the shell grain list; opening a saved view restores that saved
  `UiView`; dropping a view removes only the keyring entry; sharing remains
  grain-level, the share dialog opened from a saved view labels that scope, and
  per-view sharing is a documented limitation.
- `doc/ui-layout-vs-sandstorm.md`: add a short section noting that Tempest's
  grain list lists each saved view as its own row with view actions (and
  sharing from a view stays grain-level and is labeled) while keeping the
  sidebar-only layout; no layout restructure.
- `doc/develop/api-compat.md`: update the compatibility-matrix notes and the
  "Per-view keyring rows" row (now implemented in the shell; per-view sharing
  remains a labeled grain-level limitation), remove the stale "per-view keyring
  row limitations" gap wording, and mention `GrainSession.viewId @5` and the
  shell view endpoints in the platform-API bullets.
- `doc/develop/shell-bridge.md`: document the `views` array fields,
  `POST /shell/api/views/{id}/rename`, `POST /shell/api/views/{id}/drop`, and the
  `#/view/<viewId>` / `#/share-grain/<grainId>?view=<viewId>` shell routes.

## Steps

1. `internal/capnp/cookie.capnp` + `internal/server/session/grain.go`: add
   `GrainSession.viewId @5` / `ViewID`; update `session/grain_test.go` round
   trip; regenerate capnp through the build (`make build`); no migration.
2. `shell_bridge_grains.go`: add `shellViewDTO`, `Views` response field,
   `shellViewDTOs` builder (keyring rows + synthetic grant-only roots, icons,
   permissions, tokens, ordering) and wire `handleShellGrains`.
3. `shell_bridge_views.go` + `shell_bridge.go`: rename/drop handlers and route
   registration; extract/use `validateGrainTitle`; extend `shellErrorStatus`
   mappings; drop revocation + last-ref `MainView.drop` notification.
4. `server.go`: `grainSessionKey.viewID`, view resolution and effective
   permission intersection, restored-`UiView` `NewSession` branch, powerbox
   guard; keep root/powerbox/token paths unchanged.
5. JS shell: `router.js`, `state.js`, `grains.js`, `open_grains.js`,
   `shell.js`, `sharing.js`, `style.css`; add `en.json` keys and regenerate
   intl; update `string-allowlist.txt` as needed.
6. Tests: Go tests in `internal/server/main` (`shell_bridge_grains_test.go` /
   new `shell_bridge_views_test.go`, plus a session test for opening views) and
   JS tests in `internal/server/embed/jstest/grains.test.js`,
   `sharing.test.js`, `router.test.js`, `tabs.test.js`.
7. Docs: `doc/sharing.md`, `doc/ui-layout-vs-sandstorm.md`,
   `doc/develop/api-compat.md`, `doc/develop/shell-bridge.md`.
8. Run the Definition of done, then update this step file's Implementation
   notes and the index in the separate doc commit.

## Tests

Go (`internal/server/main`):
- `TestShellAPIViewsIncludesRootAndNonRoot` — seed an account with a grain
  (package, cached ViewInfo), a non-root keyring view via `Keyring.AddView`
  (or `AttachGrain` + `AddView`), and a grant-only grain for a second account;
  GET `/shell/api/grains`; assert `views` has root (`viewId == grainId`,
  `isRoot: true`, title, `appId`, `iconUrl == "/app-icon/<appId>/grain"`,
  `permissions` non-null, `sharingScope == "grain"`), the non-root view
  (`viewId`, `grainId`, own title, `isRoot: false`, permissions), a synthetic
  root for the grant-only grain, deterministic ordering, and that `grains` /
  `trashed` keep their existing shape; unseal a non-root token and assert
  `ViewID`/`GrainID`, root token `ViewID == ""`.
- `TestShellDropViewKeepsGrainAndRefreshes` — create grain + two views, POST
  drop on one; assert 200, the keyring row is gone, the grain is still live
  and the other view remains, a subsequent GET omits the dropped view, the
  root row is untouched, and the M17-16 revocation path is exercised (register
  a tracked capability keyed by the view's object id and assert it is
  revoked). Also assert root drop/rename → 400, repeated drop → 404, and
  foreign/unknown view ids → 404 without deleting anything.
- `TestShellCannotOpenUnsharedView` — seed Alice's grain with a saved view and
  Bob's account/cookie; seal a `GrainSession` for Bob with Alice's view id
  (and another for a view of a different grain, and one after dropping the
  view) and exercise `getWebSession` / the `/_sandstorm-init` + grain UI path;
  assert 403/`ErrNoAccess` and no session created. Also assert a root cookie
  carrying a view id and a powerbox cookie carrying a view id fail closed.
- `TestShellShareLabelForViewLimitation` — assert non-root `shellViewDTO`
  entries carry `isRoot: false` and `sharingScope: "grain"`; assert
  `#/share-grain/<grainId>?view=<viewId>` remains usable through the existing
  grain grant/token endpoints (no per-view sharing endpoint exists).
- Add `TestShellRenameViewUpdatesTitleOwnOnly` (rename own view reflects in
  `views`, foreign/root refused) if it fits the same fixture; keep the named
  tests above unchanged in spelling.

JS (`internal/server/embed/jstest`):
- `grains.test.js`: renders multiple view rows from a `views` snapshot (root +
  two non-root views of one grain) with icons and per-view titles; root row
  keeps `#/grain/<id>`, state/update badge and no view rename/drop buttons;
  non-root rows offer open (`#/view/<viewId>`), Share link with `?view=`,
  Rename and Drop buttons with accessible labels; dropping confirms, POSTs
  `/shell/api/views/<id>/drop`, removes the row and refetches
  `/shell/api/grains`; renaming POSTs `/rename`, updates the row title/status
  without refetching.
- `sharing.test.js`: share dialog opened with `viewId` shows the
  `share.view_grain_scope` note and still calls the grain-id endpoints; root
  share has no note.
- `router.test.js`: `#/view/<id>[/path]` parsing and
  `#/share-grain/<grainId>?view=<viewId>` params; `tabs.test.js` (or state tab
  tests) persist/restore view-id tabs while old grain-id tabs still restore.

## Legacy import parity

No new database schema or importer mapping beyond M17-17. Imported grains have
only their owner's root keyring row (`isRoot=1`), so the shell shows each as a
root row with no non-root views; `GrainSession.viewId @5` is a cookie/session
field, not a database column.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.
(Environment: JS tests need system/mise Node >= 20; do not prepend the
Sandstorm bundle's Node 14; Go tests needing `spk` need the bundle bin on PATH
for those commands only.)

## Pitfalls

- Dropping a non-root view must remove only the caller's keyring entry and its
  `userkeyring` sturdyRef; never trash, delete or alter the grain or another
  account's views. Root drop/rename must be refused (the root's lifecycle is
  trash/delete/rename-grain).
- Re-check account + live grain access on every view action and on every view
  session request; a hidden/foreign/dropped/trashed view id must return 404 on
  shell endpoints and 403 on the grain UI path, never leak existence.
- Never expose a view the caller cannot open: validate `viewId` in the share
  route against `st.views` and the grain, and reject mismatched cookie
  `grainId`/`ViewID` or invalid/root `ObjectID`.
- Keep `#/grain/<id>`, existing `grains`/`trashed` fields, root session tokens
  (`ViewID == ""`), and old stored tab ids working; root view id == grain id.
- Do not rewrite the tab router or persist a different JSON shape; tab
  persistence keeps `{id, path}` and validates ids with the existing
  `validGrainID` (view ids are 22-char base64url). Visible-tab filtering uses
  `st.views`, not `st.grains`.
- Do not change the sharing endpoints or grant/token storage; sharing stays
  grain-level and must be labeled clearly in the dialog and docs. Do not let a
  root session accidentally restore a view or a powerbox session carry a
  viewId.
- Do not put keyring SQL in the shell handlers; use M17-17 `ViewsForAccount`,
  `View`, `RenameView`, `RemoveView`, `CountRefsToObject`.
- A view drop must revoke M17-16 tracked capabilities for the object id and
  notify `MainView.drop` only when `CountRefsToObject` reaches zero inside the
  same transaction; a failed advisory drop notification must not undo the
  committed row delete.
- Shell renames stay reload-free (local title update, no `/shell/api/grains`
  refetch); drops refresh the snapshot like other lifecycle mutations. Any new
  JS string literal needs an `en.json` key (or an allowlist entry for
  non-i18n tokens) or `TestJSNoHardcodedStrings` fails.
- Do not touch `doc/plan-steps/` in the code commit; plan/index updates belong
  in the separate doc commit.

## Implementation notes

Implemented. `internal/capnp/cookie.capnp` appends `GrainSession.viewId @5`
(`internal/server/session/grain.go` gains `ViewID string` with the `capnp:"viewId"`
tag; existing cookies unseal with an empty ViewID).

`GET /shell/api/grains` now also returns `views []shellViewDTO`
(`internal/server/main/shell_bridge_grains.go`): `shellViewDTOs` builds one root
row per live grain plus saved views from `Keyring.ViewsForAccount`, with
`appId`/`iconUrl` (`/app-icon/<appId-or-packageId>/grain`) from
`tx.GrainAppInfo`, non-nil permissions, `sharingScope: "grain"`, and freshly
sealed per-view `GrainSession` tokens (root token ViewID empty, saved token ViewID
== keyring view id). Order is live grain order (title then grain id), root first,
then saved views by title then view id.

`internal/server/main/shell_bridge_views.go` adds `POST /shell/api/views/{id}/rename`
and `POST /shell/api/views/{id}/drop` (routes in `shell_bridge.go`):
`authorizeShellView` resolves the view in the caller's keyring and re-checks live
grain access (unknown/foreign/dropped 404, root 400 with
`ErrCannotRenameRootView`/`ErrCannotRemoveRootView`, lost grant 403). Rename uses
the shared `validateGrainTitle` helper extracted in `viewcontroller.go` and
answers `{"viewId","title"}` without touching the grain/container. Drop calls
`Keyring.RemoveView` and `CountRefsToObject` in the same transaction, then
revokes M17-16 tracked capabilities for the object id and, only when the count
is zero, calls `notifyDroppedObject` after commit (warning logged on failure, the
delete stays committed). `shellErrorStatus` maps the three new view sentinel
errors.

`internal/server/main/server.go` adds `grainSessionKey.viewID`, the
`viewForWebSession` lookup (before the session cache, so a dropped view/grant
fails closed on the next request), the view cache-key suffix
`view:<viewId>:<stored-perms-or-live>:<grant digest>`, effective-permission
intersection (empty stored set = live grant), a powerbox-plus-ViewID refusal, and
a restore branch inside the web-session thunk: `MainView.restore(objectId)` is
called and `newSession()` runs on the restored `UiView` instead of `MainView`
(permission failures / missing capability map to `ErrNoAccess` 403 and log a
warning).

JS shell: `router.js` parses `#/view/<viewId>[/path]` and
`#/share-grain/<grainId>?view=<viewId>`; `state.js` adds `views`,
`focusedView`, `viewStatus`, view-keyed tabs (`openGrainTabOn` stores `viewId` and
`grainId`), `renameView`/`dropView`, `EditViewTitle`/`ViewRenamed`/`ViewDropped`/
`RenameView`/`DropView`, share dialog `viewId` validation, and grain-id-resolved
API calls (`tabGrainId`). `grains.js` renders one row per view (icon, title link,
state/update badge, Share/Rename/Drop actions for non-root, inline rename form,
`role="status"` live line); `open_grains.js` uses per-view session tokens in the
iframe, view-keyed focus/menu (root menu unchanged, non-root shows Share,
Settings, Debug log, Drop view and a rename form); `shell.js` handles `view` like
`grain`; `sharing.js` shows the `share.view_grain_scope` note when
`dialog.viewId` belongs to the grain; `style.css` adds the row/action/form/status
and note styles. New `en.json` keys were added and `go generate
./internal/browser/intl/...` run; `jstest/string-allowlist.txt` has the M17-18
non-UI literals.

Deviations (all deliberate):
1. A synthetic root view is emitted whenever a live grain has no root keyring
   row (not only when it has no keyring rows at all), so a grain visible through
   a grant plus saved-view rows still has a root row.
2. `restore` failures and missing restored capabilities are reported as
   `ErrNoAccess` (403) with a logged warning; a restored capability is
   `AddRef`'d before the RPC results message is released.
3. `GrainsLoaded` synthesizes a root view for any live grain missing from a
   payload without `views` (kept old fixtures/sessions working), and tab
   persistence/filtering uses `st.views` with a legacy `st.grains` fallback.
4. The non-root open-tab menu shows Share, Settings, Debug log, Drop view and the
   rename form (root-only download/restart/trash/update are omitted); its
   rename form is always visible rather than hidden behind a toggle.
5. `validateGrainTitle` was extracted in `viewcontroller.go` and shared by
   `renameGrain` and the view rename handler.

Tests: Go (`internal/server/main`) `TestShellAPIViewsIncludesRootAndNonRoot`,
`TestShellDropViewKeepsGrainAndRefreshes`, `TestShellCannotOpenUnsharedView`,
`TestShellOpenSavedViewRestoresCapability`,
`TestShellShareLabelForViewLimitation`,
`TestShellRenameViewUpdatesTitleOwnOnly`; session round-trip covers `ViewID`.
JS: new view-row/rename/drop test in `grains.test.js`, saved-view share scope
test in `sharing.test.js`, router view/share-query cases, tab restore with
view-id and grain-id tabs in `open_grains.test.js`, view-id tab round-trip in
`tabs.test.js`. RED proven by three mutations (drop revocation, views payload,
restored-view NewSession); removing the `IsRoot` check in `viewForWebSession` is
masked by the invalid-ObjectID check (root rows have no object id). No database
schema change, so no importer mapping; next free migration version stays **26**.
`make build`, `./scripts/run-tests.sh`, `./scripts/run-js-tests.sh`,
`go generate ./internal/browser/intl/...` and `./scripts/doc-check.sh` pass.
