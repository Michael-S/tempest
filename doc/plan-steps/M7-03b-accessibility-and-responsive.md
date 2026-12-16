# M7-03b - Accessibility and responsive layout

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.3 (part b of two; part a is `M7-03a`)
Depends on: M7-03a, M2-01, M1-10
Blocks: nothing
Size: 1-2 weeks
Status: implemented (2026-12-16); see Implementation notes.

## Context

The shell is not audited for keyboard use, screen readers, contrast, or narrow
widths. `M7-03a` provides the catalog for labels and messages; this part makes
the UI operable without a mouse and readable at 360px.

Dark mode is implemented per the roadmap; responsive layout is unaudited.

## Goal

The shell is keyboard-navigable, screen-reader-labelled, passes a contrast
check in both themes, respects reduced motion, and works at 360x640 without
horizontal scrolling.

## Requirements

R1. Keyboard: every interactive element reachable by Tab in a logical order; a
   visible focus ring; no keyboard traps.
R2. Screen readers: `aria-label` on icon-only buttons; `role="dialog"` + focus
   trap + Escape on modals (share dialog, confirmations); restore focus to the
   trigger on close.
R3. The grain iframe has a `title` attribute naming the grain.
R4. Colour contrast >= 4.5:1 for text in both themes; verify with a scripted
   check on the palette.
R5. `prefers-reduced-motion` respected (no non-essential animation).
R6. Responsive: the grain list, app grid, and share dialog usable at 360x640;
   the top bar collapses.
R7. Labels and messages come from `M7-03a`'s catalog; no new hard-coded strings.
R8. Record a VoiceOver/NVDA smoke test and a keyboard-only pass (install ->
   create -> share) in `doc/develop/i18n.md` or a linked a11y note.

## Design

Add a palette contrast test that parses the theme colours and computes WCAG
ratios, so a future colour change fails CI rather than needing a manual audit.
The focus trap is a small helper used by every modal; it must release on close
and on route change.

## Steps

1. `internal/browser/main/ui`: focus ring, tab order, modal helper.
2. `view.go`/`message.go`: aria labels, iframe title, Escape handling.
3. Palette contrast test + reduced-motion CSS.
4. Responsive CSS at 360px; collapsible top bar.
5. Docs: a11y test record.
6. `make build`.

## Tests

- `TestContrastRatios` (parse the palette, compute ratios).
- `TestModalFocusTrapReleases`.
- `TestIconsHaveAriaLabels` (AST/DOM gate where practical).
- Manual: keyboard-only pass through install -> create -> share; VoiceOver/NVDA
  smoke test recorded.

## Definition of done

- Lighthouse accessibility >= 95 on the grain list and share dialog.
- 360px layout has no horizontal scroll.
- Keyboard-only journey completes without a mouse; focus returns to the trigger
  after every dialog.

## Pitfalls

- A focus trap must not trap focus when the dialog closes; restore focus to the
  trigger element.
- Do not rely on colour alone to convey state (error/selected) - add text or an
  icon.
- The wasm shell's DOM can lag state; test focus after re-render, not only after
  the click.
- Contrast in dark mode is a separate palette; check both.

## Implementation notes

- **Status/summary.** Implemented. `internal/common/a11y` holds the pure
  `FocusTrap`/`NextIndex` state machine (host-tested by
  `TestModalFocusTrapReleases`); `internal/browser/main/a11y.go` is the thin
  wasm DOM adapter. `viewModal` renders `role="dialog"`, `aria-modal="true"`
  and an `aria-label` for every modal; the shell traps Tab/Shift+Tab inside
  the topmost `.modal-dialog`, sends the new `EscapeKey` message on Escape,
  and restores focus to the recorded trigger when the modal closes or the route
  changes (`Model.modalKey` + `syncModalFocus`). Every icon-only
  `.close-button` has an `aria-label`; every grain iframe has a `title`
  attribute naming the grain (`grain.iframe_title`). The narrow layout
  (`max-width: 640px`) turns the sidebar into a top bar whose navigation
  collapses behind a `nav-toggle` button (`Model.SidebarCollapsed`,
  `ToggleSidebar`, `aria-expanded`, `nav.menu`/`nav.toggle_label`); dialogs go
  full-width/scrollable and app cards wrap. CSS gains a `:focus-visible` ring,
  `@media (prefers-reduced-motion: reduce)`, and palette tokens
  (`--muted-color`, `--error-color`, `--success-color`, `--warning-color`,
  `--focus-color`) with distinct light/dark values.
- **Tests.** `internal/server/embed/contrast_test.go`
  (`TestContrastRatios`: parses the stylesheet `:root` blocks, resolves
  `var()`, and checks 4.5:1 for 11 text/background pairs in both themes);
  `internal/common/a11y/focus_test.go` (`TestModalFocusTrapReleases`);
  `internal/browser/intl/shell_strings_test.go`
  (`TestIconsHaveAriaLabels`: AST gate over `.close-button` attribute maps).
  RED proved by mutations: reverting light `--muted-color` to `--grey-4`
  (contrast 3.58:1), making `FocusTrap.Close` leave the trap active, and
  dropping one `aria-label`.
- **Deviations.** (1) The manual DoD checks — Lighthouse >= 95, a 360px
  browser check, the keyboard-only install->create->share journey, and the
  VoiceOver/NVDA smoke test — were not run here (no installed launcher or
  browser). `doc/develop/accessibility.md` records the automated gates and the
  exact manual checklist with results marked pending. (2) The DOM focus trap
  and trigger restoration live in the wasm-only package, so only the pure
  state machine is unit-tested; the DOM wiring was type-checked by `make build`
  and verified by reading. (3) Palette values changed rather than only adding
  tests: `--grey-4` secondary text failed 4.5:1 on the light content background
  and in dark mode, so semantic `--muted-color` (grey-3 light / grey-7 dark)
  replaced it, and error/warning/success pairs got explicit foreground tokens.
  (4) The top-bar "collapses" via a shell button/state (`ToggleSidebar`) rather
  than CSS-only `<details>`, so `aria-expanded` and the labeled control exist.
- **Docs.** New `doc/develop/accessibility.md` is linked from
  `doc/develop/i18n.md`, `doc/index.md`, `mkdocs.yml`, and added to
  `scripts/doc-check.sh`'s required pages. Three catalog keys added
  (`grain.iframe_title`, `nav.menu`, `nav.toggle_label`); `en.json` normalized
  with `go generate`. `string-allowlist.txt` gained the new non-UI literals
  (ARIA/DOM attribute names, CSS classes, selectors, JS event/method names).
- **Verification.** `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass; no database schema change, so `internal/server/database/legacy/import.go`
  and the `M7-05a` parity table are unchanged. Next free migration version is
  **20**; the next step in plan order was `M7-04` (since implemented);
  `M7-05a` followed; `M7-05b` followed and closed the plan.
