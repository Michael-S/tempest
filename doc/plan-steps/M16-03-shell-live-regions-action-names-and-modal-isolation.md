# M16-03 - Announce status and errors, name row actions and isolate modal background

Milestone: M16 - Accessibility audit fixes
Plan item: M16.3 (accessibility review findings 5, 7 and 11)
Depends on: M16-02
Blocks: M16-06
Size: one day
Status: implemented

## Context

Accessibility review of the shell at commit `763b228`. Error and success
messages are plain `<div>`/`<p>` elements with no live-region roles, several
lists render repeated buttons all named "Revoke"/"Remove"/"Publish"/
"Unpublish", and a modal leaves the rest of the page reachable in screen
reader browse mode. Line numbers are as of commit `763b228`.

Errors and status notices today:

- Global errors: `shell/views/shell.js:455-471` `updateErrors` removes and
  recreates `.error-notice` divs on every render and appends them to `root`
  (outside the main landmark after `M16-01`).
- `shell/views/account.js:136-138` sessions error notice and `224-227`
  profile error notice (plain divs); `227` `savedNode` is
  `.account-profile__saved` with no role (rendered at `422-423`).
- `shell/views/apitokens.js:160-162` error notice; `169-181` show-once token
  box (`shownBox`), `copyNow` paragraph, token code and dismiss button have no
  status role; loading is a bare text node `loadingText` at line 164.
- `shell/views/market.js:373-376`: `offlineNotice` paragraph and
  `errorNotice` div have no roles.
- `shell/views/apps.js`: per-package uninstall errors
  `.error-notice.app-uninstall-error` at line 232 and app warnings
  `.error-notice.app-warning` at line 329 have no role; `loading` `<p>` at
  line 252 has no role.
- `shell/views/grains.js:165` grain-list loading `<p>` and line 291
  trash-loading `<p>` have no role; `sharing.js:61` share-people loading `<p>`
  has no role.
- `shell/views/published.js:93` loading text node; `account.js:146` and
  `222` loading text nodes; `shell/views/shell.js:191` `loadingNode` div.
- Only `grain_panels.js:673` already uses `role="alert"` on
  `.grain-settings__error`; `notifications.js:46` already uses
  `role="status"` for the ongoing-notification strip (do not change it).

Repeated action controls today:

- `account.js:116-127`: per-session `<button class="account-session__revoke">`
  with visible text `t("common.revoke")` only; row data has
  `sess.idPrefix`/`sess.userAgent`.
- `apitokens.js:140-144`: per-token `<button class="api-tokens__revoke">`
  "Revoke"; row object `tok` has `label`, `hashPrefix`, `id`.
- `sharing.js:116-120`: per-person `<button class="share-people__remove">`
  "Remove"; row object has `row.label`; shared-link revoke at
  `sharing.js:641-645` has `note`, `created`, `title` in scope around
  lines 624-640.
- `published.js:46-54` unpublish and `72-83` publish buttons; the row function
  has `title` at line 24.
- `apps.js:211-215`: per-version uninstall button `apps.uninstall_version`
  ("Uninstall version X"); `title` is in scope in `makeAppCard` (line 104)
  and `versionText(pkg.version)` is the version text.
- `grain_panels.js:547-552` is the correct existing pattern:
  `aria-label` is `t("capabilities.revoke_aria", label)`.

Modal focus code:

- `shell/a11y.js:226-278` `syncModalFocus(doc, key)` opens a
  `FocusTrap` when `modalKey(st)` becomes non-empty, focuses the first
  focusable control, and restores the trigger on close. It moves focus inside
  the dialog and traps Tab, but does not hide or inert background content.
- Modals are `.modal-dialog` nodes: the share dialog is rendered as the route
  page node inside `.shell-page` (`sharing.js:420-431`), while powerbox
  offer/picker dialogs are appended directly to `root` (`powerbox.js:295-319`).
  The sidebar is a sibling branch of the page area, so an inert pass must walk
  up from the modal to `document.body`, marking every sibling of each ancestor
  on the path (never the modal itself or its ancestors).
- `dom_stub.js` supports `setAttribute`/`removeAttribute`/`hasAttribute` and
  `focus()`/`activeElement`; existing modal tests are in
  `a11y.test.js:58-112` and `a11y_gate.test.js:79-143`.
- Allowlist: `"alert"` and `"status"` already exist in
  `string-allowlist.txt`; `"inert"` does not. Add any new literal the gate
  reports (see R6).

## Goal

Errors are announced once when they appear, success/copy/loading feedback is
exposed through polite status regions, every repeated row action has a
row-specific accessible name, and opening a dialog makes the rest of the page
inert until the dialog closes, restoring the background state afterwards.

## Requirements

R1. Global shell errors (`shell/views/shell.js`):
   - Create each `.error-notice` with `role: "alert"`.
   - Reconcile errors instead of recreating the same nodes on every render:
     compute a signature of `(st.errors || []).map(entry => messageString)`;
     if it equals the previous signature, leave the existing nodes in place;
     if it changed, remove old notice nodes and append the new ones. When the
     list becomes empty remove all notices.
   - Append error notice nodes to the main content container (`content`), not
     `root`; they then sit inside the `<main>` landmark added by `M16-01`.
     Existing tests query `root.querySelectorAll(".error-notice")` and keep
     working because `root` contains `content`.

R2. View error and success notices:
   - `account.js`: give both `errorNotice` elements `role: "alert"`; give
     `savedNode` (`class: "account-profile__saved"`) `role: "status"`.
   - `apitokens.js`: give `errorNotice` `role: "alert"`; give `copyNow` (or
     the `shownBox` container if you prefer a single region — do not put the
     dismiss button inside a `role="status"` region) a `role: "status"` so the
     "Copy this token now" notice and token reveal are announced. Keep the
     token code selectable/readable.
   - `market.js`: give `offlineNotice` `role: "status"` and `errorNotice`
     `role: "alert"`.
   - `apps.js`: give `.app-uninstall-error` and `.app-warning` notices
     `role: "alert"`.
   - Leave `grain_panels.js:673` and `notifications.js:46` as they are.

R3. Loading announcements:
   - `shell.js` `loadingNode` (line 191): add `role: "status"`.
   - `apps.js` `loading` `<p>`: `role: "status"`.
   - `grains.js` grain-list and trash loading `<p>`s: `role: "status"`.
   - `sharing.js:61` share-people loading `<p>`: `role: "status"`.
   - Convert the bare text-node loading placeholders to element nodes with
     `role="status"`: `account.js` sessions and profile `loadingText`
     (`doc.createTextNode("")` at lines 146 and 222), `apitokens.js`
     `loadingText` (line 164), and `published.js` `loadingText` (line 93).
     Create them as `el("p", { class: "<existing or new class>", role: "status" })`
     and keep `setText`/`replaceChildren`/`syncChildren` usage and visible
     text identical. Update any test that used node identity/tag or text-node
     assumptions.

R4. Row-action accessible names (keep visible text unchanged; add
   `aria-label`):
   - `account.js` session revoke:
     `aria-label = t("sessions.revoke_label", String(sess.idPrefix ?? ""))`.
   - `apitokens.js` token revoke:
     `aria-label = t("apitokens.revoke_label", String(tok.label ?? "") || String(tok.hashPrefix ?? ""))`.
   - `sharing.js` person remove:
     `aria-label = t("share.remove_label", row.label)`.
   - `sharing.js` shared-link revoke:
     `aria-label = t("share.revoke_link_label", note, created)`.
   - `published.js` unpublish/publish:
     `aria-label = t("publish.unpublish_label", title)` and
     `t("publish.publish_label", title)`.
   - `apps.js` uninstall button:
     `aria-label = t("apps.uninstall_app_version", title, versionText(pkg.version))`.
   - Do not add `aria-label` where the visible text already contains the
     disambiguating version/name (e.g. existing capability rows, update
     badges); leave those as they are.

R5. Modal background isolation (`shell/a11y.js`):
   - Add `export function applyBackgroundInert(modal, active, doc = globalThis.document)`
     (or an internal helper plus test-visible export) that:
     - when `active` is true, walks from `modal` up through ancestors until
       `doc.body` (or `doc.documentElement`); for each parent, marks every
       element child except the child on the path to the modal with the
       `inert` attribute if it did not already have it, recording the nodes it
       marked in a module-level/WeakMap set so restore does not remove an
       already-present `inert` from unrelated code;
     - when `active` is false, removes `inert` only from nodes this helper
       marked.
     Use `setAttribute("inert", "")` / `removeAttribute("inert")` with guards
     for stub or minimal nodes. Do not mark the modal, its ancestors, or
     `script`/`style`/`link`/`meta` nodes (skip if desired; harmless either
     way, but do not remove authored `inert` attributes).
   - Call the helper from `syncModalFocus`: after opening/focusing the topmost
     modal apply inert; when the modal key changes or closes, restore the
     previous nodes first, then apply for the new topmost modal if one is
     open. Ensure `nextKey === ""` restores even when the trigger was already
     disconnected (restore is independent of focus restore).

R6. Catalog and allowlist:
   - Add these keys with English values:
     - `sessions.revoke_label` = `"Revoke session {0}"`
     - `apitokens.revoke_label` = `"Revoke token {0}"`
     - `share.remove_label` = `"Remove {0}"`
     - `share.revoke_link_label` = `"Revoke link {0} ({1})"`
     - `publish.unpublish_label` = `"Unpublish {0}"`
     - `publish.publish_label` = `"Publish {0}"`
     - `apps.uninstall_app_version` = `"Uninstall {0} version {1}"`
   - Run `go generate ./internal/browser/intl/...`, fill values if inserted
     empty, and run `go run ./internal/browser/intl/cmd/intlgen -root . -check`.
   - Add `"inert"` and any other newly used non-UI literal to
     `string-allowlist.txt` under the matching group (never UI text).

R7. Tests:
   - `shell_view.test.js`: error notice has `role="alert"`; re-rendering with
     the same errors keeps the same notice node (identity preserved) and
     changing/clearing errors updates/removes it; errors are inside the
     `main` element.
   - `account_pages.test.js`: session profile/session error notices have
     `role="alert"`, `.account-profile__saved` has `role="status"`, loading
     placeholders are elements with `role="status"`, and revoke button has
     `aria-label` containing the session id prefix.
   - `account_tokens_pages.test.js`: api-token error notice `role="alert"`,
     show-once/copy notice status role, revoke `aria-label` includes token
     label/hash prefix.
   - `market.test.js`: error notice `role="alert"`, offline notice
     `role="status"`.
   - `apps.test.js`: loading `p` role status, warning/uninstall error alerts,
     uninstall `aria-label` includes app title and version.
   - `sharing.test.js`: people remove `aria-label` includes person label;
     shared-link revoke `aria-label` includes note and created date; share
     people loading role status.
   - `published.test.js` (or the existing published tests in
     `account_tokens_pages.test.js` — check the jstest tree): publish/unpublish
     `aria-label` includes grain title; loading placeholder is an element with
     `role="status"`.
   - `a11y.test.js` or `a11y_gate.test.js`: a DOM-stub modal test with a
     background button/sibling asserts the sibling gets `inert` when the modal
     opens and loses it when closed; an already-`inert` background node keeps
     its attribute after restore.
   - `grains.test.js`: grain/trash loading elements have `role="status"`.
   - Existing tests that assert exact child arrays/text nodes for
     account/published/apitokens loading are updated to the new `<p role="status">`
     element.

## Design

Global error reconciliation:

```js
let errorSig = "";
let errorNodes = [];

function updateErrors(st) {
  const texts = (st.errors || []).map((entry) => {
    if (entry && typeof entry.message === "string") {
      return entry.message;
    }
    return String(entry === null || entry === undefined ? "" : entry);
  });
  const sig = JSON.stringify(texts);
  if (sig === errorSig) {
    return;
  }
  errorSig = sig;
  for (const node of errorNodes) {
    if (node.parentNode) {
      node.parentNode.removeChild(node);
    }
  }
  errorNodes = texts.map((text) =>
    el("div", { class: "error-notice", role: "alert" }, text)
  );
  for (const node of errorNodes) {
    content.appendChild(node);
  }
}
```

`content` is the `<main class="main-ui__content">` node created in the shell
view (R1). This also means `updateErrors` no longer appends to `root`; imports
`el` are already present in `shell.js`.

Modal inert walk:

```js
let lastInert = [];

export function applyBackgroundInert(modal, active, doc = globalThis.document) {
  if (!doc || !modal) {
    return;
  }
  if (!active) {
    for (const node of lastInert) {
      if (node && typeof node.removeAttribute === "function") {
        node.removeAttribute("inert");
      }
    }
    lastInert = [];
    return;
  }
  // If switching direct from one modal to another, restore first outside.
  const marked = [];
  let child = modal;
  let parent = modal.parentNode;
  while (parent && parent !== doc.body && parent !== doc.documentElement) {
    if (parent.children && typeof parent.children.length === "number") {
      for (const sibling of Array.from(parent.children)) {
        if (sibling === child) {
          continue;
        }
        if (!sibling || typeof sibling.setAttribute !== "function") {
          continue;
        }
        if (sibling.hasAttribute && sibling.hasAttribute("inert")) {
          continue;
        }
        sibling.setAttribute("inert", "");
        marked.push(sibling);
      }
    }
    child = parent;
    parent = parent.parentNode;
  }
  lastInert = marked;
}
```

Note: the DOM stub exposes `children` as an array; use `Array.from` guarded
for real DOM collections and stub arrays. Restore before applying a new modal
in `syncModalFocus` so switching dialogs does not leak `inert` onto nodes that
became active. Keep the existing focus trap/focus restore behavior unchanged.

Row labels use the existing `t(key, ...args)` helper; new keys are in R6.
Make sure button setup happens after `t` is available (`createSessionRow` and
`createAPITokenRow` receive `t`; sharing/published setup is inside `update`
closures where `t` exists; `apps.js` uses the `t` from `ctx`).

## Steps

1. Edit `shell/views/shell.js`: error roles + reconciliation into content,
   loadingNode role status.
2. Edit `account.js`, `apitokens.js`, `market.js`, `apps.js`, `grains.js`,
   `sharing.js`, `published.js` for roles, loading elements and row-action
   `aria-label`s.
3. Edit `shell/a11y.js`: add background inert helper and wire it into
   `syncModalFocus`.
4. Add catalog keys and allowlist entries (R6); regenerate/check intl.
5. Add/extend JS tests (R7); run the Definition of done.
6. Commit `M16-03: live regions, action names and modal isolation` on
   `step/M16-03-live-regions-action-names-modal`, flip the `M16-03` Progress
   row, merge to `main`.

## Tests

- `shell_view.test.js`: global error live region role, node preservation on
  unchanged errors, clearing removes notices, notices inside `<main>`.
- View tests named in R7 for error/success/loading roles and row-action
  `aria-label`s.
- `a11y.test.js` / `a11y_gate.test.js`: background `inert` applied on modal
  open and removed on close, preserving pre-existing `inert`.
- Full `./scripts/run-js-tests.sh` suite and Go intl gates pass.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `go generate ./internal/browser/intl/...` produces no diff and
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `go test ./internal/browser/intl/... -count=1` passes.
- `./scripts/run-js-tests.sh` passes (Node >= 20; do not prepend the Sandstorm
  bundle's Node 14 directory to `PATH`).
- `go test ./internal/server/embed -count=1` passes.
- `./scripts/doc-check.sh` passes.
- `make check` passes (modern Node and `spk` on `PATH` per the index
  Environment; background with `GOFLAGS=-timeout=30m` if slow).
- Commit `M16-03: live regions, action names and modal isolation` on
  `step/M16-03-live-regions-action-names-modal`, flip the Progress row, merge
  to `main`.
- No schema change, no legacy import parity mapping.

## Pitfalls

- Recreating `role="alert"` nodes on every render re-announces the same error
  on every polling tick and keystroke. The signature guard in R1 is required.
- Do not put interactive controls (the dismiss button, links) inside a
  `role="status"` or `role="alert"` live region; keep the status role on the
  text-only notice/paragraph.
- Appending errors to `root` in the current code is what put them outside the
  landmark; append to `content` (the `<main>`). Existing tests that use
  `root.querySelectorAll(".error-notice")` still pass.
- Converting text-node loading placeholders to elements changes the node
  types in `syncChildren`/`replaceChildren` lists; update any test that
  asserted text-node identity (search `loadingText` and exact children arrays
  in `jstest/`).
- `t` must be in scope where `aria-label`s are computed. `createSessionRow`
  and `createAPITokenRow` take `t` as an argument; `published.js` has `t` from
  `ctx` inside `update`; `sharing.js` has `t` in the shared-link `update`;
  `apps.js` computes the title inside `makeAppCard` where `ctx.t` is
  available (`const t = ctx.t;`).
- In `syncModalFocus`, restore the previous inert state before marking the new
  topmost modal, and do not mark the modal or its ancestor chain. Do not remove
  an `inert` attribute that was already present before this helper ran.
- `dom_stub` may not define `children` as an iterable for every node; guard
  with `Array.from(node.children || [])` before iterating. Use
  `setAttribute`/`removeAttribute` rather than a `.inert` boolean property.
- Existing tests assert node counts/visible text of error notices; preserve
  the visible message text exactly (do not prefix with an icon or extra
  words).
- `"inert"` is a new literal; add it to the string allowlist, not a catalog
  key (it is not UI text). Do not hardcode the new aria-label text; use the
  R6 catalog keys.

## Implementation notes

Implemented on `step/M16-03-live-regions-action-names-modal`.

Changed files and post-step map:

- `internal/server/embed/shell/views/shell.js`: `loadingNode` carries
  `role="status"` (`shell.js:202`). `updateErrors` (`shell.js:518`) builds a
  JSON signature of the error texts, returns early when `sig === errorSig`
  (`shell.js:526`), removes the previous nodes, and appends new
  `div.error-notice[role="alert"]` nodes to `content` (inside `<main>`) rather
  than `root`.
- `internal/server/embed/shell/views/account.js`: session/profile
  `errorNotice`s are `role="alert"`; `account-profile__saved` is `role="status"`
  (`account.js:232`); both loading placeholders are `<p role="status">`
  (`account.js:151`, `account.js:226`); the session revoke button gets
  `aria-label` from `sessions.revoke_label` with `idPrefix` (`account.js:121`).
  The now-unused `doc` local in `createProfileView` was removed.
- `internal/server/embed/shell/views/apitokens.js`: error notice `role="alert"`;
  loading placeholder is `<p role="status">` (`apitokens.js:172`); `copyNow` and
  the token `<code>` are `role="status"` (the dismiss button stays outside both
  live regions); token revoke `aria-label` uses `apitokens.revoke_label` with
  the label or hash prefix.
- `internal/server/embed/shell/views/market.js`: `offlineNotice` `role="status"`,
  `errorNotice` `role="alert"`.
- `internal/server/embed/shell/views/apps.js`: loading `<p>` `role="status"`,
  `.app-warning` and `.app-uninstall-error` `role="alert"`, uninstall button
  `aria-label` from `apps.uninstall_app_version` (app title + version text).
- `internal/server/embed/shell/views/grains.js`: grain-list and trash loading
  `<p>` elements `role="status"`.
- `internal/server/embed/shell/views/sharing.js`: share-people loading `<p>`
  `role="status"`, person remove `aria-label` from `share.remove_label`, shared
  link revoke `aria-label` from `share.revoke_link_label` with note and created
  date.
- `internal/server/embed/shell/views/published.js`: loading placeholder is
  `<p role="status">` (`published.js:101`); publish/unpublish buttons get
  `publish.publish_label`/`publish.unpublish_label` with the grain title.
- `internal/server/embed/shell/a11y.js`: new exported
  `applyBackgroundInert(modal, active, doc)` (`a11y.js:226`) walks from the
  modal up to `doc.body`/`doc.documentElement`, marks every sibling off the path
  `inert` while skipping siblings that already had `inert`, and records only the
  nodes it marked. `syncModalFocus` (`a11y.js:275`) restores the previous
  background first (`a11y.js:290`, including close and modal-to-modal switches)
  and applies inert for the new topmost modal (`a11y.js:317`). Restore is
  independent of focus restoration.
- `internal/browser/intl/locales/en.json`: seven keys added
  (`sessions.revoke_label`, `apitokens.revoke_label`, `share.remove_label`,
  `share.revoke_link_label`, `publish.unpublish_label`, `publish.publish_label`,
  `apps.uninstall_app_version`); `go generate ./internal/browser/intl/...`
  produced no extra diff and `intlgen -check` passes.
- `internal/server/embed/jstest/string-allowlist.txt`: `"inert"` added to the
  DOM attributes group.

Tests added/extended:

- `shell_view.test.js`: new test for alert role, node identity on unchanged
  errors, replacement on changed errors, removal on clear, notices inside
  `<main>`, and `.shell-loading` status role.
- `account_pages.test.js`: new test for session/profile error alerts, loading
  `<p role="status">` elements, saved status role, and session revoke
  `aria-label`.
- `account_tokens_pages.test.js`: token list revoke `aria-label` assertions,
  show-once `copyNow`/token status roles, api-token error alert role, published
  publish/unpublish `aria-label`s and published loading status element.
- `apps.test.js`: loading status role, warning/uninstall error alert roles,
  uninstall `aria-label`s with title and version.
- `market.test.js`: offline notice status role and error notice alert role.
- `sharing.test.js`: people loading status role, remove `aria-label`s and
  shared-link revoke `aria-label`s with note/created date.
- `grains.test.js`: grain-list and trash loading status roles.
- `a11y_gate.test.js`: new test opening/closing a modal marks background
  siblings `inert`, preserves a pre-existing authored `inert`, and leaves the
  modal and ancestors untouched.

RED proof: four temporary mutations were run and restored from backups —
disabling the `errorSig` guard in `shell.js`, removing the
`applyBackgroundInert(modal, true, doc)` call in `a11y.js`, removing the
session revoke `aria-label` in `account.js`, and removing the shared-link
revoke `aria-label` in `sharing.js`; each made its named JS test fail.

DoD: `go generate ./internal/browser/intl/...` (no extra diff beyond the
committed keys), `intlgen -check`, `go test ./internal/browser/intl/... -count=1`,
`./scripts/run-js-tests.sh` (163 pass), `go test ./internal/server/embed -count=1`,
`./scripts/doc-check.sh` and `GOFLAGS=-timeout=30m make check` pass. No
database or `.capnp` schema change, so the legacy importer and `M7-05a` parity
table are untouched. No design questions or blockers came up. **`M16-04` is
implemented; `M16-05` is implemented and `M16-06` is next in plan order.**
