# Accessibility and responsive layout

The JavaScript shell aims to be usable without a mouse, readable by
screen readers, and legible at 360x640. This page records the implementation,
the automated gates, and the manual audit checklist (M7-03b, extended by
M12-20 and M12-22).

## Automated checks

The repository runs these checks through `./scripts/run-tests.sh`,
`./scripts/run-js-tests.sh` and `make check`:

| Check | Test | What it guards |
|---|---|---|
| Palette contrast | `TestContrastRatios` (`internal/server/embed`) | Parses the light and dark theme variables out of `internal/server/embed/style.css`, resolves `var()` indirection, and asserts WCAG contrast >= 4.5:1 for every text/background pairing the shell renders. |
| Modal focus trap | `TestModalFocusTrapReleases` (`internal/common/a11y`) | The pure focus-trap state machine: Tab/Shift+Tab wrap inside the dialog, `Close` releases the trap and returns the trigger exactly once, and an inactive trap never consumes Tab. |
| Close-button helper (JS) | `a11y_gate.test.js` (`internal/server/embed/jstest`) | Asserts `closeButton()` in `shell/dom.js` sets `class="close-button"`, `type="button"` and a non-empty `aria-label`, rejects an empty label, and scans the shell JS sources so no module creates a `.close-button` literal outside the helper. |
| Modal focus trap (JS) | `a11y.test.js` and `a11y_gate.test.js` (`internal/server/embed/jstest`) | DOM-stub coverage: Tab/Shift+Tab wrap inside the topmost `.modal-dialog`, Escape dispatches `EscapeKey`, and closing releases the trap and restores focus to the trigger. |
| Live regions and modal isolation (JS) | `shell_view.test.js`, `account_pages.test.js`, `account_tokens_pages.test.js`, `apps.test.js`, `market.test.js`, `sharing.test.js`, `grains.test.js` and `a11y_gate.test.js` (`internal/server/embed/jstest`) | View tests assert `role="alert"` on error notices, `role="status"` on loading/saved/copied feedback, row-context `aria-label`s on repeated actions, and error-notice identity on unchanged errors; the modal test asserts background siblings are marked `inert` while a dialog is open and restored (except authored `inert`) on close. |
| Shell form labels and keyboard submission (JS) | `shell_view.test.js`, `apps.test.js`, `market.test.js`, `open_grains.test.js`, `sharing.test.js`, `powerbox.test.js`, `account_pages.test.js` (`internal/server/embed/jstest`) | Every labeled control resolves to its `id` in the rendered view; login inputs have `autocomplete`/`aria-describedby`/`aria-invalid`, the login forms are real `<form>` elements with `type="submit"` buttons, and repeated controls carry row-context names. |
| Shell headings and landmarks (JS) | `shell_view.test.js`, `apps.test.js`, `grains.test.js`, `open_grains.test.js` (`internal/server/embed/jstest`) | Skip link/`<main>`/labelled navs, the route-title live region (announcing route changes only), `documentElement` `lang`, the page `h2` on Apps and Grains, and per-row action nav labels. |
| Shell label/heading source gates (JS) | `a11y_gate.test.js` (`internal/server/embed/jstest`) | Source scan: every label `for` literal has a same-module `id` declaration (at least 20 labels checked, offender file/id reported); every module registering a route creates an `h2` page heading (at least 9 route modules checked, offender file reported). |
| Document metadata | `TestShellIndexServesJSDocument` (`internal/server/main`) | The embedded shell `index.html` has `<html lang="en">` and the viewport meta tag. |
| Template accessibility | `TestTemplatesAccessibilityBasics` (`internal/server/main`) | All 17 server templates have `<html lang="en">`, a skip link first, `<main id="main">`, and `scope="col"` on every `<th>`. |
| Non-text contrast | `TestNonTextContrastRatios` (`internal/server/embed`) | Input/button boundaries and the focus ring are >= 3:1 against their surfaces in both the light and dark themes (WCAG 1.4.11). |
| Catalog strings | `TestJSNoHardcodedStrings` and `intlgen -check` | New labels go through `internal/browser/intl/locales/en.json`; no hard-coded UI text in the JS shell. |

## What the shell does

- **Document and landmarks:** `internal/server/embed/index.html` declares
  `<html lang="en">` and the viewport meta tag, and the shell updates
  `document.documentElement.lang` when the locale changes. A skip link
  (`#main`) is the first focusable element, page content lives in
  `<main id="main">`, the sidebar is an `<aside>`, and every `<nav>` has a
  distinct `aria-label` (primary navigation, open grains, grain-list, per-row
  actions). Each route updates `document.title`; a visually hidden
  `role="status"` live region announces the page title when the route name
  changes (not on same-route re-renders or polling updates). Page views
  render an `h2` heading (Apps, Grains, Activity, Market, Published, Sharing,
  API tokens, grain panels).
- **Keyboard:** every control is a native link, button, input or select in
  DOM order; `:focus-visible` gives a 3px focus ring using `--focus-color`
  (separate light and dark values). Modals do not autofocus on open from the
  app side; when the shell renders a modal it moves focus to the first
  focusable control and traps Tab/Shift+Tab inside the dialog. The login
  email/token sections are real `<form>` elements with `type="submit"` buttons,
  so Enter submits them.
- **Screen readers:** dialogs render `role="dialog"`,
  `aria-modal="true"` and an `aria-label` naming the dialog. Icon-only
  `.close-button` controls have an `aria-label`; JS views create them through
  the shared `closeButton(label)` helper in `shell/dom.js`, which refuses an
  empty label. The grain `<iframe>` has a `title` naming the grain
  (`grain.iframe_title`). All form controls have an associated `<label for>`
  with a matching `id` in the same module, or an `aria-label`; login inputs
  carry `autocomplete` (`username`, `email`, `one-time-code`) and the email
  field points at its help text with `aria-describedby` and sets
  `aria-invalid` for a malformed address. Repeated row actions (session
  revoke, token revoke, share-person remove, shared-link revoke, publish,
  unpublish, uninstall, rename input, app action select) include the row's
  title or label in their accessible name.
- **Live regions and modal isolation:** error notices use `role="alert"` (the
  global error reconciliation keeps node identity while the messages are
  unchanged, so screen readers are not re-notified on every render); loading
  placeholders and saved/copied feedback use `role="status"`. While a modal is
  open, background siblings off the modal's ancestor path are marked `inert`
  (authored `inert` is preserved) and restored when it closes.
- **Escape and focus restore:** the shell listens for `Escape` while a modal
  is present and sends `EscapeKey`, which closes the dialog the same way its
  close button does (dismisses the offer, cancels the powerbox picker, or
  navigates back to the grain). Closing or navigating away from a modal
  releases the trap and restores focus to the element that opened it.
- **Contrast:** the palette tokens pass the 4.5:1 text-contrast gate, and the
  input/button border tokens, placeholder color and focus ring pass the 3:1
  non-text contrast gate in both light and dark themes (disabled controls are
  exempt).
- **Motion:** `@media (prefers-reduced-motion: reduce)` shortens animation and
  transition durations to 0.01ms and disables smooth scrolling.
- **Narrow layout:** at `max-width: 640px` the sidebar becomes a top bar with a
  **Menu** toggle (`nav.menu`, `aria-expanded`) that collapses the navigation
  (`main-ui__sidebar--collapsed`). The share/offer dialogs become full-width
  and scrollable inside the viewport, app cards wrap their heading and
  actions, and long content wraps instead of forcing horizontal scrolling.
- **Labels:** all visible labels and ARIA label strings live in the shared
  English catalog (`internal/browser/intl/locales/en.json`); new non-UI ARIA
  attribute names/values go in
  `internal/server/embed/jstest/string-allowlist.txt`.

## Manual audit record

### Accessibility review at commit `763b228` (2026-12-23) and M16 fixes

The accessibility review that preceded the M16 fix series ran **axe-core
4.10.2** against the running local instance's guest shell: every
guest-reachable hash route (`#/grains`, `#/apps`, `#/market`, `#/trash`,
`#/activity`, `#/sharing`, `#/published`, `#/api-tokens`,
`#/account/sessions`, `#/account/profile`) plus the login view. Every route
reported the same four violations: `html-has-lang` (serious),
`landmark-one-main`, `landmark-unique` and `region` (moderate). Source review
of the shell views and server templates found the form-label, live-region,
row-action name, modal-isolation, template and non-text contrast issues that
`M16-01` through `M16-05` fixed.

Limits of that run, stated for the record: authenticated pages (powerbox,
share dialog, grain capabilities/settings, admin pages) were reviewed from
source only, because dev-login was disabled on that instance and
`tempest-dev-login` could not write the database unprivileged. No screen
reader (VoiceOver or NVDA) was run, no keyboard-only walkthrough was recorded,
and Lighthouse was not run.

After the M16 fixes the automated gates above pass (including the new shell
label/heading source gates and the non-text contrast gate). A post-fix live
axe-core rerun and the manual browser checks below were **not** performed:
the running instance still served a pre-fix build and no post-fix dev server
or browser session was used for this step. Automated gates pass; manual
screen-reader/Lighthouse checks still pending. Run the manual checks below on
a dev server (`export DEV_LOGIN_ENABLED=true; sudo --preserve-env make dev`,
so `/login/dev` works) before a release and record the results here.

### Keyboard-only pass (install -> create -> share)

1. Reload the root shell and press Tab from the address bar. Confirm focus
   enters the sidebar links in visual order and every stop has a visible focus
   ring in both light and dark colour schemes.
2. Focus **Install** on the Market or Apps page and install an app with
   Enter/Space only.
3. Create a grain, open it, and confirm the grain iframe's title is announced
   and focus stays in the iframe.
4. Open the share dialog from the grain menu. Confirm focus moves inside the
   dialog, Tab and Shift+Tab cycle only through the dialog controls, and
   Escape closes it.
5. Confirm focus returns to the control that opened the dialog after Escape
   and after the close button.
6. With the viewport set to 360x640, confirm there is no horizontal scrollbar
   on the grain list, the Market/Apps grid, and the open share dialog, and that
   the top-bar **Menu** toggle collapses and expands the navigation.

Result: _not run after the fixes; manual keyboard-only pass still pending_
(automated gates pass; the focus-trap, label, landmark, live-region and
modal-inert behaviour is covered by the JS tests listed above).

### Screen-reader smoke test

VoiceOver (Safari/macOS) or NVDA (Firefox/Windows):

1. Navigate to the root shell and read the navigation landmarks and page
   headings.
2. Tab through the grain list: each grain name and its controls should be
   announced with their role and name.
3. Open the share dialog and confirm it is announced as a dialog with its
   title; icon close buttons must be announced by their `aria-label`, not as an
   unlabelled button.
4. Trigger a powerbox offer or request and confirm the dialog is announced and
   Escape dismisses it.

Result: _not run (no VoiceOver/NVDA session available); manual screen-reader
smoke test still pending_.

### Lighthouse and contrast

Run Lighthouse accessibility on the grain list and the share dialog; both must
score >= 95. The palette ratio math is already enforced by `TestContrastRatios`;
this manual pass catches DOM-level issues (labels, landmarks, heading order)
that the unit tests cannot.

Result: _not run after the fixes; manual Lighthouse pass still pending_
(contrast ratios, non-text contrast and the DOM-level gates are enforced by
`TestContrastRatios`, `TestNonTextContrastRatios`,
`TestShellIndexServesJSDocument`, `TestTemplatesAccessibilityBasics` and the
JS view/source tests above).
