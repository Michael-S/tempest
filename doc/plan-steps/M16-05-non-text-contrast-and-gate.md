# M16-05 - Raise non-text contrast and extend the contrast gate

Milestone: M16 - Accessibility audit fixes
Plan item: M16.5 (accessibility review finding 8)
Depends on: M16-01
Blocks: M16-06
Size: half a day
Status: implemented

## Context

Accessibility review of the stylesheet at commit `763b228`. The text-contrast
gate (`TestContrastRatios`) only checks explicit text/background pairs at
4.5:1. WCAG 1.4.11 Non-text Contrast requires 3:1 for visual information
needed to identify controls such as input and button boundaries.

Current theme tokens in `internal/server/embed/style.css`:

- Light `:root` block (`style.css:122-163`):
  - `--input-border-color: hsl(270 8% 78%)` (line 153)
  - `--button-border-color: hsl(270 8% 80%)` (line 156)
  - `--input-bgcolor: hsl(0 0% 100%)` (152), `--card-bgcolor: hsl(0 0% 100%)`
    (150), `--default-content-bgcolor: hsl(270 15% 97%)` (145),
    `--button-bgcolor: hsl(0 0% 100%)` (154),
    `--button-hover-bgcolor: hsl(270 20% 93%)` (157).
  - Measured ratios with the current border tokens (relative luminance math,
  same as `contrast_test.go`): input border on white input 1.75:1, on
    content background 1.62:1, button border on content 1.53:1, on button
    hover 1.27:1.
- Dark block (`style.css:165-208`):
  - `--input-border-color: hsl(270 8% 32%)` (line 197),
    `--button-border-color: hsl(270 8% 32%)` (line 200);
    `--input-bgcolor: hsl(270 10% 11%)` (196),
    `--card-bgcolor: hsl(270 10% 15%)` (194),
    `--default-content-bgcolor: hsl(270 8% 9%)` (189),
    `--button-bgcolor: hsl(270 10% 18%)` (198),
    `--button-hover-bgcolor: hsl(270 12% 24%)` (201).
  - Measured ratios: input border on input background 2.07:1, button border
    on content 2.16:1 (and below 3:1 on the remaining surfaces).
- Focus ring: `--focus-color` is `hsl(210 100% 35%)` light (line 148) and
  `hsl(210 100% 78%)` dark (line 192); `:focus-visible` draws a 2px outline
  at `style.css:237-242`. It already passes 3:1 on the content/card/button/
  sidebar surfaces (e.g. light 6.35:1 on content, dark 10.18:1 on content).
- `internal/server/embed/contrast_test.go:18-76` parses the light and dark
  `:root` blocks with `parseThemes` (lines 85-116), resolves `var()`
  indirection with `resolveColor`, and asserts the 21 pairs in `pairs`
  (lines 28-52) are >= 4.5:1. It ignores alpha channels in `parseColor`
  (lines 139-200), so use opaque hsl/hex colors for the border tokens.
  `parseThemes` splits at the first `prefers-color-scheme: dark`
  occurrence: keep light palette overrides before that block and dark
  overrides in the dark `:root`.
- Inputs/buttons/selects use `--input-border-color` at `style.css:290-311`
  (`input:not(...)`, `select`, `textarea`, `input[type="file"]`); buttons
  use `--button-border-color` at `style.css:257-281`.
- Placeholders have no explicit color rule today; `::placeholder` inherits
  the browser default, which can be too low-contrast in either theme.
  `--muted-color` is `hsl(0 0% 30%)` light / `hsl(0 0% 70%)` dark and is
  already checked against content, modal, sidebar and card backgrounds, but
  not against `--input-bgcolor`.
- Disabled buttons use `opacity: 0.55` (`style.css:285-288`); WCAG exempts
  inactive controls from 1.4.3, so do not change that rule for this step.

## Goal

Input, select, textarea, file-input and button boundaries meet 3:1 non-text
contrast in both light and dark themes; placeholder text has a deliberate
muted color with >= 4.5:1 contrast against the input background; the palette
math is enforced by a new non-text contrast gate so a future palette edit
cannot silently drop control boundaries below 3:1.

## Requirements

R1. Update the border tokens in `internal/server/embed/style.css`:
   - Light `:root`: set both `--input-border-color` and
     `--button-border-color` to `hsl(270 8% 52%)` (or another value you verify
     meets all R3 pairs; this value gives 4.02:1 on white/card/input/button
     backgrounds, 3.73:1 on content background and 3.38:1 on the light button
     hover background).
   - Dark `:root`: set both `--input-border-color` and
     `--button-border-color` to `hsl(270 8% 55%)` (verified 4.80/4.31/5.01/
     3.92/3.20 against input, card, content, button and button-hover
     backgrounds; if you choose another value, all five must remain >= 3:1).
   - Keep the light tokens in the first `:root` before the dark media query
     and the dark overrides inside the dark `:root` (the contrast parser
     depends on this split).

R2. Add explicit placeholder styling in the base input rules near
   `style.css:290-315`:

```css
input::placeholder,
textarea::placeholder {
  color: var(--muted-color);
  opacity: 1;
}
```

   Keep `opacity: 1` so Firefox's default placeholder opacity does not reduce
   contrast further. Add `muted-color` on `input-bgcolor` as a text pair
   (>= 4.5:1) in `TestContrastRatios` (R4).

R3. Extend the contrast gate in `internal/server/embed/contrast_test.go`:
   - Add `TestNonTextContrastRatios` (same package/file) that reuses
     `parseThemes`, `resolveColor` and `contrastRatio` and checks WCAG 1.4.11
     pairs at >= 3.0:1 in both themes:
     - `input-border-color` against `input-bgcolor`,
       `default-content-bgcolor`, `card-bgcolor`, `modal-content-bgcolor`;
     - `button-border-color` against `button-bgcolor`,
       `button-hover-bgcolor`, `default-content-bgcolor`, `card-bgcolor`;
     - `focus-color` against `default-content-bgcolor`, `card-bgcolor`,
       `button-bgcolor`, `sidebar-bgcolor`, `modal-content-bgcolor` (and
       `input-bgcolor` if appropriate).
   - Add `{"muted-color", "input-bgcolor"}` to the existing 4.5:1 `pairs`
     list for `TestContrastRatios` (placeholder text).
   - Keep the existing pair threshold 4.5:1 for text; do not lower any existing
     text pair to satisfy the new checks. On failure, report the pair name and
     ratio (match the existing `t.Errorf` wording style).
   - Guard against vacuous passes: fail if a referenced variable is missing or
     resolves to a non-color (the existing `resolveColor` already errors; use
     `t.Fatalf` as the current test does).

R4. No JS/catalog changes are required in this step. Do not change
   `--focus-color`, the disabled opacity rule, or any text color token.

R5. Verification: prove the new gate fails against the old border values
   (temporarily restore the old `hsl(270 8% 78%)` / `hsl(270 8% 32%)` tokens,
   run the named Go tests, observe failure, then restore) and run the full
   Definition of done. Optionally inspect the light/dark shell preview to
   confirm the darker borders still look acceptable; this is not a substitute
   for the ratio gate.

## Design

The contrast test table for non-text pairs can reuse the same `themes` loop
as `TestContrastRatios`:

```go
func TestNonTextContrastRatios(t *testing.T) {
    css, err := os.ReadFile("style.css")
    if err != nil { t.Fatalf("reading style.css: %v", err) }
    light, dark, err := parseThemes(string(css))
    if err != nil { t.Fatalf("parsing style.css themes: %v", err) }
    pairs := []struct{ fg, bg string }{
        {"input-border-color", "input-bgcolor"},
        {"input-border-color", "default-content-bgcolor"},
        {"input-border-color", "card-bgcolor"},
        {"input-border-color", "modal-content-bgcolor"},
        {"button-border-color", "button-bgcolor"},
        {"button-border-color", "button-hover-bgcolor"},
        {"button-border-color", "default-content-bgcolor"},
        {"button-border-color", "card-bgcolor"},
        {"focus-color", "default-content-bgcolor"},
        {"focus-color", "card-bgcolor"},
        {"focus-color", "button-bgcolor"},
        {"focus-color", "sidebar-bgcolor"},
        {"focus-color", "modal-content-bgcolor"},
    }
    for _, theme := range []struct{ name string; vars map[string]string }{
        {"light", light}, {"dark", dark},
    } {
        for _, p := range pairs {
            fg, err := resolveColor(theme.vars, p.fg)
            if err != nil { t.Fatalf("%s: %s: %v", theme.name, p.fg, err) }
            bg, err := resolveColor(theme.vars, p.bg)
            if err != nil { t.Fatalf("%s: %s: %v", theme.name, p.bg, err) }
            if ratio := contrastRatio(fg, bg); ratio < 3.0 {
                t.Errorf("%s: %s on %s has contrast %.2f:1, want >= 3.0:1",
                    theme.name, p.fg, p.bg, ratio)
            }
        }
    }
}
```

If `modal-content-bgcolor` resolves through `card-bgcolor` in one theme, the
resolver already handles the alias. Verify the actual ratio values by running
the test rather than trusting arithmetic in comments; update the token values
(not the threshold) if any pair falls below 3:1.

## Steps

1. Edit `internal/server/embed/style.css`: light/dark input and button border
   tokens (R1), placeholder rule (R2).
2. Edit `internal/server/embed/contrast_test.go`: `TestNonTextContrastRatios`
   and the `muted-color`/`input-bgcolor` pair (R3).
3. Run the new test; verify RED by temporarily restoring old tokens, then
   restore and rerun (R5).
4. Run the Definition of done, commit on
   `step/M16-05-non-text-contrast`, flip the `M16-05` Progress row, merge to
   `main`.

## Tests

- `TestNonTextContrastRatios` (`internal/server/embed/contrast_test.go`):
  all listed control-boundary/focus pairs >= 3:1 in light and dark.
- `TestContrastRatios` (`internal/server/embed/contrast_test.go`): existing
  21 text pairs plus `muted-color` on `input-bgcolor` >= 4.5:1.
- Existing shell/JS tests unaffected; `make check` passes.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `go test ./internal/server/embed -run 'TestContrastRatios|TestNonTextContrastRatios' -count=1`
  passes.
- `go test ./internal/server/embed -count=1` passes.
- `./scripts/run-js-tests.sh` passes (Node >= 20; no Sandstorm bundle Node).
- `./scripts/doc-check.sh` passes.
- `make check` passes (modern Node and `spk` on `PATH` per the index
  Environment; background with `GOFLAGS=-timeout=30m` if slow).
- Commit `M16-05: raise non-text contrast and extend the contrast gate` on
  `step/M16-05-non-text-contrast`, flip the Progress row, merge to `main`.
- No schema change, no legacy import parity mapping.

## Pitfalls

- `parseThemes` splits `style.css` at the first `prefers-color-scheme: dark`
  occurrence and treats every later `:root` as dark. Keep the light color
  overrides in the top `:root` before the dark media query, and dark
  overrides in the dark `:root` block; do not move the token declarations
  into a scoped selector.
- `parseColor` ignores alpha (`/` and comma-separated alpha are dropped), so
  `hsla()`/`rgba()` with transparency would be checked as if opaque. Use opaque
  `hsl()` values for the border tokens.
- The existing text pairs are the minimum contract; do not lower them or
  remove pairs to make the file pass. Add the new non-text checks as a
  separate test so failure messages are clear about 3:1 vs 4.5:1.
- A token value that passes on white but fails on `--button-hover-bgcolor` or
  the content background is still a 1.4.11 failure; include the hover and
  content pairs. Compute all ratios in the test, not in a comment.
- Disabled controls are exempt from contrast; do not change the `opacity:
  0.55` rule in `button:disabled` for this step, and do not add it as a
  failing pair.
- Placeholder color applies to both `input` and `textarea`; keep `opacity: 1`
  so Firefox's default placeholder opacity does not reduce contrast further.
  File inputs do not show placeholders, so the selector is harmless there.
- Run the Go tests after the CSS edit; `go test` reads `style.css` from the
  package directory and will catch a typo in a token name (`resolveColor`
  fails on undefined variables).
- Do not change `--focus-color` values; they already pass and changing them
  could affect the shell's visible focus ring.

## Implementation notes

- Light border tokens (`--input-border-color`, `--button-border-color`)
  changed from `hsl(270 8% 78%)`/`hsl(270 8% 80%)` to `hsl(270 8% 52%)`;
  dark tokens from `hsl(270 8% 32%)` to `hsl(270 8% 55%)` (R1 values).
- Added the `input::placeholder, textarea::placeholder` rule with
  `color: var(--muted-color); opacity: 1;` after the base input rule.
- `contrast_test.go`: added `{"muted-color", "input-bgcolor"}` to the 4.5:1
  `pairs` list (22 text pairs now) and `TestNonTextContrastRatios` with the 13
  R3 pairs at >= 3:1 in both themes. All pass with the new tokens.
- RED proof: restoring the old light/dark border tokens makes
  `TestNonTextContrastRatios` fail on 16 pairs (1.38:1 to 2.16:1); restored the
  file afterwards and confirmed it byte-identical (`cmp`).
- DoD: `go test ./internal/server/embed -run
  'TestContrastRatios|TestNonTextContrastRatios' -count=1`, `go test
  ./internal/server/embed -count=1`, `./scripts/run-js-tests.sh` (163 pass),
  `./scripts/doc-check.sh` and `GOFLAGS=-timeout=30m make check` all pass.
  No database or `.capnp` schema change, so the legacy importer and `M7-05a`
  parity table are untouched. No design questions or blockers came up.
  **`M16-06` is next in plan order** (all of its dependencies are implemented).
  Post-step lines: `style.css` light border tokens at lines 153/156, dark at
  197/200, placeholder rule at lines 333-337; `TestNonTextContrastRatios`
  starts at `contrast_test.go:82`.
