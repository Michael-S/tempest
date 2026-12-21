# M12-20 - Add i18n and accessibility gates for the JS shell

Milestone: M12 - JavaScript web client migration
Plan item: M12.20
Depends on: M12-03, M12-05, M12-06, M12-08, M12-10, M12-12, M12-13, M12-15, M12-17, M12-18, M12-19a, M12-19b
Blocks: M12-21
Size: one day
Status: implemented

## Context

The Go shell's i18n gates are:

- `internal/browser/intl/cmd/intlgen/main.go`: scans `internal/browser/main`
  (Go AST for `t(l10n, "key", ...)` and `l10n.T("key")`), `internal/server/main`
  and templates; keeps `internal/browser/intl/locales/en.json` normalized,
  adds missing keys, and `-check` fails on missing/unused keys or an
  unnormalized file. `go generate ./internal/browser/intl/...` runs it.
- `internal/browser/intl/shell_strings_test.go`:
  `TestNoHardcodedStringsInShell` (every Go string literal in
  `internal/browser/main` must be empty, a catalog key, or in
  `internal/browser/intl/string-allowlist.txt`) and
  `TestIconsHaveAriaLabels` (every `.close-button` composite literal has an
  `aria-label`).
- `scripts/ci-lint.sh` runs `go generate ./internal/browser/intl/...` and
  checks `git diff --exit-code -- en.json`, then `intlgen -root . -check`.
- `doc/develop/i18n.md` and `doc/develop/accessibility.md` describe the gates;
  `internal/common/a11y/focus_test.go` covers the pure focus-trap logic.

The JS shell now has all feature views (M12-03..19b). It uses `t("key", ...)`
from `i18n.js` and loads catalogs from `GET /shell/api/locale/{locale}`
(M12-03); the JS a11y focus trap is in `a11y.js` (M12-03). No JS string or
ARIA gate exists yet.

## Goal

The JS shell is covered by the same i18n and accessibility gates as the Go
shell: `intlgen` discovers `t("key")` calls in JS, `en.json` stays normalized,
a JS hardcoded-string gate and a JS close-button ARIA gate run in the normal
test suites, and the developer docs describe the JS-side gates.

## Requirements

R1. Extend `intlgen`:
   - Add `scanJSDirs = []string{"internal/server/embed/shell"}` (recursively
     walk `.js` files under it, skipping `jstest` since that directory is
     outside `shell`). Extract keys from `t("key"` / `t('key'` calls
     (including `t("key", ...args)` and `i18n.t(...)` if used); ignore
     comments and template literals with no literal key. Add any JS key usage
     to the same `used` set as the Go/template scans so the existing
     missing/unused/normalization checks cover both shells during migration
     (keep the Go scan until M12-22 removes `internal/browser/main`; M12-22
     removes the Go scan directory).
   - Add/extend unit tests in `intl/cmd/intlgen/main_test.go` with a temp JS
     fixture: keys used only in JS are not reported unused; a missing JS key is
     reported; `t('key')` single quotes work; a comment/string containing
     `t("x")` does not count.
   - Run `go generate ./internal/browser/intl/...` and commit the normalized
     `en.json` (keys added by JS views must be present; do not guess keys -
     list any missing ones in the commit message).

R2. Add a JS hardcoded-string gate in Go (host test, no Node needed for the
   scan; keep it in `internal/browser/intl/js_strings_test.go` for now next to
   the existing gate):
   - Scan `internal/server/embed/shell/**/*.js` (excluding nothing; tests are
     outside). Strip comments and template-literal contents/regular-expression
     literals enough to avoid false positives, collect single/double-quoted
     string literals.
   - Every literal must be empty, a key present in `en.json`, or listed in
     `internal/server/embed/jstest/string-allowlist.txt` (create it; one
     entry per line, `#` comments allowed, mirroring the Go allowlist).
     Include non-UI literals actually used: HTML tag/attribute names (`div`,
     `class`, `aria-label`, `button`, ...), CSS classes, event names, storage
     keys, API paths (`/shell/api/...`, `/account/...`), URL pieces, protocol
     strings, catalog keys used in `t(...)` (already in en.json), etc. Review
     the allowlist rather than dumping every literal blindly; document each
     group with comments.
   - Test asserts the failure message names the file and literal, and that
     the allowlist is actually read (deliberately failing fixture in a temp
     dir or a helper function testable with a temp directory).
   - Rename/replace the old `TestNoHardcodedStringsInShell` only at M12-22;
     both gates run while the old shell exists.

R3. Add a JS ARIA/close-button gate:
   - Add `closeButton(labelKey)` (or equivalent) to `shell/dom.js` that
     creates a `button.close-button` with `type="button"` and a required
     `aria-label` text (takes the translated label or key), and switch all
     JS views that create `.close-button` to use it (M12-03, M12-10, M12-12,
     M12-17 views).
   - Add `internal/server/embed/jstest/a11y_gate.test.js`: import the helper,
     assert it sets `class="close-button"`, `type="button"` and a non-empty
     `aria-label`; scan the shell JS files for any remaining literal
     `close-button` creation outside the helper and fail with the file/line
     (a simple regex over lines is fine); additionally test the focus trap
     wraps Tab/Shift+Tab, Escape closes the topmost modal, and focus restores
     to the trigger using the DOM stub (translate the cases in
     `internal/common/a11y/focus_test.go` and the M12-03 a11y tests).

R4. Update docs:
   - `doc/develop/i18n.md`: `intlgen` scans `internal/server/embed/shell`
     JS `t("key")` calls; the JS hardcoded-string gate and its allowlist path;
     the locale endpoint `GET /shell/api/locale/{locale}` and JS `t()`
     semantics.
   - `doc/develop/accessibility.md`: list the JS gates/tests (helper test,
     close-button scan, focus-trap DOM test) alongside the Go ones.
   - `doc/develop/ci.md`: mention the JS tests and the `intl` gates.
   - Keep `scripts/ci-lint.sh` commands unchanged (they already run
     `go generate` + `intlgen -check`; verify they pass after the JS scan is
     added).

R5. Tests named:
   - Go: `TestIntlGenScansJSShell` (or equivalent in
     `intl/cmd/intlgen/main_test.go`), `TestJSNoHardcodedStrings`,
     `TestJSIconsHaveAriaLabels` (if kept as a Go scan) or the JS
     `a11y_gate.test.js` cases.
   - JS: `a11y_gate.test.js`.

## Design

A JS string-literal scanner does not need a full parser: stripping block/line
comments, template literals, regex literals (simple heuristic) and then
matching quoted strings is enough for a gate that is reproducible and has a
curated allowlist. Keep the scanner in Go so it runs in `./scripts/run-tests.sh`
(host) without requiring Node in that suite; the JS-only a11y DOM tests stay in
`node --test`.

`intlgen` keeps one catalog for both shells during migration; M12-22 removes
the old Go scan directory from its list. Do not introduce a second catalog file
for JS.

## Steps

1. Extend `intlgen` with the JS scanner + tests; regenerate/commit `en.json`.
2. Add `closeButton` helper and update views; add the JS allowlist and Go
   hardcoded-string test; add the JS a11y gate test.
3. Update the three developer docs.
4. Run `go generate ./internal/browser/intl/...`, `intlgen -check`, the named
   tests, and the Definition of done; commit on
   `step/M12-20-js-i18n-a11y-gates`, flip the index row, merge to `main`.

## Tests

Named in R5.

## Definition of done

- `go generate ./internal/browser/intl/...` produces no diff and
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `go test ./internal/browser/intl/... ./internal/browser/intl/cmd/intlgen -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-js-tests.sh` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Commit `M12-20: add JS i18n and accessibility gates` on branch
  `step/M12-20-js-i18n-a11y-gates`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Do not count a `t("...")` inside a comment or a template string as a key;
  the scanner must strip comments first or `intlgen` will think unused keys
  are used and the gate becomes vacuous.
- The JS string gate will initially flag many legitimate non-UI literals
  (API paths, CSS classes, attribute names). Curate the allowlist with
  comments; do not weaken the gate to "only literals passed to t()", which
  would miss hardcoded UI text in a `textContent` call.
- Every close-button created outside the helper must carry an `aria-label`
  (the old Go gate did this via AST; the JS gate must not silently pass if a
  helper call is missing). The helper should throw/fail a test when the label
  is empty rather than render an unlabeled icon button.
- `en.json` normalization: adding keys via `intlgen` writes sorted JSON; commit
  the generated file. Do not hand-sort or reformat.
- Keep `scripts/ci-lint.sh`'s generated-file diff check working: if the JS scan
  adds no keys, `go generate` is a no-op; if it does, the commit must include
  the regenerated `en.json`.
- The locale endpoint must stay session-gated; the JS `t()` fallback to the key
  is intentional (a missing catalog key shows the key, matching the Go `T`).

## Implementation notes

- **Files.** New `internal/browser/intl/jsscan/jsscan.go` is a small JS lexer
  shared by both gates: it tokenizes identifiers/punctuation and single/double
  quoted literals while skipping comments, template literals (including
  `${...}` expressions) and regex literals (division/regex heuristic);
  `TKeys` finds `t(` followed by a literal string, which covers bare `t("k")`,
  `ctx.t("k")`, `l10n.t("k")` and both quote styles. `intlgen/main.go` adds
  `scanJSDirs = {"internal/server/embed/shell"}`, walks `.js` files recursively
  (skipping `jstest`) and adds those keys to the existing Go/template `used`
  set. `intlgen/main_test.go` adds `TestIntlGenScansJSShell` (JS-only key not
  unused, single quotes, recursive subdir, missing JS key, and keys in
  line/block comments, string literals, template literals and regex literals
  ignored).
- **Catalog keys added.** `errors.invalid_message`, `errors.uninstall_failed`,
  `errors.unknown` and `errors.update_failed` (quoted fallback UI error text
  in `state.js`, now translated through `state.l10n.t(...)`), and the Market
  page's English `localText`/`errorMessage` fallbacks now return the catalog
  text/key instead of a hardcoded English literal (existing keys
  `errors.market_*`/`errors.request_failed`). No JS-view key was missing from
  `en.json`; `go generate` leaves the normalized catalog unchanged.
- **Hardcoded-string gate.** `internal/browser/intl/js_strings_test.go` adds
  `TestJSNoHardcodedStrings` and `TestJSStringGateReadsAllowlistAndNamesOffender`:
  it scans `internal/server/embed/shell/**/*.js` with `jsscan.Literals`, allows
  only empty literals, catalog keys and entries in the new
  `internal/server/embed/jstest/string-allowlist.txt` (655 curated entries in
  commented groups: module specifiers, routes, HTTP/protocol strings, HTML
  tags, DOM attrs/selectors/events, JS type names, CSS classes, shell message
  names, internal diagnostics, misc constants), and reports `file:line:
  "literal"`.
- **Close-button helper and JS a11y gate.** `shell/dom.js` exports
  `closeButton(label, onClick)`, which builds `button.close-button` with
  `type="button"`, visible text and `aria-label`, and throws on an empty label.
  All JS `.close-button` creators now use it: `views/open_grains.js`
  (`makeOpenGrainRow` receives `ctx.t("grain.close")`), `views/grain_panels.js`
  (revoke confirm), `views/sharing.js` (created lazily on first update once
  `t("share.close")` is available) and `views/powerbox.js` (local helper
  removed). New `internal/server/embed/jstest/a11y_gate.test.js` tests the
  helper, scans shell modules for any remaining literal `close-button` outside
  `dom.js` with file/line reporting, and covers the DOM-stub focus trap
  (Tab/Shift+Tab wrap, Escape dispatch on the topmost `.modal-dialog`, focus
  restore to the trigger). `a11y.test.js` remains.
- **Deviations.** (1) `main.js`'s synchronous pre-catalog loading placeholder
  `"Loading…"` stays a literal and is allowlisted as the one user-visible
  exception, documented in the allowlist under internal diagnostics; it is
  replaced by the translated page once the catalog loads. (2) The lexer's
  `TKeys` matches any method call ending in `.t(` (needed for `ctx.t`/`l10n.t`)
  rather than only literal `i18n.t`; dynamic keys are still ignored. (3) The
  Market page fallback literals were translated/removed rather than
  allowlisted, per the "never allowlist UI text" rule.
- **Tests.** Go: `TestIntlGenScansJSShell`, `TestJSNoHardcodedStrings`,
  `TestJSStringGateReadsAllowlistAndNamesOffender` (plus existing
  `TestNoHardcodedStringsInShell`/`TestIconsHaveAriaLabels` still run). JS:
  `a11y_gate.test.js` cases (helper attributes/empty-label throw, close-button
  literal scan, focus trap wrap/Escape/focus restore). RED proven by seven
  compiling mutations: disabling JS key collection, disabling line-comment
  stripping, removing an allowlist entry from the real allowlist, ignoring the
  allowlist in the gate helper, changing the helper class, injecting a literal
  `close-button` into a view, and disabling forward Tab wrap.
- **Verification.** `go generate ./internal/browser/intl/...` produces no
  change and `intlgen -check` passes;
  `go test ./internal/browser/intl/... ./internal/browser/intl/cmd/intlgen
  -count=1` passes; `./scripts/run-js-tests.sh` passes (153 tests, 3 new);
  `./scripts/run-tests.sh -count=1 -timeout 30m` passes; `make build` passes;
  `./scripts/doc-check.sh` passes (67 commands, 311 references). The manual
  browser accessibility check was not run (no dev server/browser); covered by
  the DOM-stub and source-scan tests. Developer docs updated in
  `doc/develop/{i18n,accessibility,ci}.md`. No schema change, so no
  legacy-import parity mapping. `M12-21` has since been implemented; **`M12-22` is next in plan order.**
