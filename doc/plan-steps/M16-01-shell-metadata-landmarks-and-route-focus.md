# M16-01 - Shell document metadata, landmarks and route focus

Milestone: M16 - Accessibility audit fixes
Plan item: M16.1 (accessibility review finding 1, 2 and 4)
Depends on: M12-20, M12-22
Blocks: M16-02, M16-04, M16-05
Size: one day
Status: implemented

## Context

Accessibility review of the JavaScript shell at commit `763b228` (2026-12-23),
checked against source plus an axe-core 4.10.2 run on a live instance. Every
shell route reported `html-has-lang` (serious), `landmark-one-main`,
`landmark-unique` and `region` (moderate). Line numbers below are as of commit
`763b228`.

- `internal/server/embed/index.html:1-9` is the served shell document (served
  by `internal/server/main/server.go:952-975`; `TestShellIndexServesJSDocument`
  in `internal/server/main/shell_index_test.go:17-34` reads
  `embed.Content.ReadFile("index.html")`). It is `<html>` with no `lang`, has
  no `<meta name="viewport">`, and `<title>Tempest</title>`.
- `internal/server/embed/shell/views/shell.js:106-185` builds the shell DOM:
  - sidebar is `el("div", { class: "main-ui__sidebar" })` (line 114);
  - the brand heading `h1` and `nav-toggle` live in a plain
    `.main-ui__sidebar-header` div (lines 115-126);
  - `topNav` (`el("nav")`, line 132) and `activeNav` (`el("nav")`, line 152)
    are unlabeled `<nav>` landmarks, and the `h1`/`h2` sit outside any
    landmark;
  - content is `el("div", { class: "main-ui__content" })` (line 165), with the
    page area as `el("div", { class: "shell-page" })` (line 176); there is no
    `<main>` and no skip link.
- The narrow-layout menu button is created at `shell.js:118-124`; `update()`
  sets its visible text to `t("nav.menu")` (`"Menu"`, line 490) and then sets
  `aria-label` to `t("nav.toggle_label")` (`"Toggle navigation"`, line 491).
  The computed accessible name does not contain the visible label, which
  fails WCAG 2.5.3 Label in Name (confirmed live: accessible name
  `"Toggle navigation"`, visible text `"Menu"`).
- `pageTitle(st, t)` (`shell.js:28-66`) maps every route to a translated title
  and `update()` assigns `doc.title` at `shell.js:513-520`. Route changes do
  not set `<html lang>`, do not announce the new page, and do not move focus.
  `st.locale` is the active locale (tests set `state.locale = "en"`; see
  `internal/server/embed/jstest/shell_view.test.js:30`).
- Page headings: `createAppsView` (`internal/server/embed/shell/views/apps.js:245-300`)
  and `createGrainListView`
  (`internal/server/embed/shell/views/grains.js:163-239`) render no heading at
  all (axe's `region` rule flagged `.shell-page` on those routes). Other views
  create an `h2` header (e.g. `market.js:367`, `grains.js:290`,
  `activity.js:93`, `account.js:134`).
- Stylesheet: base elements and the focus ring are at
  `internal/server/embed/style.css:210-243`; shell layout selectors
  `.main-ui`, `.main-ui__content`, `.main-ui__sidebar` are at `style.css:420-460`;
  the `max-width: 640px` responsive block is at `style.css:1433-1537`.
  `contrast_test.go` parses only `:root` color variables; this step adds no
  palette tokens. There is no `.visually-hidden` or `.skip-link` class today.
- `internal/server/embed/jstest/dom_stub.js:296-323` sets
  `doc.documentElement = doc.body` (so tests see the body element as
  `documentElement`), supports `setAttribute`/`getAttribute`/`hasAttribute`
  and simple descendant/attribute selectors, and does not synthesize form
  submission on `button.click()`.
- The existing shell view test is
  `internal/server/embed/jstest/shell_view.test.js`; the index test is
  `internal/server/main/shell_index_test.go`.
- New JS string literals fail `TestJSNoHardcodedStrings`
  (`internal/browser/intl`) unless they are catalog keys or listed in
  `internal/server/embed/jstest/string-allowlist.txt`. Current allowlist lacks
  `"id"`, `"main"`, `"aside"`, `"aria-live"`, `"polite"`, `"skip-link"` and
  `"visually-hidden"` (add what the implementation actually uses, in the
  matching commented groups).

## Goal

The shell document declares its language and viewport, the shell exposes one
`<main>` landmark, a labelled primary navigation and a labelled open-grain
navigation, a working skip link, and a consistent page heading on the Apps and
Grains pages. The narrow-layout Menu button is named by its visible text.
Route changes update `<html lang>` from the active locale and announce the new
page title through a polite live region without stealing focus on unrelated
re-renders.

## Requirements

R1. `internal/server/embed/index.html`: change the root element to
   `<html lang="en">` and add
   `<meta name="viewport" content="width=device-width, initial-scale=1">` in
   `<head>` before the stylesheet link. Keep the existing stylesheet link,
   module script and title untouched.

R2. Landmarks and skip link in `shell/views/shell.js`:
   - Give the sidebar element `<aside class="main-ui__sidebar">` (keep the
     existing class name; `aside` is a landmark and fixes the axe `region`
     complaint about the `h1`/`h2`). Keep `.main-ui__sidebar-header` as is.
   - Give the content element `<main id="main" class="main-ui__content">`
     (keep the class name so all CSS and the grain-frame host lookup keep
     working). Keep `.shell-page` inside it.
   - Label the two primary `<nav>` landmarks: `topNav` gets `aria-label`
     `t("nav.primary")`, `activeNav` gets `aria-label`
     `t("nav.active_grains")`. The translator `t` is only available inside
     `update()` (`st.l10n.t`), so create the navs as plain `el("nav")` and
     set their `aria-label`s with `setAttr` in `update()` every render.
   - Label the other shell `<nav>` landmarks so they satisfy
     `landmark-unique`:
     - `grains.js` `createGrainListView` creates `const nav = el("nav");` at
       line 166 for the grain list; in its `update()` set `aria-label` to
       `t("nav.grains")` (using `ctx.t`/`t` there; `createGrainListView` has
       no translator at construction time).
     - `open_grains.js` `makeOpenGrainRow` creates `const menuNav =
       el("nav", null, menuList);` at line 67; in `updateOpenGrainRow` (where
       `title`/`id`/`t` are available) set `aria-label` to
       `t("nav.grain_actions", title !== "" ? title : id)` so each open-grain
       menu's nav has a unique name.
   - Insert a skip link as the first focusable element in `root`, before
     `.main-ui`: create `const skipLink = el("a", { class: "skip-link",
     href: "#main" });` and in `update()` set its text with
     `setText(skipLink, t("nav.skip_to_main"))`. It must be the first element
     the browser reaches with Tab.

R3. Route focus, document language and route announcements in
   `shell/views/shell.js`:
   - In `update()` where `doc.title` is set (`shell.js:513-520`), also set the
     document element's `lang` attribute from the current locale:
     `setAttr(doc.documentElement, "lang", String(st.locale || "en"))`. Use
     `setAttr` (not `.lang =`) so the DOM stub records it as an attribute.
   - Add a visually hidden route announcer element to the shell view:
     `el("div", { class: "visually-hidden", role: "status", "aria-live": "polite" }, "")`
     appended to `root` beside the skip link (or inside `.main-ui` before the
     header). On each `update()`, compute the new route name
     (`route.name || ""`) and title (`pageTitle(st, t)`); only when the route
     name differs from the previously rendered route name, set the announcer
     text to the title. Do not announce on the first render (initial page
     load) and do not re-announce on same-route re-renders (polling, typing,
     state updates).
   - Do not move focus automatically on route changes in this step; the live
     region is the announcement mechanism.

R4. Fix the Menu toggle accessible name: delete the `setAttr(navToggle,
   "aria-label", t("nav.toggle_label"))` call at `shell.js:491` and keep the
   visible text `setText(navToggle, t("nav.menu"))` and the existing
   `aria-expanded` update at line 492. Because `nav.toggle_label` is then
   unused, remove `"nav.toggle_label"` from
   `internal/browser/intl/locales/en.json` manually (the `intlgen` generator
   adds missing keys but does not delete unused ones) and confirm
   `intlgen -check` passes.

R5. Page headings:
   - `apps.js` `createAppsView`: add a stable `const heading = el("h2");`
     rendered as the first child of `root` in both the visitor and user
     states (the visitor notice can follow it), with text `t("nav.apps")`.
     Preserve node identity across renders as the other views do.
   - `grains.js` `createGrainListView`: add a stable `const heading = el("h2");`
     with text `t("nav.grains")` as the first child of `root` (before the
     loading text, nav list and restore form), using the existing
     `replaceChildren`/append flow. Do not change the Trash view heading.
   - Use the existing catalog keys `nav.apps` and `nav.grains` (do not add
     duplicate title keys).

R6. CSS in `internal/server/embed/style.css`, near the base element rules
   (after the `:focus-visible` block at lines 237-242):
   - Add a `.visually-hidden` utility (standard clip/absolute one-pixel
     technique, `overflow: hidden`, `white-space: nowrap`, no `display: none`
     so it remains in the accessibility tree). This class is also used by
     `M16-04` and `M16-06`.
   - Add `.skip-link`: visually hidden until focused, then positioned visibly
     at the top-left with the content/surface colors and a visible focus ring;
     it must not use `display: none` and must not push layout when unfocused.
     z-index above the sidebar (the modal overlay is `position: absolute`
     inside the page; a fixed/absolute top-left skip link must remain visible
     on focus).

R7. Catalog and allowlist changes:
   - Add `nav.skip_to_main` (`"Skip to main content"`), `nav.primary`
     (`"Primary"`) and `nav.grain_actions` (`"Actions for {0}"`) to
     `internal/browser/intl/locales/en.json`; remove `nav.toggle_label` (R4).
     (`nav.grains` and `nav.active_grains` already exist.)
   - Run `go generate ./internal/browser/intl/...`, fill the new keys' English
     values if the generator inserts them empty, and run
     `go run ./internal/browser/intl/cmd/intlgen -root . -check`.
   - Add every newly used non-UI literal to
     `internal/server/embed/jstest/string-allowlist.txt` in the matching
     commented group (expected: `"id"`, `"main"`, `"aside"`, `"aria-live"`,
     `"polite"`, `"skip-link"`, `"visually-hidden"`, plus any other the gate
     reports). Never allowlist user-visible text.

R8. Tests:
   - Extend `internal/server/main/shell_index_test.go`
     `TestShellIndexServesJSDocument`: assert the embedded `index.html`
     contains `<html lang="en">` and the viewport meta tag with
     `width=device-width`.
   - Extend `internal/server/embed/jstest/shell_view.test.js`:
     - skip link is an `<a>` with `href="#main"` and text
       `"Skip to main content"`, and is the first element child of the shell
       root;
     - the content element is a `<main>` with `id="main"` and the sidebar is
       an `<aside>` with class `main-ui__sidebar`;
     - both sidebar `<nav>` elements have distinct non-empty `aria-label`
       values (`"Primary"`, `"Active grains"`);
     - the `.route-announcer`/visually-hidden live region (use a stable
       class such as `route-announcer` in addition to `visually-hidden` so the
       test can select it) has `role="status"` and `aria-live="polite"`,
       starts empty, updates to the page title after a route change, and does
       not change when `view.update(state)` runs again with the same route;
     - `document.documentElement.getAttribute("lang")` equals `"en"` (and
       follows a changed `state.locale` if you choose to test that path);
     - the `.nav-toggle` has no `aria-label` attribute, its text is `"Menu"`,
       and `aria-expanded` still toggles.
   - Extend `apps.test.js` and the grain list test (in `grains.test.js` or
     `shell_view.test.js`, whichever already renders those views) to assert
     the rendered Apps and Grains page root contains an `h2` with text
     `"Apps"` / `"Grains"` after render (including the visitor state for
     Apps); also assert the grain-list `nav` has `aria-label="Grains"`.
   - `open_grains.test.js`: assert the focused open-grain row's `menuNav`
     has `aria-label` `"Actions for <title>"`.
   - Run the existing JS suite to update any selectors affected by changing
     the sidebar/content tags (class-based selectors should be unaffected).

## Design

Make the shell DOM structurally semantic without changing the CSS class names
the rest of the shell depends on:

```js
const skipLink = el("a", { class: "skip-link", href: "#main" });
const routeAnnouncer = el(
  "div",
  { class: "route-announcer visually-hidden", role: "status", "aria-live": "polite" },
  ""
);
const sidebar = el("aside", { class: "main-ui__sidebar" });
const topNav = el("nav");
const activeNav = el("nav");
const content = el("main", { id: "main", class: "main-ui__content" });

// ... in update(st), where t = st.l10n.t:
setText(skipLink, t("nav.skip_to_main"));
setAttr(topNav, "aria-label", t("nav.primary"));
setAttr(activeNav, "aria-label", t("nav.active_grains"));
```

`createShellView` runs before the catalog exists (the shell renders a loading
placeholder before bootstrap), so do not call `t(...)` at construction time;
set translated attributes/text in `update()` after `t` is available. The
same applies to the grain-list nav label in `grains.js` (set it in `update`,
where `ctx.t` exists) and to `open_grains.js` (set it in
`updateOpenGrainRow`).

Keep the sidebar's internal structure and the `mainEl` wrapper. Append
`skipLink` and `routeAnnouncer` to `root` before `mainEl` (or append the
announcer inside `.main-ui` before `.main-ui__main`); the skip link must be
first in DOM order. The existing `clear(root)` + `setClass(root, "main-ui")`
setup remains; `root` is already the `.main-ui` node in tests and in
`main.js`.

Route announcement state:

```js
let lastRouteName = null;
let lastAnnouncedTitle = "";

function announceRoute(st, t, title) {
  const name = (st.focus && st.focus.name) || "grains";
  if (lastRouteName === null) {
    lastRouteName = name;
    return;
  }
  if (name === lastRouteName) {
    return;
  }
  lastRouteName = name;
  if (title !== lastAnnouncedTitle) {
    lastAnnouncedTitle = title;
    setText(routeAnnouncer, title);
  }
}
```

Call `announceRoute` from `update()` only where `doc` is available (or always
update the announcer node; tests run without `document` in some setup paths,
so guard `globalThis.document` the same way the existing `doc.title` code
does). Note that `pageTitle` returns strings like `"Tempest - Apps"`; the
announcer should use that same title text, or strip the leading `"Tempest - "`
if you prefer a shorter phrase — choose one and assert it in the test.

For `.skip-link` CSS, the standard pattern is:

```css
.visually-hidden {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
  border: 0;
}
.skip-link {
  position: absolute;
  top: var(--sz-8);
  left: var(--sz-8);
  z-index: 100;
  transform: translateY(-200%);
  padding: var(--sz-8) var(--sz-12);
  border-radius: var(--radius-md);
  background-color: var(--card-bgcolor);
  color: var(--default-content-color);
}
.skip-link:focus {
  transform: none;
}
```

Adjust the technique if needed, but keep the skip link focusable when
off-screen (no `display: none`) and visible on `:focus`.

## Steps

1. Edit `internal/server/embed/index.html` (R1).
2. Edit `internal/server/embed/shell/views/shell.js` (R2, R3, R4) and the
   `apps.js` / `grains.js` heading additions (R5).
3. Add the `.visually-hidden` and `.skip-link` CSS rules to
   `internal/server/embed/style.css` (R6).
4. Add/remove the catalog keys and update the string allowlist (R7); run
   `go generate ./internal/browser/intl/...` and the intl checks.
5. Add/extend the tests in `shell_index_test.go`, `shell_view.test.js`,
   `apps.test.js` and `grains.test.js` (R8).
6. Run the Definition of done, commit on
   `step/M16-01-shell-metadata-landmarks-route-focus`, flip the `M16-01`
   Progress row, and merge to `main`.

## Tests

- `TestShellIndexServesJSDocument` (`internal/server/main`): embedded shell
  document has `<html lang="en">` and the viewport meta tag.
- New/extended `shell_view.test.js` case: skip link first focusable, `<main
  id="main">`, `<aside class="main-ui__sidebar">`, two labelled nav landmarks,
  live region role/aria-live and route-change announcement without
  re-announcing same-route updates, `documentElement` lang, Menu toggle
  accessible name == visible text with no `aria-label`.
- `apps.test.js` / grain-list test: Apps and Grains views render an `h2`
  heading with the expected catalog text.
- Existing `./scripts/run-js-tests.sh` suite and Go `intl` gates pass.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `go generate ./internal/browser/intl/...` produces no diff and
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `go test ./internal/browser/intl/... -count=1` passes (including
  `TestJSNoHardcodedStrings`).
- `./scripts/run-js-tests.sh` passes (Node >= 20; do not prepend the Sandstorm
  bundle's Node 14 directory to `PATH`).
- `go test ./internal/server/main -run TestShellIndexServesJSDocument -count=1`
  passes.
- `go test ./internal/server/embed -count=1` passes.
- `./scripts/doc-check.sh` passes.
- `make check` passes (put the modern Node and `spk` paths on `PATH` per the
  index Environment; `make check` may exceed 600 s, so run it as a background
  process with `GOFLAGS=-timeout=30m` if needed).
- Commit `M16-01: shell metadata, landmarks and route focus` on
  `step/M16-01-shell-metadata-landmarks-route-focus`, flip the Progress row,
  merge to `main`.
- No schema change, no legacy import parity mapping.

## Pitfalls

- `dom_stub.js` sets `document.documentElement = document.body`; set the
  language with `setAttr(doc.documentElement, "lang", ...)` and read it in the
  test with `document.documentElement.getAttribute("lang")`. In a real browser
  this sets `<html lang>`.
- Keep the `.main-ui__sidebar`, `.main-ui__content` and `.shell-page` class
  names when switching tags; the stylesheet, tests and `grainFrames` host all
  target those classes. `.main-ui__content` is also used as the grain-frame
  parent in `open_grains.js`; making it `<main>` must not move the page area
  out of it.
- The skip link must be the first focusable element in DOM order and must not
  use `display: none` or `visibility: hidden`. Its CSS must not create layout
  shift while unfocused and must show above the sidebar when focused.
- Put the live-region announcer text update behind the route-name change
  guard; otherwise polling updates (`activity.js`, usage panels) will re-read
  the same title to screen readers on every render.
- `nav.toggle_label` becomes unused when the `aria-label` is removed;
  `intlgen -check` fails on unused keys and the generator does not remove
  them, so delete the key from `en.json` by hand.
- Every new JS string literal (tags, attributes, CSS classes, `aria-*` names,
  values) must be in `string-allowlist.txt` under the correct commented group
  or `TestJSNoHardcodedStrings` fails. Do not allowlist visible UI text.
- Do not add new palette tokens; `contrast_test.go` parses only the first
  `:root` block before `prefers-color-scheme: dark`, and `--card-bgcolor` /
  `--default-content-color` already pass their contrast pairs.
- The index test reads the embedded `index.html` from `embed.Content`, so
  edit the source `internal/server/embed/index.html` and rerun the Go test,
  not just a built binary.

## Implementation notes

Implemented as specified. Summary of the change:

- `internal/server/embed/index.html`: `<html lang="en">` and the viewport meta
  tag before the stylesheet link.
- `internal/server/embed/shell/views/shell.js`: `skipLink` (`a.skip-link`,
  `href="#main"`) and `routeAnnouncer` (`div.route-announcer.visually-hidden`,
  `role="status"`, `aria-live="polite"`) are appended to `root` before the
  `.main-ui__main` wrapper, so the skip link is the first element child. The
  sidebar is `<aside class="main-ui__sidebar">`, the content is
  `<main id="main" class="main-ui__content">`, both sidebar navs get their
  `aria-label` in `update()` (`nav.primary`, `nav.active_grains`), the skip
  link text is refreshed there, `nav.toggle_label`'s `aria-label` call is
  gone, `documentElement` `lang` is set with `setAttr`, and `announceRoute`
  updates the live region only when the route name changes (never on the
  first render or same-route re-renders). No automatic focus move.
- `internal/server/embed/shell/views/apps.js`: stable `h2` heading with
  `nav.apps`, first child in both visitor and user states. The visitor
  branch now keys its `replaceChildren` on `currentMode !== "visitor"`
  instead of comparing `root.firstChild` with `visitorNotice`.
- `internal/server/embed/shell/views/grains.js`: stable `h2` heading with
  `nav.grains` first in the grain list root, and `aria-label` `t("nav.grains")`
  on the grain-list `<nav>` in `update()`. Trash view untouched.
- `internal/server/embed/shell/views/open_grains.js`: `updateOpenGrainRow`
  sets the focused menu nav's `aria-label` to `t("nav.grain_actions", title
  || id)`, so each row's nav is unique.
- `internal/server/embed/style.css`: `.visually-hidden` and `.skip-link`
  rules after the `:focus-visible` block (no palette tokens added, so
  `contrast_test.go` is unaffected).
- `internal/browser/intl/locales/en.json`: added `nav.skip_to_main`,
  `nav.primary`, `nav.grain_actions`; removed `nav.toggle_label`. Generator
  re-run with no further diff.
- `internal/server/embed/jstest/string-allowlist.txt`: added `"#main"`,
  `"aside"`, `"main"`, `"aria-live"`, `"lang"`, `"polite"`,
  `"route-announcer visually-hidden"`, `"skip-link"`, `"visually-hidden"`
  under the matching commented groups.
- Tests: `TestShellIndexServesJSDocument` asserts the lang attribute and
  viewport meta; new `shell_view.test.js` case covers the skip link,
  landmarks, labelled navs, live-region role/aria-live and route-change
  announcement without same-route re-announcement, `documentElement` `lang`
  (including a locale change), and the Menu toggle name/aria-expanded;
  `apps.test.js` asserts the `Apps` `h2` (logical page and visitor state);
  `grains.test.js` asserts the `Grains` `h2` and grain-list nav label;
  `open_grains.test.js` asserts the focused row's nav label
  `"Actions for Old title"`. Each new assertion was proven RED by a
  temporary mutation of the corresponding code (removed nav label, removed
  announcement guards, removed `lang` write, removed headings/labels).

Notes and deviations:

1. The announcer text is the full `pageTitle` value (`"Tempest - Trash"`),
   the design's default choice; tests assert that exact text.
2. `capabilityKindText` in `shell/views/format.js` changed from
   `translateKey(t, key)` to `t(key)` (unused import removed). This is a
   pre-existing `intlgen -check` failure at `61ccc43`: the JS scanner does not
   see keys passed through `translateKey(t, ...)` and reported those three
   `capabilities.kind_*` keys as unused. Behaviour is unchanged (`t` is
   always present), `intlgen -check` now passes, and the generator diff is
   clean.
3. Post-step line map for the next M16 steps (their Context line numbers
   remain anchored to `763b228`, per the milestone note): in `shell.js`,
   `createShellView` 106, `loadingNode` 202 (was 191), `loginForm` 207 (was
   196), `updateErrors` 486 (was 455), `update` 517 (was 486), new
   `announceRoute` 280; in `style.css`, `.visually-hidden` 248 and
   `.skip-link` 260, everything after the `:focus-visible` block shifted +32;
   in `grains.js`, grain-list `loading` is 166, trash `loading`/`empty`/`help`
   shifted +2; in `apps.js`, the apps `loading` element is 253; the
   open-grain helper line starts are unchanged.
