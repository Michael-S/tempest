# M10-08 - Split the largest source files and extract server HTML templates

Milestone: M10 - Best-practices review
Plan item: M10.8 (review finding 8)
Depends on: nothing (mechanical refactors; coordinate with steps touching the same files)
Blocks: nothing
Size: 2-4 days
Status: implemented

## Context

At commit `a39ffae` the tree has three concentrated hotspots:

1. **`internal/server/database/queries.go` (3,573 lines, 119 functions, package
   `database`)** — one file holds all query helpers: packages (around lines
   30-414), grains up to ~1160, keyring views (~1160-1463), grants (~1463-1600),
   sessions/accounts/audit/etc. after that. It is pure data-access code in one
   package, so splitting by domain is a no-API-change refactor.
2. **`internal/browser/main/message.go` (3,081 lines)** and
   **`internal/browser/main/view.go` (2,407 lines)** — the wasm shell's message
   types/update logic and view builders (package `browsermain`). Other files in
   the package already group features by name (`apps.go`, `market.go`,
   `offer.go`, `powerbox.go`, `profile.go`, `publish.go`, `apitokens.go`,
   `loginform.go`, `a11y.go`, `tabstate.go`, ...); the two monoliths mix all
   feature areas. Splitting is a same-package move with no API change.
3. **`internal/server/main` has 135 files in a single package
   `servermain`** including 16 server-rendered HTML templates stored as Go raw
   string literals parsed by `parsePage(name, src)` (`internal/server/main/i18n.go:73-77`).
   Templates: `admin-apps`, `admin-settings`, `admin-smtp-test`, `admin-home`,
   `admin-users`, `admin-delete`, `admin-audit`, `admin-grain-resources`,
   `admin-grains`, `admin-resources`, `login-error`, `signup`, `invites`,
   `login-dev`, `admin-orgs`, `admin-org` (greppable with
   `grep -rn 'parsePage("' internal/server/main/*.go`). These strings make
   handlers hard to read and the answers to HTML/CSS changes sit in Go files.

Separately, `internal/browser/intl/cmd/intlgen/main.go` extracts translation
keys from `.go` files in `internal/browser/main` and `internal/server/main`
(`extractKeys`, `scanDirs`, `templateTKey` regexp at lines 31-38). Its walker
at `main.go:137` skips non-`.go` files, so moving templates to `.html` would
make the server template keys look **unused** and break
`scripts/ci-lint.sh`'s intlgen check unless intlgen is taught to scan the new
template files.

A full split of `internal/server/main` into subpackages is a much larger,
risky change (handlers close over the `server` type and package-level test
seams) and is deliberately **out of scope** for this step; this step does the
safe mechanical parts and records the remaining package split as future work.

## Goal

Queries, wasm messages/views, and server HTML templates live in smaller,
domain-grouped files; behavior is byte-for-byte unchanged; the translation
catalog check still sees all template keys; `make build` and the full test
suite pass.

## Requirements

R1. **Split `internal/server/database/queries.go` by domain.** Keep package
   `database` and all function signatures/behavior. Suggested files (adjust to
   the actual section boundaries; each function goes in exactly one file):
   - `queries_packages.go` (AddPackage, ReadyPackage, scanPackage,
     PackageByID, PackagesByAppId/ByAppIDs, NewestPackageForApp,
     PackagesWithoutAppId, SetPackageVersions, CredentialPackages,
     AccountPackages, AllPackages, CountGrainsForPackage, DeletePackage,
     UpdatableGrains/`GrainUpdate` if it is package-focused)
   - `queries_grains.go` (AddGrain, GrainPackageID, GrainAppInfo,
     SetGrainPackage, AccountGrainTitleExists, RenameGrain, TrashGrain,
     RestoreGrain, GrainTrashed, PermanentlyDeleteGrain,
     GrainsTrashedBefore, grain limits, admin grain rows/list)
   - `queries_accounts.go` (accounts, credentials, anonymous account, profile)
   - `queries_keyring.go` (Keyring view methods, sturdy refs/share tokens)
   - `queries_grants.go` (grants and permissions)
   - `queries_sessions.go` (session helpers) and any remaining domain group
     (`queries_audit.go`, `queries_orgs.go`, `queries_invites.go`, ...).
   Requirements: header comment at the top of each file (`// This file
   contains ...`), imports only what that file uses, no duplicate helper
   definitions, `gofmt` clean, `go vet` clean. `queries.go` may either be
   deleted if everything moved (update references in comments? comments
   mention queries.go? grep) or kept with a short package-overview comment —
   deleting it is fine if no code references it.
   Do **not** change any SQL text or method bodies (move only), except moving
   the import block per file.

R2. **Split `internal/browser/main/message.go` and `view.go` by feature area**
   (same package `browsermain`, no API change):
   - `message.go`: keep core model/dispatch wiring (e.g. `type Msg`, the
     top-level `Update` switch if present, `Cmd`) and move message types +
     their update cases per feature into files such as
     `messages_grains.go`, `messages_sharing.go`, `messages_packages.go`,
     `messages_account.go`, `messages_powerbox.go`, `messages_market.go`,
     `messages_publish.go`. A `Msg` type may live in one file and its Update
     handling in the same or a paired file — document the convention in a
     comment at the top of `message.go`.
   - `view.go`: keep `pageTitle`/`View` dispatcher and shared helpers; move
     view builders into `view_grains.go`, `view_sharing.go`, `view_apps.go`
     (apps + market), `view_account.go`, `view_dialogs.go` (share/powerbox
     modals), `view_helpers.go` (e.g. `copyTextToClipboard`, `viewModal`,
     `anyChecked`).
   - Keep every function body and template literal unchanged; only move code.
   - This package builds only for `GOOS=js GOARCH=wasm`; validate with
     `make build` and `GOOS=js GOARCH=wasm go vet ./internal/browser/... ./cmd/webui/`.

R3. **Extract server HTML templates to embedded files:**
   - Create `internal/server/main/templates/` with one `<name>.html` file per
     `parsePage` name listed above, containing the exact current template
     source (raw string contents; do not escape `{{...}}` or alter whitespace
     beyond what the raw string had — a single trailing newline difference is
     harmless to `html/template` but verify diffs).
   - Add `internal/server/main/templates.go`:

     ```go
     //go:embed templates/*.html
     var templateFS embed.FS

     func templateSource(name string) string {
         b, err := templateFS.ReadFile("templates/" + name + ".html")
         if err != nil {
             panic("servermain: missing embedded template " + name + ": " + err.Error())
         }
         return string(b)
     }
     ```

     (Panic at package init is acceptable for a missing embedded file, matching
     existing `template.Must`/`parsePage` behavior.)
   - Replace every `parsePage("name", `...`)` var with
     `parsePage("name", templateSource("name"))`; remove the raw string
     literals from their handler files. Keep the var names and `parsePage`
     function unchanged so callers and `i18n.go` funcs behave identically.
   - Templates remain `html/template` parsed; no new escaping or template funcs.

R4. **Teach intlgen to scan the extracted HTML files.** In
   `internal/browser/intl/cmd/intlgen/main.go`, extend `extractKeys` (see the
   `.go` suffix filter at line 137) to also read `internal/server/main/templates/*.html`
   and run the same `templateTKey` regexp on them. Keep scanning `.go` files
   (the wasm shell and any server code still uses T keys in Go strings), and
   update the walker so a directory skipped for having no `.go` files is not
   skipped when it is the templates dir. Add a unit test in
   `internal/browser/intl/cmd/intlgen/main_test.go` (e.g.
   `TestExtractKeysFromTemplatesDir`) that writes a temp tree with
   `internal/server/main/templates/x.html` containing `{{ T "test.key" }}` and
   asserts the key is extracted; keep the existing template test in `main_test.go`
   (which tests `.go`-embedded templates) passing.

R5. Add `TestTemplatesEmbeddedAndParse` in `internal/server/main` that:
   - lists `templateFS` (`templateFS.ReadDir("templates")`) and asserts every
     file parses via `parsePage(name, templateSource(name))` without panic
     (or via `template.New(name).Funcs(templateFuncMap(...)).Parse`);
   - asserts there are no remaining backtick `parsePage("name", \`...` calls
     in non-test Go files (a grep-based test is brittle; instead assert the
     expected template vars are non-nil and file count equals the expected 16).
   - Does not need golden HTML output; existing handler tests already exercise
     rendering.

R6. Record the remaining architecture work in a short note at the top of
   `doc/plan-steps/M10-08-*.md` Implementation notes (after implementation) or
   a comment in `internal/server/main/README` (there is none today — a short
   `doc/develop/architecture.md` is acceptable if added to `mkdocs.yml` nav and
   `scripts/doc-check.sh` required pages is left alone; simpler: put the note
   in Implementation notes). State explicitly that splitting `servermain` into
   subpackages remains future work.

## Design

All three moves are mechanical and preserve package boundaries. For queries,
use a single script-assisted move (e.g. read the function boundaries, move
wholesale blocks) and then `gofmt`; do not reorder statements inside functions.
For message.go/view.go, the same: cut whole top-level declarations
(types/funcs) into the new files; methods on `Model` can live in any file of the
same package. Imports must be recomputed per file (the Go compiler/`gofmt`
will complain about unused/missing imports).

Template extraction pitfall: the template source contains backticks? Raw Go
string literals cannot contain backticks, so the template text is safe to copy
verbatim into `.html` files; copy from the Go source or use a small script to
strip the `` ` `` delimiters, preserving content exactly.

intlgen is the coupling to watch: `scripts/ci-lint.sh` runs
`(cd internal/browser/intl && go generate ./...)` and checks
`en.json` gate; if templates move and intlgen is not updated, the next
`go generate` will mark all server template keys unused and rewrite `en.json`
deleting them. Do R4 in the same commit as R3 (and run the normalizer before
the check) so the catalog is unchanged.

## Steps

1. Split `queries.go` into domain files; `gofmt`; `go test ./internal/server/database/...`.
2. Split `message.go`/`view.go` into feature files; `make build` (type-checks
   wasm) and `GOOS=js GOARCH=wasm go vet ./internal/browser/... ./cmd/webui/`.
3. Extract templates (R3) + intlgen scan update (R4) + embedded-template test
   (R5); run `go generate ./internal/browser/intl/...` and confirm `en.json`
   has no diff (`git diff --exit-code internal/browser/intl/locales/en.json`).
4. Run the full checks.
5. Commit on `step/M10-08-split-files-templates` as
   `M10-08: split database/browser files and embed server templates`.

Because this is a behavior-preserving refactor, a single reviewable commit is
acceptable; if the diff is very large, split into three commits on the same
branch (queries, browser, templates) with the same step prefix, then merge.

## Tests

- Existing test suites must pass unchanged (no test edits expected except the
  new intlgen test and `TestTemplatesEmbeddedAndParse`).
- `TestExtractKeysFromTemplatesDir` in intlgen.
- `TestTemplatesEmbeddedAndParse` in servermain.
- `GOOS=js GOARCH=wasm go vet` and `make build` prove the wasm split compiles.
- `grep -rn 'parsePage("' internal/server/main/*.go | grep '`'` (or a careful
  check) should show no raw-string templates left in handler files.

## Legacy import parity

No database schema or column change; SQL text and query methods are moved
verbatim. `import.go` and the `M7-05a` parity table are untouched. Run
`go test ./internal/server/database/legacy/...` to prove the moves.

## Definition of done

- `make build` passes (including TinyGo/wasm shell build).
- `./scripts/run-tests.sh -count=1` passes.
- `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, and `scripts/ci-lint.sh`
  pass, including the intlgen `-check` with an unchanged `en.json`.
- `git diff --exit-code internal/browser/intl/locales/en.json` is clean.
- No handler behavior changed: existing main-package tests (68 files) pass.
- Branch `step/M10-08-split-files-templates` merged to `main`; update `Status:`
  and the `M10-08` row in `00-index.md`.

## Pitfalls

- Do not move functions across packages; keep `package database`,
  `package browsermain`, and `package servermain`.
- Package-level vars/constants used across moved code stay in the same package,
  so no export changes are needed. Do not duplicate them into multiple files
  (duplicate declaration errors).
- Unused imports are compile errors in Go; remove moved-in imports carefully.
- The server template raw strings use `{{T "..."}}` and other template funcs
  registered by `templateFuncMap`; `parsePage` must keep installing them before
  `Parse`. If you parse an embedded file with plain `template.Parse` without
  funcs, parsing fails with "function T not defined".
- Running `go generate ./internal/browser/intl/...` with moved templates and an
  un-updated intlgen will rewrite `en.json` and delete server keys; do the
  intlgen change first or in the same edit batch, then verify the diff.
- `intlgen`'s current walker skips directories with no `.go` files (check the
  logic around `main.go:120-160`); add a dedicated pass for the templates
  directory rather than loosening the `.go` scan indiscriminately.
- `internal/browser/main` has no host tests and only builds for wasm; do not
  attempt `go test ./internal/browser/main` on the host. Use `make build` and
  `GOOS=js GOARCH=wasm go vet`.
- Do not attempt the `servermain` package split in this step; the plan
  documents it as future work to keep this change mechanical and reviewable.
- `scripts/check-fixmes.sh` scans `.go/.c/.h/.s`; moving template text out of
  `.go` files does not introduce FIXMEs (the templates do not contain any
  today; check before moving).

## Implementation notes

Implemented on `step/M10-08-split-files-templates`:

- **R1:** `internal/server/database/queries.go` is deleted; its declarations
  moved verbatim into `queries_packages.go`, `queries_grains.go`,
  `queries_accounts.go`, `queries_keyring.go`, `queries_grants.go`,
  `queries_invites.go`, `queries_sessions.go`, `queries_settings.go`,
  `queries_activity.go` and `queries_notifications.go`. Every moved declaration
  line is unchanged (verified by comparing the multiset of declaration lines
  with the original), and `go test ./internal/server/database/...` including
  the legacy importer passes.
- **R2:** `message.go` keeps `Cmd`, `Msg`, `NewError`, `ToggleSidebar`,
  `EscapeKey`, `Navigate`, `FocusGrain`/`FocusGrainPath` and `eatPrefix`; the
  rest moved into `messages_grains.go`, `messages_packages.go`,
  `messages_sharing.go`, `messages_account.go` and `messages_powerbox.go` (a
  `Msg` type and its `Update` method per domain). `view.go` keeps `pageTitle`,
  `View`, the shared helpers `t`/`dummyNode` and the builder aliases; builders
  moved into `view_grains.go`, `view_sharing.go`, `view_apps.go`,
  `view_account.go`, `view_dialogs.go` and `view_helpers.go`. Deviations: no
  `messages_market.go`/`messages_publish.go` files were created because the
  market and publish messages already live in `market.go`/`publish.go`; the
  login-form view lives in `view_account.go`.
- **R3:** the 16 server templates are in `internal/server/main/templates/*.html`
  and `templates.go` embeds them (`templateFS`, `templateSource`); every
  raw-string `parsePage` call became `parsePage("name", templateSource("name"))`.
  Template bodies are byte-identical to the old raw strings.
- **R4:** `internal/browser/intl/cmd/intlgen/main.go` has a dedicated
  `templateDirs` pass scanning `internal/server/main/templates/*.html` with the
  same `templateTKey` regexp; the `.go` scan is unchanged. Added
  `TestExtractKeysFromTemplatesDir`; `intlgen -check` passes and `en.json` has
  no diff.
- **R5:** `TestTemplatesEmbeddedAndParse` in `internal/server/main` checks the
  embedded directory has 16 `.html` files, every one parses via `parsePage`,
  and the 16 template vars are non-nil. Both new tests were proven RED (empty
  `templateDirs`; removing `admin-home.html`).
- **Follow-up fix from the split:** the accepted-risk FIXME moved with its
  handler from `message.go` to `messages_packages.go`, so
  `scripts/fixme-allowlist.txt` and the matching entry in `doc/hardening.md`
  were repointed; otherwise `check-fixmes` reported the stale path.
  `internal/browser/main/README.md` now names the `messages_*.go` files and the
  `Update()` method.
- **R6 / remaining architecture work:** splitting the 135-file
  `internal/server/main` (`servermain`) package into subpackages remains
  **future work**; it was deliberately not attempted here because handlers close
  over the concrete `server` type and package-level test seams, which is a
  large, risky change. This step is mechanical file splitting and template
  extraction only.
- **Legacy import parity:** no schema or query semantics changed; `import.go`
  and the `M7-05a` parity table are untouched.
- **Verification:** `make build`, `./scripts/run-tests.sh -count=1` (one run
  hit the pre-existing `TestConnectProxiesBytes` temp-dir cleanup flake, it
  passed standalone and on the next full run), `doc-check.sh`,
  `check-fixmes.sh`, `ci-lint.sh` and
  `GOOS=js GOARCH=wasm go vet ./internal/browser/... ./cmd/webui/` pass;
  `en.json` diff is empty. Manual DoD not applicable beyond these checks.
