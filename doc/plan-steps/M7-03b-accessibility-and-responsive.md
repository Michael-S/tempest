# M7-03b - Accessibility and responsive layout

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.3 (part b of two; part a is `M7-03a`)
Depends on: M7-03a, M2-01, M1-10
Blocks: nothing
Size: 1-2 weeks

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
