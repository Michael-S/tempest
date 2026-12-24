# M16-04 - Make server-rendered admin and login pages accessible

Milestone: M16 - Accessibility audit fixes
Plan item: M16.4 (accessibility review findings 1, 3, 4, 7 and 12)
Depends on: M16-01
Blocks: M16-06
Size: one day
Status: implemented

## Context

Accessibility review of the server-rendered pages at commit `763b228`. The 17
templates under `internal/server/main/templates/` are standalone documents
(no shared layout template) rendered through `parsePage`/`templateSource`;
`internal/server/main/templates_test.go:8-52` asserts the embedded count is
17 and lists every handler template variable, so adding new template files is
out of scope (edit the existing 17). Line numbers are as of commit `763b228`.

- Every template starts with `<!doctype html>` and a bare `<html>` on line 2
  (no `lang`). All have `<meta charset>` and `<meta name="viewport"
  content="width=device-width, initial-scale=1" />`; none has `<main>`, a
  skip link, or a labelled navigation landmark.
- Template list: `admin-apps.html`, `admin-audit.html`, `admin-delete.html`,
  `admin-grain-resources.html`, `admin-grains.html`, `admin-home.html`,
  `admin-org.html`, `admin-orgs.html`, `admin-resources.html`,
  `admin-settings.html`, `admin-smtp-test.html`, `admin-users.html`,
  `invites.html`, `login-dev.html`, `login-email.html`, `login-error.html`,
  `signup.html`.
- Table headers use bare `<th>` everywhere (no `scope="col"`): `admin-apps`
  (line 26), `admin-audit` (13), `admin-grain-resources` (37-42),
  `admin-grains` (15), `admin-org` (45), `admin-orgs` (24), `admin-resources`
  (four tables: lines 33-43, 67-70, 90-94, 118-122), `admin-settings` (17-18),
  `admin-users` (25-26), `invites` (55-56).
- Unlabeled fields / ambiguous repeated controls:
  - `admin-settings.html:24-31`: the settings table `<input type="password"
    name="{{.Name}}">` and `<input type="text" name="{{.Name}}">` have no
    label or `aria-label`; the setting name is only in the preceding `<td>`.
  - `admin-users.html:38-58`: `<select name="role">` (line 40) has no label or
    `aria-label`; per-row submit buttons "Set role"/"Enable"/"Disable" and the
    delete link do not name the account row.
  - `admin-apps.html:40-43`: every row's "Uninstall" button has the same name;
    `.Title` is available in the row.
  - `admin-grains.html:25-33`: labels use hard-coded English text
    `memory.max`, `cpu.max`, `diskQuota` instead of the existing catalog keys
    `admin.grains.memory_max`, `admin.grains.cpu_max`,
    `admin.grains.disk_quota`; the save button does not name the grain row.
  - `admin-org.html:56-59`: "Remove" button per member does not name the
    member; `.DisplayName` is available in the row.
  - `invites.html:71-74`: "Revoke" button per invite does not name the invite;
    `.IDPrefix` is available in the row.
- Existing correct patterns to keep: `admin-apps.html:19-20`,
  `admin-org.html:17-20,33,38`, `admin-orgs.html:17-18`,
  `admin-users.html:14-15`, `invites.html:26-47`, `login-dev.html:24-25`,
  `signup.html:29-30` already have matching `for`/`id` pairs; wrapping
  checkboxes in `<label>` (e.g. `admin-org.html:22`, `invites.html:46`,
  `admin-grains.html`) are already associated. Brand/splash images have
  appropriate `alt` values or `alt=""` in `login-dev`/`signup`/`admin-orgs`.
- Styles: `internal/server/embed/style.css` styles `.admin-page` on `body`
  (search `.admin-page` around lines 1000-1040 and 1496-1498); `M16-01` adds
  `.visually-hidden` and `.skip-link` to that stylesheet, which the templates
  can use directly because they link `/style.css`. There is no `.admin-page`
  inner wrapper requirement; wrapping body content in `<main id="main">`
  keeps body padding intact.
- Catalog/template i18n: `intlgen` scans templates for `{{T "key"}}` and
  flags missing or unused keys. `nav.skip_to_main`, `nav.primary` and
  `nav.administration` and the `admin.grains.*` keys already exist or are
  added by `M16-01`; this step should not need new catalog keys. Any key you
  do add must be in `internal/browser/intl/locales/en.json` and pass
  `intlgen -check`.
- Note: `admin-grain-resources.html` and `admin-resources.html` show tables of
  telemetry/usage; their `<th>` tags are inline across lines and must all get
  `scope="col"`. `admin-delete.html` is a single-target confirmation page
  whose `h1` names `.Target.DisplayName`; its buttons are already specific
  enough and need no row context.

## Goal

Every server-rendered page declares `<html lang="en">`, has a skip link and a
`<main>` landmark, exposes labelled navigation where it has links, uses
`scope="col"` on table headers, and gives every form control and repeated row
action an accessible name that includes the row's identifying value. Visual
output and all form actions stay unchanged.

## Requirements

R1. Every one of the 17 templates:
   - Change `<html>` to `<html lang="en">`.
   - Insert a skip link as the first element inside `<body>`:
     `<a class="skip-link" href="#main">{{T "nav.skip_to_main"}}</a>`.
   - Wrap all remaining body content in `<main id="main"> ... </main>` (for
     `admin-settings`, `admin-users`, etc. this includes the heading, forms
     and tables; for `login-error`, `login-email`, `login-dev`, `signup`,
     `admin-smtp-test`, `admin-delete`, etc. include the heading/forms/links;
     keep the closing `</body>`/`</html>` structure).
   - Do not change the template count, template names, or handler template
     variables; `templates_test.go:13-51` must stay valid.

R2. Navigation landmarks in templates that have links:
   - Every admin template with links to `/admin` or another admin page
     (`admin-apps`, `admin-audit`, `admin-delete`, `admin-grains`,
     `admin-resources`, `admin-settings`, `admin-smtp-test`, `admin-users`,
     `admin-orgs`, `admin-org`, `admin-grain-resources`, and `invites` if you
     include its back-to-Tempest link) should wrap that group of navigation
     links in
     `<nav aria-label="{{T "nav.administration"}}">...</nav>`.
     - The simple back link pages (`admin-apps`, `admin-audit`,
       `admin-grains`, `admin-settings`, `admin-users`, `admin-orgs`,
       `admin-org` (back to `/admin/orgs`)) wrap the existing
       `<p><a href="/admin...">...</a></p>` in the nav instead of a bare
       `<p>`.
     - `admin-smtp-test.html` wraps its back link to `/admin/settings` in
       the nav.
     - `admin-grain-resources.html` and `admin-resources.html` have more
       than one admin link (e.g. `/admin`, `/admin/resources`, `/admin/grains`,
       per-grain resources links); wrap the page's navigation link block in
       one nav rather than creating nested/duplicate navs.
     - `admin-delete.html` wraps its cancel link to `/admin/users` in the
       nav.
   - `admin-home.html:12-22`: wrap the list of administration links and the
     final back-to-Tempest link in one
     `<nav aria-label="{{T "nav.administration"}}">...</nav>` (keep the list
     items; the nav may contain the `<ul>` and the final `<p>`). Do not put
     the `<h1>`/summary content inside the nav.
   - Templates whose only links are external branding/terms/privacy links
     (`login-dev`, `signup`) do not need a nav landmark; do not create empty
     nav wrappers. `login-email` and `login-error` have no links and need no
     nav.

R3. Table headers: add `scope="col"` to every `<th>` tag in all 17 templates
   that have tables (`admin-apps`, `admin-audit`, `admin-grain-resources`,
   `admin-grains`, `admin-org`, `admin-orgs`, `admin-resources`,
   `admin-settings`, `admin-users`, `invites`). Include empty header cells
   (`<th scope="col"></th>`). Do not change table structure otherwise.

R4. Field labels and row-action names:
   - `admin-settings.html`: add `aria-label="{{.Name}}"` to both the
     password input (line 27) and text input (line 30). Keep the existing
     `name`, `value`, `autocomplete` and secret-display branches unchanged.
   - `admin-users.html`:
     - add `aria-label="{{T "share.role"}} {{.DisplayName}}"` to the
       `<select name="role">` (or add an `id="role-{{.ID}}"` plus a
       `<label class="visually-hidden" for="role-{{.ID}}">...</label>`;
       choose one and keep the template valid). Prefer the `aria-label` form
       for brevity.
     - inside the Set role, Enable and Disable `<button type="submit">`
       elements, append
       `<span class="visually-hidden"> {{.DisplayName}}</span>` after the
       visible translated label; inside the Delete link append the same
       hidden name span. This keeps the visible text and translation keys
       unchanged.
   - `admin-apps.html`: inside the Uninstall submit button at line 42 append
     `<span class="visually-hidden"> {{.Title}}</span>`.
   - `admin-grains.html`:
     - replace the hard-coded label text `memory.max`, `cpu.max`, `diskQuota`
       with `{{T "admin.grains.memory_max"}}`, `{{T "admin.grains.cpu_max"}}`,
       `{{T "admin.grains.disk_quota"}}`;
     - append `<span class="visually-hidden"> {{.Title}}</span>` inside each
       label (after the translated text, before the input) and inside the
       Save button, so row context is announced. If the hidden span inside
       the label changes the accessible name of the input to include the
       grain title, that is intended.
   - `admin-org.html`: append
     `<span class="visually-hidden"> {{.DisplayName}}</span>` inside the
     member Remove button at line 58.
   - `invites.html`: append `<span class="visually-hidden"> {{.IDPrefix}}</span>`
     inside the Revoke button at line 73.
   - Leave all existing matching `for`/`id` labels and wrapping labels
     untouched; do not add duplicate visible labels.

R5. Regression test in `internal/server/main/templates_test.go`:
   - Add `TestTemplatesAccessibilityBasics` (in the same file, same package):
     read every embedded template via `templateSource(name)`; for every
     template assert:
     - contains `<html lang="en">` (exact substring or regex);
     - contains `class="skip-link"` and `href="#main"`;
     - contains `id="main"` and `<main` (balanced wrapper presence);
     - every `<th ...>` tag (regex `(?s)<th\b[^>]*>`) contains
       `scope="col"`;
     - the skip link appears before the `<main` tag and before the first
       `<form`, `<table`, `<h1` (DOM-order check).
   - Assert the embedded template count remains 17 and existing
     `TestTemplatesEmbeddedAndParse` still passes unchanged.

R6. Documentation/catalog: no new catalog keys are required from this step
   (reuse `nav.skip_to_main`, `nav.administration`, `admin.grains.*`). If you
   add any key, update `en.json` through `go generate
   ./internal/browser/intl/...` and ensure `intlgen -check` passes. Update
   `doc/develop/accessibility.md` only in `M16-06`.

## Design

The skip link is first focusable DOM content, before the page heading and
navigation:

```html
<!doctype html>
<html lang="en">
<head> ... </head>
<body class="admin-page">
<a class="skip-link" href="#main">{{T "nav.skip_to_main"}}</a>
<main id="main">
  <h1>{{T "admin.users.title"}}</h1>
  <nav aria-label="{{T "nav.administration"}}">
    <p><a href="/admin">{{T "nav.administration"}}</a></p>
  </nav>
  ...
</main>
</body>
</html>
```

Row context uses an in-flow visually-hidden span so the visible label and
translations do not change:

```html
<button type="submit">{{T "admin.apps.uninstall"}}<span class="visually-hidden"> {{.Title}}</span></button>
```

For `admin-users` the role select can use:

```html
<select name="role" aria-label="{{T "share.role"}} {{.DisplayName}}">
```

If Go's `html/template` escaping inside an attribute containing an action is
unwanted (check the rendered output), use the visually-hidden `<label>`
variant with a row id instead; both satisfy the requirement. Keep all
existing hidden CSRF inputs and form actions unchanged.

For the template test, use the embedded `templateFS`/`templateSource` helper
already used by `TestTemplatesEmbeddedAndParse`; do not use `os.ReadFile` on a
filesystem path so the test covers the embedded templates actually served.
Use `regexp` with `(?s)` for tags split over lines, and normalize nothing else.
Example assertions:

```go
var thTag = regexp.MustCompile(`(?s)<th\b[^>]*>`)
for _, tag := range thTag.FindAllString(src, -1) {
    if !strings.Contains(tag, `scope="col"`) {
        t.Errorf("%s: th missing scope=\"col\": %s", name, tag)
    }
}
skip := strings.Index(src, `class="skip-link"`)
main := strings.Index(src, `<main`)
if skip < 0 || main < 0 || skip > main { ... }
```

## Steps

1. Edit each of the 17 templates for `lang`, skip link and `<main>` wrapper
   (R1) and nav wrappers (R2).
2. Edit the table templates to add `scope="col"` to every `<th>` (R3).
3. Edit `admin-settings.html`, `admin-users.html`, `admin-apps.html`,
   `admin-grains.html`, `admin-org.html`, `invites.html` for labels/row
   context (R4).
4. Add `TestTemplatesAccessibilityBasics` in `templates_test.go` (R5).
5. Run the Definition of done, commit on
   `step/M16-04-server-template-accessibility`, flip the `M16-04` Progress
   row, and merge to `main`.

## Tests

- `TestTemplatesAccessibilityBasics` (new, `internal/server/main/templates_test.go`):
  every template has `lang="en"`, skip link first, `<main id="main">`,
  every `<th>` has `scope="col"`, skip link precedes main/first form/table/h1.
- `TestTemplatesEmbeddedAndParse` (`internal/server/main`): still passes with
  count 17 and all handler template vars non-nil.
- Existing admin/login handler tests in `internal/server/main` that assert
  rendered page content still pass (update exact-substring expectations only
  where the new semantic wrappers legitimately change the HTML; do not weaken
  the assertions).
- `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `go test ./internal/server/main -run 'TestTemplates' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes (or at least
  `go test ./internal/server/main -run 'TestTemplates|TestAdmin|TestLogin|TestSignup' -count=1`
  during iteration, with the full script before committing).
- `go generate ./internal/browser/intl/...` produces no diff and
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` passes.
- `./scripts/run-js-tests.sh` passes (Node >= 20; no Sandstorm bundle Node).
- `./scripts/doc-check.sh` passes.
- `make check` passes (modern Node and `spk` on `PATH` per index Environment;
  background with `GOFLAGS=-timeout=30m` if slow).
- Commit `M16-04: server-rendered page accessibility` on
  `step/M16-04-server-template-accessibility`, flip the Progress row, merge
  to `main`.
- No schema change, no legacy import parity mapping.

## Pitfalls

- Keep exactly 17 templates and the same file names; `templates_test.go`
  counts embedded entries and maps every handler template variable. Do not
  introduce a shared base/partial template in this step unless you also
  update `parsePage` and the test expectations (out of scope).
- `html/template` parses each file independently; a `{{define}}` in one
  template is not available in another. Edit each template file directly.
- Put `<main id="main">` inside `<body>` after the skip link, not around
  `<body>`; keep `class="admin-page"` on `<body>` so the existing CSS padding
  and max-width rules keep applying. `admin-page` CSS targets `body` and
  sometimes `.admin-page` descendants; an extra `main` wrapper does not
  change selectors like `.admin-page table`.
- The skip link must come before the first `<form>`, `<table>`, `<h1>` and
  before `<main>` in source order; the template gate checks this. If a page
  has an early demo banner (`login-dev.html:9-10`, `signup.html:9-10`) keep
  the banner after the skip link and inside `<main>` (or before main if you
  also place skip link first; the gate expects skip link first).
- Every `<th>` gets `scope="col"`, including empty header cells. Do not add
  `scope` to `<td>` cells in this step.
- Hidden context spans use class `visually-hidden` from `M16-01`; it is
  defined only in `style.css` (linked as `/style.css` by every template).
  Keep the leading space inside the hidden span so screen readers do not
  concatenate "UninstallMy App".
- Do not put `aria-label` on an element whose visible text is already the
  unique name and translated, unless the `aria-label` contains the visible
  text (Label in Name). For row actions the hidden span is preferable because
  it preserves the translated visible text and adds context.
- `admin-grains.html` label text is currently hard-coded English; replacing
  it with the existing catalog keys changes the visible text to the catalog
  value (which may be slightly longer, e.g. the same wording as the column
  header). Check the rendered heading/table does not overflow at 360px, and
  do not add new keys unless the existing ones are genuinely unsuitable.
- Template source is embedded at build time; `go test` recompiles the
  embedding, but a running server binary must be rebuilt to see template
  changes.
- `admin-users.html` row loop uses `{{.ID}}` for form action paths; a
  generated `id="role-{{.ID}}"` is unique per row. If an ID contains
  characters problematic in CSS selectors, the `aria-label` form avoids that
  entirely — prefer it.
- Any new template `{{T "..."}}` key is scanned by `intlgen`; missing keys
  fail `intlgen -check` and unused keys fail too. Do not add duplicate title
  keys for existing text.

## Implementation notes

Implemented as specified. Summary of the change:

- All 17 templates under `internal/server/main/templates/` now declare
  `<html lang="en">`, open `<body>` with
  `<a class="skip-link" href="#main">{{T "nav.skip_to_main"}}</a>` followed by
  `<main id="main">`, and close `</main>` before `</body>`. `body` keeps its
  `admin-page` class; every existing `for`/`id` pair, wrapping label, hidden
  CSRF input, form action and visible translated text is unchanged.
- Navigation links are wrapped in labelled `<nav>` elements: the back link on
  `admin-apps`, `admin-audit`, `admin-delete`, `admin-grain-resources`,
  `admin-grains`, `admin-orgs`, `admin-org`, `admin-resources`,
  `admin-settings`, `admin-smtp-test`, `admin-users` and the back-to-Tempest
  link on `invites` use `aria-label="{{T "nav.administration"}}"`;
  `admin-home` wraps its `<ul>` of admin pages and the final back link in one
  `nav.administration` nav. `login-dev`, `signup`, `login-email` and
  `login-error` have no nav, per R2.
- Every `<th>` (including empty header cells) carries `scope="col"`.
- Field labels / row context: `admin-settings` password and text inputs gained
  `aria-label="{{.Name}}"`; `admin-users` `<select name="role">` gained
  `aria-label="{{T "share.role"}} {{.DisplayName}}"` and its Set role, Enable,
  Disable buttons plus the Delete link carry
  `<span class="visually-hidden"> {{.DisplayName}}</span>`; `admin-apps`
  Uninstall, `admin-grains` Save and `admin-org` Remove carry the matching
  hidden row value; `admin-grains` labels now use
  `{{T "admin.grains.memory_max"}}`, `{{T "admin.grains.cpu_max"}}` and
  `{{T "admin.grains.disk_quota"}}` (same visible text as the old hard-coded
  strings) with the grain title in a hidden span; `invites` Revoke carries
  `{{.IDPrefix}}`.
- No catalog keys were added or removed; `intlgen -check` passes with no diff.
- `TestTemplatesAccessibilityBasics` added in
  `internal/server/main/templates_test.go` (count stays 17; asserts `lang`,
  skip link class/href, `<main id="main">`/`</main>`, `scope="col"` on every
  `<th>` via `(?s)<th\b[^>]*>`, and that the skip link precedes `<main>` and
  the first `<form`/`<table`/`<h1`). RED proven by three temporary mutations,
  each restored: dropping a `scope="col"`, dropping `lang="en"` on
  `login-dev`, and moving the skip link below the heading on `admin-users`.

Deviations:

1. `admin-resources.html` and `admin-grain-resources.html` each have links
   spread over two places (top back link to `/admin`, bottom cross-links).
   R2 asked for one nav rather than nested/duplicate navs, but wrapping both
   blocks in `nav.administration` would create two identically-labelled
   landmarks on one page (`landmark-unique`). The top link keeps the
   `nav.administration` nav; the bottom cross-link(s) are wrapped in separate
   navs labelled with the destination's existing page-title key
   (`admin.resources.title` on `admin-grain-resources`,
   `admin.grains.title` on both pages). Source order and visual output are
   unchanged and no new keys were needed.
2. On `admin-audit.html` the back link shares its `<p>` with the
   "newest N" sentence; to keep valid HTML and identical layout the whole
   paragraph is inside the `nav.administration` nav rather than splitting the
   sentence out of the paragraph.

DoD: `go test ./internal/server/main -run 'TestTemplates' -count=1`,
`./scripts/run-tests.sh -count=1` (exit 0), `go generate
./internal/browser/intl/...` (no diff), `intlgen -root . -check`,
`./scripts/run-js-tests.sh` (163 pass), `./scripts/doc-check.sh` and
`GOFLAGS=-timeout=30m make check` (exit 0, including `make build` and the e2e
suite) all pass. No database or `.capnp` schema change, so the legacy importer
and `M7-05a` parity table are untouched. No design questions or blockers came
up. **`M16-05` is implemented (below in the index); `M16-06` is next in plan
order** (all of its dependencies are now implemented).
Post-step test lines: `templates_test.go` `TestTemplatesAccessibilityBasics`
starts at line 56; all 17 template files grew by 2-4 lines each plus the
`scope="col"` attributes.
