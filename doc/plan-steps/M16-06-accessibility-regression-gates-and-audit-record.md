# M16-06 - Add accessibility regression gates and record the audit

Milestone: M16 - Accessibility audit fixes
Plan item: M16.6 (accessibility review gate additions and audit record)
Depends on: M16-01, M16-02, M16-03, M16-04, M16-05
Blocks: nothing
Size: half a day
Status: implemented

## Context

This closing step for the M16 accessibility-fix series at commit `763b228`
adds cross-cutting regression gates that are not tied to a single fix, and
updates the developer documentation and the manual audit record.

Existing automated gates documented in `doc/develop/accessibility.md:8-18`
and implemented by M12-20:

- `TestContrastRatios` (`internal/server/embed/contrast_test.go`): palette
  text contrast.
- `TestModalFocusTrapReleases` (`internal/common/a11y`): pure focus-trap
  state machine.
- `a11y_gate.test.js` (`internal/server/embed/jstest`): `closeButton` helper
  test, source scan forbidding `.close-button` literals outside `dom.js`, DOM
  stub focus-trap/escape/focus-restore test. The file has a `jsFilesUnder(dir)`
  helper at lines 40-51 used by the close-button scan; reuse it for new source
  scans rather than adding duplicate file walkers.
- `a11y.test.js` (`internal/server/embed/jstest`): `nextIndex`,
  `handleKeydown`, `FocusTrap`.
- `TestJSNoHardcodedStrings` and `intlgen -check`
  (`internal/browser/intl`): catalog/allowlist gates.

Gates added during the M16 fix steps (each in its own step and test list):

- M16-01: `TestShellIndexServesJSDocument` asserts `<html lang="en">` and the
  viewport meta; `shell_view.test.js` asserts skip link/`<main>`/labelled
  navs/route announcer/`documentElement` lang/Menu toggle name; Apps and
  Grains view heading assertions.
- M16-02: view tests assert every labeled control resolves, autocomplete /
  `aria-describedby` attributes, login form submission and invalid-email
  help text.
- M16-03: view tests assert `role="alert"`/`role="status"` on notices and
  loading placeholders, row-action `aria-label`s, and `a11y.test.js` asserts
  `inert` background isolation on modal open/close.
- M16-04: `TestTemplatesAccessibilityBasics` asserts `lang`, skip link,
  `<main>`, `scope="col"` and skip-link ordering on all 17 server templates.
- M16-05: `TestNonTextContrastRatios` asserts 3:1 control-boundary/focus
  pairs in both themes.

`doc/develop/accessibility.md:48-99` still has the manual audit checklist
with "Result: _not yet recorded_." The accessibility review at commit
`763b228` ran axe-core 4.10.2 on the live guest shell (all guest-reachable
hash routes plus the login view) and found four rule violations on every
route: `html-has-lang` (serious), `landmark-one-main`, `landmark-unique`,
`region` (moderate); source review found the label, live-region, contrast,
template and row-action issues assigned to M16-01..05. The live run had
dev-login disabled and `tempest-dev-login` could not write the database
unprivileged, so authenticated pages were reviewed from source only; that
limitation must be stated honestly in the audit record.

`doc/roadmap.md:7-38` is the high-level status; M16-06 closes the series and
must update it from "planned" to implemented. `doc/develop/accessibility.md`
is the authoritative developer checklist; keep it synchronized with the gates
actually landed. No npm/bundler exists in the repository: do not add an
external axe/Playwright dependency to CI in this step; the repository's JS
`node --test` suite, Go tests and existing gates are the CI surface.

Line numbers are as of commit `763b228`.

## Goal

The shell source has two cross-cutting JS source-scan gates (label/for ↔ id
resolution and route-view heading presence) that fail with a clear file/name
report if a future edit regresses the fixes, and `doc/develop/accessibility.md`
plus `doc/roadmap.md` accurately describe the landed gates and the audit
results without claiming manual checks that were not run.

## Requirements

R1. Extend `internal/server/embed/jstest/a11y_gate.test.js` with source-scan
   tests using the existing `jsFilesUnder` helper (or the same `shellDir`
   pattern):

   a. `test("shell labels reference ids defined in the same module")`:
      - For every `.js` file under `shell/views/` (or all `shell/**/*.js`),
        find string literals used as a label `for` value. Match the object
        literal form used in the views, e.g. regex
        `/for:\s*"([^"]+)"/g` (also accept single quotes if future code uses
        them). For each captured id, require that the same file contains a
        matching `id` declaration: `id:\s*"<id>"`, `id:\s*'<id>'`,
        `"id"\s*,\s*"<id>"`, or an equivalent `setAttr(..., "id", "<id>")`
        literal. If not found, record
        `${rel}: labels for "${id}" but no matching id in this module`.
      - Fail with the offender list; also assert the scan examined at least
        20 label `for` literals (the current tree has 21) so an empty scan
        cannot pass silently.
      - This gate intentionally accepts only same-module static ids; a future
        dynamic label whose id is generated elsewhere must either expose an
        id literal in the same module or extend the test deliberately (do
        not weaken it to skip dynamic labels by default).

   b. `test("shell route view modules declare an h2 page heading")`:
      - For every `.js` file under `shell/` that contains `registerRoute(`,
        assert the file contains a heading creation (`el("h2"` with optional
        whitespace, e.g. `/el\(\s*"h2"/`). Report each offending file. All
        current route modules (`activity.js`, `account.js`, `grain_panels.js`,
        `grains.js`, `apps.js`, `market.js`, `published.js`, `sharing.js`,
        `apitokens.js`) satisfy this after M16-01; assert at least 9 route
        modules were found so the gate is not vacuous.
      - Do not include `shell/views/shell.js` (it registers no routes and uses
        `h1` for the brand); only check files containing `registerRoute(`.

   c. Keep the existing close-button literal scan and focus-trap test in
      `a11y_gate.test.js` unchanged; do not duplicate `jsFilesUnder`.

R2. Prove the new gates catch a regression (record the mutation and restore
   in the same command): temporarily remove one label `id` (e.g. the
   `"address"` id in `shell.js`) and run the named JS test to observe the
   label gate fail; temporarily remove `el("h2"` from one route module (e.g.
   `activity.js`) and run the heading gate to observe failure; restore both
   and rerun green. Do not leave temporary edits.

R3. Update `doc/develop/accessibility.md`:
   - Automated checks table (lines 12-18): add rows for:
     - Document metadata: `TestShellIndexServesJSDocument` (embedded shell
       `index.html` has `<html lang="en">` and viewport meta).
     - Template accessibility: `TestTemplatesAccessibilityBasics`
       (`internal/server/main`): all 17 templates have `lang`, skip link
       first, `<main id="main">`, `scope="col"` on every `<th>`.
     - Non-text contrast: `TestNonTextContrastRatios`
       (`internal/server/embed`): input/button boundaries and focus ring >=
       3:1 in light and dark.
     - Shell label/heading source gates: the two new cases in
       `a11y_gate.test.js` (labels reference same-module ids; route modules
       declare an `h2`).
     - Live regions and modal isolation: named view/modal tests from M16-03
       (`shell_view.test.js`, `a11y.test.js`/`a11y_gate.test.js`) asserting
       `role="alert"`/`role="status"`, row-action `aria-label`s and background
       `inert` on modal open/close.
   - "What the shell does" sections (lines 20-46): update bullets for:
     - document `lang`/viewport, skip link, `<main>` landmark, labelled
       navigation landmarks, route-title live region and per-route
       `document.title`;
     - all form controls have associated labels or `aria-label`s, login
       forms submit with Enter, email help/`aria-invalid`;
     - errors use `role="alert"`, saved/copied/loading feedback uses
       `role="status"` (with the global error reconciliation note), repeated
       row actions include row context in their accessible name;
     - modals mark background content `inert` while open and restore it on
       close; focus trap/Escape/focus restore remain;
     - non-text contrast tokens and placeholder color; Keep the existing
       motion (R5) and narrow layout (R6) bullets accurate.
   - Manual audit record (lines 48-99): replace the unrecorded results with
     a dated entry for the accessibility review at commit `763b228` and the
     M16 fix series. State exactly what was run and what was not:
     - axe-core 4.10.2 on the live guest shell routes + login view before
       the fixes (four violations on every route: `html-has-lang`,
       `landmark-one-main`, `landmark-unique`, `region`); authenticated
       pages (powerbox, share dialog, admin pages) were reviewed from source
       because dev-login was disabled; and the current automated tests listed
       above.
     - If a browser/dev server is available after the fixes, rerun the
       keyboard-only, 360x640 and Lighthouse checks from the checklist and
       record the results; if not available, write "automated gates pass;
       manual screen-reader/Lighthouse checks still pending" rather than
       claiming a manual run. Do not leave the old "not yet recorded" text
       if you record the audit; do not claim VoiceOver/NVDA was run unless it
       actually was.
   - Update any stale gate names/counts in the doc (e.g. JS suite test count)
     only if you actually know the final count from the test run.

R4. Update `doc/roadmap.md` "Current status" (lines 7-38): change the M16
   mention from planned to implemented (or remove the planned-only sentence
   and add an implemented summary listing M16-01..M16-06 and the fixes:
   lang/viewport/landmarks, form labels, live regions/action names/modal
   inert, admin templates, non-text contrast, regression gates and audit
   record). Also correct the "through M14" wording to include M15/M16 if it
   is still stale after this series (M15 is already described in the same
   paragraph).

R5. Update `doc/develop/i18n.md` only if needed to mention that ARIA label
   strings added by M16 live in `en.json` like other UI strings and that new
   non-UI ARIA/attribute literals go in
   `internal/server/embed/jstest/string-allowlist.txt`; keep it short and do
   not duplicate the accessibility doc.

R6. No production code changes are expected in this step unless a gate finds
   a defect introduced by M16-01..05; if a gate fails, fix the code to satisfy
   the gate (with a regression test) rather than weakening the gate.

## Design

Source-scan gates in `a11y_gate.test.js`:

```js
function shellViewFiles() {
  const viewsDir = fileURLToPath(new URL("../shell/views/", import.meta.url));
  return jsFilesUnder(viewsDir).map((file) => ({
    file,
    rel: path.relative(viewsDir, file).split(path.sep).join("/"),
    source: fs.readFileSync(file, "utf8"),
  }));
}

test("shell labels reference ids defined in the same module", () => {
  const files = jsFilesUnder(fileURLToPath(new URL("../shell/", import.meta.url)));
  const offenders = [];
  let checked = 0;
  for (const file of files) {
    const rel = path.relative(shellDir, file).split(path.sep).join("/");
    const source = fs.readFileSync(file, "utf8");
    for (const match of source.matchAll(/for:\s*["']([^"']+)["']/g)) {
      checked++;
      const id = match[1];
      const escaped = id.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      const hasId =
        new RegExp(`id:\\s*["']${escaped}["']`).test(source) ||
        new RegExp(`["']id["']\\s*,\\s*["']${escaped}["']`).test(source);
      if (!hasId) {
        offenders.push(`${rel}: label for "${id}" has no id "${id}" in this module`);
      }
    }
  }
  assert.ok(checked >= 20, `expected at least 20 label for literals, checked ${checked}`);
  assert.deepEqual(offenders, [], `labels must target a same-module id:\n${offenders.join("\n")}`);
});

test("shell route view modules declare an h2 page heading", () => {
  const shellDir = fileURLToPath(new URL("../shell/", import.meta.url));
  const offenders = [];
  let routeModules = 0;
  for (const file of jsFilesUnder(shellDir)) {
    const source = fs.readFileSync(file, "utf8");
    if (!source.includes("registerRoute(")) {
      continue;
    }
    routeModules++;
    if (!/el\(\s*["']h2["']/.test(source)) {
      offenders.push(path.relative(shellDir, file).split(path.sep).join("/"));
    }
  }
  assert.ok(routeModules >= 9, `expected at least 9 route modules, found ${routeModules}`);
  assert.deepEqual(offenders, [], `route modules must create an h2 heading:\n${offenders.join("\n")}`);
});
```

Note: `matchAll` iterates all occurrences; escape the id before building the
RegExp (`id` values are simple ASCII slugs today, but escape defensively). If
future code creates labels with dynamic `for` values, the test should be
extended deliberately with an allowlist; do not remove the check. The
existing `jsFilesUnder` helper is recursive and skips nothing; call it with the
`shelldir` path and keep imports at top of the test file (`fileURLToPath`
already imported in `a11y_gate.test.js:9-9`; `fs` and `path` too).

The heading gate checks `el("h2"` only in files that register routes; the
modal dialog views also create `h2` inside the same module (`sharing.js` has
both a page and a dialog), which is fine.

## Steps

1. Add the two source-scan tests to `internal/server/embed/jstest/a11y_gate.test.js`
   (R1).
2. Run the JS suite; perform the two temporary RED mutations and restore
   (R2); rerun green.
3. Update `doc/develop/accessibility.md`, `doc/roadmap.md` and optionally
   `doc/develop/i18n.md` (R3-R5).
4. Run the Definition of done, commit on
   `step/M16-06-accessibility-gates-audit-record`, flip the `M16-06` Progress
   row, and merge to `main`.

## Tests

- New `a11y_gate.test.js` cases: shell label `for` → same-module `id` gate
  (at least 20 labels checked, offender file/id reporting) and route module
  `h2` gate (at least 9 route modules checked, offender file reporting).
- Existing `a11y_gate.test.js` close-button/helper/focus-trap tests pass.
- Full `./scripts/run-js-tests.sh` passes, including all M16-01..05 tests.
- `go test ./internal/server/main -run 'TestTemplates|TestShellIndex' -count=1`
  passes; `go test ./internal/server/embed -count=1` passes;
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `./scripts/doc-check.sh` passes; `make check` passes.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `./scripts/run-js-tests.sh` passes (Node >= 20; do not prepend the Sandstorm
  bundle's Node 14 directory to `PATH`).
- `go test ./internal/server/embed -count=1` passes.
- `go test ./internal/server/main -run 'TestTemplates|TestShellIndex' -count=1`
  passes.
- `go generate ./internal/browser/intl/...` produces no diff and
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `./scripts/doc-check.sh` passes.
- `make check` passes (modern Node and `spk` on `PATH` per the index
  Environment; background with `GOFLAGS=-timeout=30m` if slow).
- `doc/develop/accessibility.md` and `doc/roadmap.md` are updated with
  accurate claims (no "not yet recorded" left unaddressed; no manual run
  claimed without evidence).
- Commit `M16-06: accessibility regression gates and audit record` on
  `step/M16-06-accessibility-gates-audit-record`, flip the `M16-06` Progress
  row, merge to `main`.
- No schema change, no legacy import parity mapping.

## Pitfalls

- Keep the label gate from being vacuous: assert the number of labels checked
  is at least the current count (21 at authoring; `>= 20` leaves headroom if a
  label is genuinely removed, but if you remove labels intentionally, update
  the minimum in the same change). A regex that silently matches nothing
  makes the gate pass forever.
- The label gate matches `for:` object-literal keys only. If a future view
  uses `htmlFor`, `setAttr(label, "for", ...)`, or wrapping-label style,
  extend the scanner rather than loosening it. Wrapping labels that already
  contain the input need no `for`/`id` pair.
- The heading gate looks for `el("h2"` in any file with `registerRoute(`; a
  file that only renders a placeholder route (not registered) is not checked,
  and `shell.js` is intentionally excluded. Do not count `h2` string literals
  in comments — the regex is on source, so a comment could mask a missing
  heading; when adding the test, verify the RED run by deleting the real
  heading creation, not a comment.
- Do not add a duplicate `jsFilesUnder` helper; it already exists in
  `a11y_gate.test.js:40-51`. `fileURLToPath`, `fs` and `path` are already
  imported there.
- Do not add an axe-core/npm dependency to CI for this step; the repository
  has no npm install/bundler in the test path. The browser axe run belonged
  to the audit record, not the test suite.
- Documentation claims must match the actual commands/tests: run the full JS
  suite and count tests before writing a test count; do not copy an old
  count (`153`, `158`) without checking. Record only checks actually run; it
  is fine to state that manual screen-reader/Lighthouse checks remain
  pending.
- `doc/roadmap.md` status paragraphs have drifted before; copy the exact
  wrapped sentence and re-read the diff for dropped words (the fuzzy patcher
  can rewrite boundary lines). Keep the M15 HTTP/3 text intact.
- `./scripts/doc-check.sh` excludes `doc/plan-steps/` but validates the
  operator/developer docs; run it after the doc edits. `git diff --cached
  --check` before committing to catch trailing whitespace/newline issues in
  the appended doc sections.
- Plan-doc edits are a separate commit from production code; this step should
  only touch JS tests and docs (plus any code fix a gate exposes), and the
  final doc commit includes the index Progress row and any Implementation
  notes.

## Implementation notes

Implemented on `step/M16-06-accessibility-gates-audit-record` as the closing
step of the M16 series.

- `internal/server/embed/jstest/a11y_gate.test.js` gained two source-scan
  tests reusing the existing `jsFilesUnder` helper:
  - "shell labels reference ids defined in the same module": scans every
    `for:` object-literal key under `shell/`, requires a same-module id
    declaration (`id: "..."`, `["id", "..."]` or `setAttr(..., "id", "...")`),
    fails with a `rel: label for "id" has no id` list, and asserts at least 20
    labels checked (21 today, all resolve).
  - "shell route view modules declare an h2 page heading": scans files
    containing a `registerRoute(` call and requires `el("h2"`, reporting
    offending files, and asserts at least 9 route modules (9 today).
- Deviation 1: the heading gate matches a route-registration **call**
  (`/^\s*registerRoute\(/m`) rather than any substring occurrence, because
  `shell/state.js` defines `export function registerRoute(...)` and the
  step's sketch (`source.includes("registerRoute(")`) would count it as a
  route module with no heading. With the call-anchored match,
  `state.js` is excluded and exactly the 9 route modules are checked.
- RED proof: removing `id: "address",` from `shell/views/shell.js` made the
  label gate fail with `views/shell.js: label for "address" has no id
  "address" in this module`; replacing `el("h2")` with `el("div")` in
  `shell/views/activity.js` made the heading gate fail with
  `views/activity.js`. Both files were restored byte-identical and the test
  reran green in the same harness.
- `doc/develop/accessibility.md`: automated-checks table gained rows for live
  regions/modal isolation, form labels/keyboard submission, shell
  headings/landmarks, the new label/heading source gates, document metadata
  (`TestShellIndexServesJSDocument`), template accessibility
  (`TestTemplatesAccessibilityBasics`) and non-text contrast
  (`TestNonTextContrastRatios`); the "What the shell does" bullets were
  updated for landmarks/live region/labels/live regions+inert/non-text
  contrast, the removed `nav.toggle_label` reference was corrected, and the
  manual audit record now carries a dated entry for the accessibility review
  at commit `763b228` (axe-core 4.10.2 on the guest shell routes and login
  view: `html-has-lang`, `landmark-one-main`, `landmark-unique`, `region` on
  every route; authenticated pages source-reviewed only because dev-login was
  disabled) and states plainly that the post-fix live axe rerun, manual
  keyboard-only pass, screen-reader smoke test and Lighthouse pass were not
  run (the running instance served a pre-fix build; automated gates pass;
  manual checks still pending). No "not yet recorded" text remains.
- `doc/roadmap.md`: "Current status" now says all milestones through M16 are
  implemented and summarizes the M16-01..06 fixes.
- `doc/develop/i18n.md`: the Accessibility section notes M16 ARIA label strings
  live in `en.json` and non-UI ARIA/attribute literals go in
  `string-allowlist.txt`.
- Test/DoD results: `./scripts/run-js-tests.sh` passes (165 tests, up from
  163); `go test ./internal/server/embed -count=1`, `go test
  ./internal/server/main -run 'TestTemplates|TestShellIndex' -count=1`,
  `go generate ./internal/browser/intl/...` (no diff), `intlgen -check`,
  `./scripts/doc-check.sh` and `GOFLAGS=-timeout=30m make check` pass. No
  database or `.capnp` schema change, so the legacy importer and `M7-05a`
  parity table are untouched. No design questions or blockers came up.
  `M16-06` was the last planned step in `doc/plan-steps/`.
