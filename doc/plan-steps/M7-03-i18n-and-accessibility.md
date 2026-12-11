# M7-03 - Internationalization and accessibility

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.3
Depends on: M1-10, M2-01, M3-07
Blocks: nothing
Size: 3-4 weeks

## Context

`internal/browser/intl` exists (two Go files) but strings are hard-coded in the
shell (`view.go`, `message.go`) and in the server-rendered pages
(`server.go:196-212` as of M0-02; `:181-197` before it, and the admin panel from
`M3-07`). There is no locale
workflow, no translation files, and no a11y audit.

Dark mode is implemented per the roadmap; responsive layout is unaudited.

## Goal

All user-facing strings go through a translation catalog with an extraction
workflow; the shell is keyboard-navigable, screen-reader-labelled, and passes a
contrast check; layout works at 360px width.

## Requirements

R1. Catalog format: JSON per locale (`internal/browser/intl/locales/en.json`),
   flat keys (`grains.empty`, `share.create`, ...). `intl.L10N` loads the
   catalog for the request's `Accept-Language` (the server already parses it in
   `webSessionParams`, `server.go:43-46`).
R2. Extraction: a `go generate` tool that scans for `intl.T("key")` and fails on
   literals in view code. Add a CI check (`M7-02` lint job) that fails when a
   key is used but missing from `en.json`, or present but unused.
R3. Server-rendered pages (login, signup, admin) use the same catalog through a
   small `html/template` func map.
R4. Pluralisation and interpolation: support `{count}` placeholders and simple
   `one`/`other` forms; do not build a full ICU stack.
R5. Locale negotiation: `Accept-Language` -> best match with fallback to `en`;
   `?lang=xx` override stored in a cookie for the shell.
R6. A11y:
   - every interactive element reachable by Tab in a logical order; visible
     focus ring
   - `aria-label` on icon-only buttons; `role="dialog"` + focus trap + Escape
     on modals (share dialog, confirmations)
   - the grain iframe has a `title` attribute
   - colour contrast >= 4.5:1 for text in both themes; verify with a scripted
     check on the palette
   - `prefers-reduced-motion` respected
R7. Responsive: the grain list, app grid, and share dialog usable at 360x640;
   the top bar collapses.
R8. Document the translation workflow in `doc/develop/i18n.md`; a new locale is
   one JSON file.

## Steps

1. `intl` catalog loader + `T()`.
2. Replace literals in the shell.
3. Server template funcs.
4. Extraction tool + CI gate.
5. A11y fixes + focus trap.
6. Responsive CSS.
7. `make build`.

## Tests

- `TestCatalogLoadsAndFallsBack`.
- `TestMissingKeyFailsCI` (the extraction tool's own test).
- `TestLocaleNegotiation`.
- `TestPluralForms`.
- `TestContrastRatios` (parse the palette, compute ratios).
- Manual: keyboard-only pass through install -> create -> share; VoiceOver/NVDA
  smoke test recorded in `doc/develop/i18n.md`.

## Definition of done

- No hard-coded user-facing strings in `internal/browser/main` (grep gate).
- Lighthouse accessibility >= 95 on the grain list and share dialog.
- 360px layout has no horizontal scroll.

## Pitfalls

- The shell is wasm; loading JSON at runtime means an HTTP fetch per locale.
  Embed the catalogs with `go:embed` at build time instead.
- Translating inside capnp error strings does not work (they cross the process
  boundary); map error codes to keys in the shell.
- Do not translate `PermissionDef.name` or `RoleDef` titles from apps - those
  come from the app's own localization.
- A focus trap must not trap focus when the dialog closes; restore focus to the
  trigger element.
