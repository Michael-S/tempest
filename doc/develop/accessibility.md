# Accessibility and responsive layout

The wasm and JavaScript shells aim to be usable without a mouse, readable by
screen readers, and legible at 360x640. This page records the implementation,
the automated gates, and the manual audit checklist (M7-03b).

## Automated checks

The repository runs these checks in `./scripts/run-tests.sh`:

| Check | Test | What it guards |
|---|---|---|
| Palette contrast | `TestContrastRatios` (`internal/server/embed`) | Parses the light and dark theme variables out of `internal/server/embed/style.css`, resolves `var()` indirection, and asserts WCAG contrast >= 4.5:1 for every text/background pairing the shell renders. |
| Modal focus trap | `TestModalFocusTrapReleases` (`internal/common/a11y`) | The pure focus-trap state machine: Tab/Shift+Tab wrap inside the dialog, `Close` releases the trap and returns the trigger exactly once, and an inactive trap never consumes Tab. |
| Icon-only labels (wasm) | `TestIconsHaveAriaLabels` (`internal/browser/intl`) | AST gate over `internal/browser/main`: every `.close-button` control must carry an `aria-label`. |
| Close-button helper (JS) | `a11y_gate.test.js` (`internal/server/embed/jstest`) | Asserts `closeButton()` in `shell/dom.js` sets `class="close-button"`, `type="button"` and a non-empty `aria-label`, rejects an empty label, and scans the shell JS sources so no module creates a `.close-button` literal outside the helper. |
| Modal focus trap (JS) | `a11y.test.js` and `a11y_gate.test.js` (`internal/server/embed/jstest`) | DOM-stub coverage: Tab/Shift+Tab wrap inside the topmost `.modal-dialog`, Escape dispatches `EscapeKey`, and closing releases the trap and restores focus to the trigger. |
| Catalog strings | `TestNoHardcodedStringsInShell`, `TestJSNoHardcodedStrings` and `intlgen -check` | New labels go through `internal/browser/intl/locales/en.json`; no hard-coded UI text in either shell. |

## What the shell does

- **Keyboard (R1):** every control is a native link, button, input or select in
  DOM order; `:focus-visible` gives a 3px focus ring using `--focus-color`
  (separate light and dark values). Modals do not autofocus on open from the
  app side; when the shell renders a modal it moves focus to the first
  focusable control and traps Tab/Shift+Tab inside the dialog.
- **Screen readers (R2, R3):** `viewModal` renders `role="dialog"`,
  `aria-modal="true"` and an `aria-label` naming the dialog. Icon-only
  `.close-button` controls have an `aria-label`; JS views create them through
  the shared `closeButton(label)` helper in `shell/dom.js`, which refuses an
  empty label. The grain `<iframe>` has a `title` naming the grain
  (`grain.iframe_title`).
- **Escape and focus restore (R2):** the shell listens for `Escape` while a
  modal is present and sends `EscapeKey`, which closes the dialog the same way
  its close button does (dismisses the offer, cancels the powerbox picker, or
  navigates back to the grain). Closing or navigating away from a modal releases
  the trap and restores focus to the element that opened it.
- **Motion (R5):** `@media (prefers-reduced-motion: reduce)` shortens animation
  and transition durations to 0.01ms and disables smooth scrolling.
- **Narrow layout (R6):** at `max-width: 640px` the sidebar becomes a top bar
  with a **Menu** toggle (`nav.menu`, `aria-expanded`) that collapses the
  navigation (`main-ui__sidebar--collapsed`). The share/offer dialogs become
  full-width and scrollable inside the viewport, app cards wrap their heading
  and actions, and long content wraps instead of forcing horizontal scrolling.
- **Labels (R7):** all new labels (`nav.menu`, `nav.toggle_label`,
  `grain.iframe_title`) live in the shared English catalog.

## Manual audit record

The automated checks above ran on the tree that added this page. The manual
browser checks below were **not** run in that environment (no installed
sandbox launcher or browser session); run them on a dev server (`sudo
--preserve-env make dev`) before a release and record the result here.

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

Result: _not yet recorded_.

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

Result: _not yet recorded_.

### Lighthouse and contrast

Run Lighthouse accessibility on the grain list and the share dialog; both must
score >= 95. The palette ratio math is already enforced by `TestContrastRatios`;
this manual pass catches DOM-level issues (labels, landmarks, heading order)
that the unit tests cannot.

Result: _not yet recorded_.
