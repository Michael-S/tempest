# M12-22 - Remove the Go/WASM shell and TinyGo build

Milestone: M12 - JavaScript web client migration
Plan item: M12.22
Depends on: M12-21
Blocks: nothing
Size: one day
Status: implemented

## Context

After M12-21 the JS shell is feature- and parity-complete under
`WEBUI_SHELL=js`, while the default is still `wasm` and the old shell plus
TinyGo build remain:

- `internal/server/embed/index.html` (wasm loader with `wasm_exec.js` /
  `webui.wasm`), `internal/server/embed/index-js.html`;
- `internal/browser/main` (Go wasm shell sources and wasm-only tests),
  `cmd/webui` (wasm entry point), `internal/browser/intl/shell_strings_test.go`
  and the Go-AST shell scans in `intl/cmd/intlgen/main.go`;
- `scripts/run-wasm-tests.sh`, `Makefile`'s `check` entry for it, and
  `internal/make/make.go`'s `buildWebui`/`findWasmExecJs`/TinyGo flags and
  `Config` fields, plus `Makefile clean`'s `webui.wasm` removal;
- `internal/server/embed/.gitignore` entries for `webui.wasm`/`wasm_exec.js`;
- `scripts/ci-install-tools.sh` TinyGo installation and the comments in
  `scripts/ci-lint.sh` about wasm packages (`GOOS=js` vet/lint/govulncheck
  entries, `internal/browser/...`/`cmd/webui`); `scripts/coverage.sh` and
  `scripts/run-tests.sh` package lists still include `internal/browser/intl`
  (keep it; it is host-buildable and used by the server);
- docs mentioning the wasm shell/TinyGo: `doc/develop/testing.md`,
  `doc/develop/ci.md`, `doc/develop/i18n.md`,
  `doc/develop/accessibility.md`, `doc/develop/debugging.md`,
  `doc/hardening.md`, `doc/frontend-client-resource-options.md` (option 8),
  `doc/roadmap.md`, `README.md`/`CONTRIBUTING.md` if they mention TinyGo;
- Go dependencies that may become unused: `zenhack.net/go/tea`,
  `zenhack.net/go/jsapi`, `zenhack.net/go/websocket-capnp` (verify with
  `go mod tidy` - some may be used by server packages; keep only what the
  tree actually imports).

## Goal

The repository has one web client only: the JavaScript shell under
`internal/server/embed/shell/`, served as `index.html` on `/`, with no
TinyGo/WASM shell, no wasm test runner/build target, and no stale docs or
unused direct dependencies referring to the old client. `make check` passes
without TinyGo.

## Requirements

R1. Make JS the only shell:
   - Replace `internal/server/embed/index.html` with the JS loader
     (`<script type="module" src="shell/main.js"></script>`) and delete
     `index-js.html`. Remove the `HTTPConfig.Shell` field and
     `WEBUI_SHELL` parsing from `internal/server/main/config.go`; remove the
     selector route/tests (`shell_selector_test.go`) and serve the embedded
     `index.html` at `/` and `/index.html` as before (the file server plus root
     route, with `Cache-Control: no-cache` for the HTML).
   - Remove `internal/server/embed/wasm_exec.js`/`webui.wasm` from disk if
     present and their `.gitignore` lines; remove any generated wasm artifacts.

R2. Delete the Go shell and wasm-only tooling:
   - Delete `cmd/webui/`, `internal/browser/main/`, and
     `internal/browser/intl/shell_strings_test.go` (the Go AST scans of the
     deleted package). Keep `internal/browser/intl` and its `intlgen` (catalog
     shared with server-rendered pages); remove `internal/browser/main` from
     `intlgen.scanDirs`, keep the JS scan dir from M12-20. Re-run
     `go generate ./internal/browser/intl/...` and ensure `en.json` has no
     now-unused keys (the JS scan must account for every used key; remove keys
     used only by server templates? keep those).
   - Delete `scripts/run-wasm-tests.sh`; remove it from `Makefile` `check`;
     remove `buildWebui`, `findWasmExecJs`, the `TinyGo`/`WithWasmExecJs`
     config fields/flags and their use in `internal/make/make.go`; update
     `Makefile clean`/`nuke` to drop `webui.wasm` (keep `_build` cleanup);
     update `internal/make` tests if they cover these functions.
   - Update `scripts/ci-install-tools.sh` to stop installing TinyGo (update
     comments and required tool list; `--minimal` still skips `spk`); update
     `scripts/ci-lint.sh` to remove the `GOOS=js GOARCH=wasm` vet/lint/
     govulncheck blocks and the wasm package names (keep host vet/lint and
     the `intlgen` checks; add the JS test invocation if the lint job runs
     tests), and `scripts/run-tests.sh`/`coverage.sh` only if the deleted
     packages were listed (do not remove `internal/browser/intl`).
   - Remove unused direct dependencies from `go.mod` via `go mod tidy`;
     verify the resulting `go.mod`/`go.sum` contain only packages the tree
     imports. Do not remove `zenhack.net/go/util` (server uses it) or any
     capnp/websocket server dependency.

R3. Update documentation:
   - `doc/develop/testing.md`: JS test runner (`scripts/run-js-tests.sh`) is
     the client suite; remove the wasm suite/Node wasm wrapper instructions;
     note `make check` no longer needs TinyGo.
   - `doc/develop/ci.md`: remove TinyGo/wasm job notes, describe the JS tests
     and host lint; keep postponed-CI notes accurate.
   - `doc/develop/i18n.md`: `intlgen` scans JS (`internal/server/embed/shell`)
     and server/templates; no Go shell AST gate; keep the JS hardcoded-string
     gate description.
   - `doc/develop/accessibility.md`: replace the Go shell gate rows with the JS
     tests from M12-20.
   - `doc/develop/debugging.md`: replace wasm shell debugging notes with JS
     shell instructions (browser devtools, `WEBUI_SHELL` no longer exists).
   - `doc/hardening.md`: update the two wasm-shell blocking notes (blocking on
     capnp futures is gone; the JS bridge is synchronous HTTP); keep any
     still-relevant security notes accurate.
   - `doc/frontend-client-resource-options.md`: note option 8 was implemented
     by M12 (JS shell, no wasm module); other options may remain future work;
     do not invent measured numbers.
   - `doc/roadmap.md`: reflect the JS client migration.
   - Run `scripts/doc-check.sh` after the edits; fix any commands/links it
     validates.

R4. Final verification:
   - `go mod tidy` leaves no diff after a second run; `go vet`/host tests
     pass; `make build` succeeds without TinyGo on PATH (verify by checking
     the build log / running with a PATH that lacks tinygo or by confirming
     `internal/make` no longer invokes it);
   - `make clean` no longer references `webui.wasm`;
   - `rg 'webui\\.wasm|cmd/webui|internal/browser/main|run-wasm-tests|TinyGo|tinygo|WEBUI_SHELL|index-js'`
     over the repository (excluding `doc/plan-steps/` history) returns no
     stale live references; plan-step files are historical and may mention
     them.
   - Update `00-index.md` Progress rows for all M12 steps to `implemented` and
     add the completion notes; update the M12 section's decisions if the
     selector was removed as planned.

## Design

Deleting the old shell after the JS shell has passed parity keeps the change
mechanical: remove the alternate entry point and its build/test plumbing, then
let `go mod tidy` and `intlgen` reveal any remaining references. The server's
capnp API and the `internal/browser/intl` catalog stay - server-rendered pages
and the JS locale endpoint depend on the catalog, and apps depend on the capnp
API. No new server behavior is introduced in this step.

## Steps

1. Switch the root HTML to JS and delete the selector/config field/tests.
2. Delete `cmd/webui`, `internal/browser/main`, wasm tests/scripts, `buildWebui`
   and TinyGo config; update `intlgen` scan dirs and regenerate `en.json`.
3. Update `scripts/ci-*`, `Makefile`, `.gitignore`, `go.mod` via `go mod tidy`.
4. Update the docs and `00-index.md`/`doc/roadmap.md`; run doc-check and the
   reference grep.
5. Run the Definition of done, commit on
   `step/M12-22-remove-wasm-shell`, flip the index rows, merge to `main`.

## Tests

- Existing JS tests (`./scripts/run-js-tests.sh`) cover the sole shell.
- Go tests: `internal/browser/intl` and `intlgen` tests run without the Go
  shell; `internal/make` tests pass after removing `buildWebui`; any deleted
  wasm-only tests are gone.
- `TestShellSelector`/`TestHTTPConfigShellFromEnv` are deleted with the
  selector; a replacement test asserts `/` and `/index.html` serve the JS
  document with `text/html; charset=utf-8` and `Cache-Control: no-cache`.

## Definition of done

- `go mod tidy` produces no diff on a second run.
- `make build` passes without TinyGo being invoked (and verify with TinyGo
  absent or by log inspection).
- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-js-tests.sh` passes.
- `./scripts/doc-check.sh` passes.
- `./scripts/ci-lint.sh` passes (or only pre-existing environment blockers,
  recorded).
- `make check` passes in a prepared environment (if `spk`/e2e prerequisites
  are missing on this host, record the exact pre-existing blockers per the
  project notes rather than weakening tests).
- Repository grep for the removed paths/tooling has no live references outside
  `doc/plan-steps/`.
- Commit `M12-22: remove the Go/WASM shell and TinyGo build` on branch
  `step/M12-22-remove-wasm-shell`, mark all M12 Progress rows implemented, and
  merge to `main`.

## Pitfalls

- Do not delete `internal/browser/intl` with the shell: server templates and
  the `GET /shell/api/locale/{locale}` bridge endpoint import it. Only remove
  the Go-shell AST test and update `intlgen`'s scan directories.
- Do not delete `internal/common/*` packages used by the server (`powerbox`,
  `appinfo`, `types`, `tabstate`, `a11y`, `appids`) just because the old shell
  used them; check with `go vet ./...`/`go mod tidy`/`rg` before removing.
- `go mod tidy` may drop indirect dependencies the server's capnp/websocket/
  sqlite stack needs if build tags hide usage; review the diff and run
  `make build`/tests afterwards. Do not hand-edit `go.sum`.
- `scripts/ci-lint.sh`'s `go generate ./internal/browser/intl/...` still runs
  and must be a no-op after the JS scan change; run it and check the diff
  before committing.
- Docs mention TinyGo/wasm in several places (hardening, debugging, testing,
  ci, i18n, accessibility, roadmap, README/CONTRIBUTING). Grep for them and
  update; `doc-check.sh` validates commands and may flag a removed command or
  file link.
- `internal/server/embed/.gitignore` and generated artifacts: confirm
  `git status` has no untracked `webui.wasm`/`wasm_exec.js` after the build;
  `git check-ignore` the paths to know whether they were tracked.
- Do not leave the selector env var in code/config docs; the final shell is
  unconditional. `WEBUI_SHELL` in historical plan-step files is fine.

## Implementation notes

- **R1 (single JS shell).** `internal/server/embed/index.html` is now the JS
  loader (copied from the deleted `index-js.html`); `index-js.html`,
  `wasm_exec.js`, `webui.wasm` and `embed/.gitignore` are gone, and
  `embed.go` no longer embeds `*.wasm`/`*.js` (only `*.html`, `*.css`,
  `shell`, `_dev/*`, `icons/*`). `HTTPConfig.Shell` and the `WEBUI_SHELL`
  parsing in `config.go` were removed. `server.go`'s `handleShellIndex` serves
  the embedded `index.html` unconditionally at `/` and `/index.html` with
  `text/html; charset=utf-8` and `Cache-Control: no-cache`. The selector tests
  (`shell_selector_test.go`: `TestShellSelector`,
  `TestHTTPConfigShellFromEnv`) were replaced by
  `internal/server/main/shell_index_test.go`'s `TestShellIndexServesJSDocument`
  (same HTML/header assertions plus the asset file-server checks).
- **R2 (deleted shell/tooling).** Deleted `cmd/webui/`, `internal/browser/main/`,
  `internal/browser/intl/shell_strings_test.go`,
  `internal/browser/intl/string-allowlist.txt` (used only by the deleted Go
  gate), and `scripts/run-wasm-tests.sh`. `internal/browser/intl` and
  `intlgen` stay; `intlgen.scanDirs` is now only `internal/server/main` while
  `scanJSDirs` still scans `internal/server/embed/shell`, and
  `intlgen/main_test.go` moved its fixture Go source to `internal/server/main`.
  `internal/make/make.go` lost `buildWebui`, `findWasmExecJs`, `copyFile`, the
  `TinyGo`/`WithWasmExecJs` fields and flags, and `buildGo` no longer builds
  the web UI; `Makefile` `check` no longer calls the deleted script, `clean`
  no longer removes `webui.wasm`, and `update-deps` no longer fetches the
  removed shell dependencies. `scripts/ci-install-tools.sh` no longer installs
  TinyGo (`--minimal` still skips `spk`), `scripts/ci-lint.sh` dropped the
  wasm vet/lint/govulncheck groups and comments, and `.golangci.yml`/
  `coverage.sh` comments were updated. `go mod tidy` dropped
  `zenhack.net/go/tea`, `zenhack.net/go/jsapi` and
  `zenhack.net/go/websocket-capnp`; `zenhack.net/go/util` and the server
  capnp/sqlite stack remain.
  - **Deviation: the JS scan needed to account for helper wrappers.** With the
    Go shell gone, `intlgen -check` reported ~49 live JS-shell keys as unused
    because they are passed through local wrappers (`l10nText`, `localText`,
    `currentT`, `translate`, `errorMessage`), ternaries in the key argument, or
    a lookup table. `jsscan.TKeys` now scans the first key-bearing argument of
    those helpers, collects `?`/`:` ternary branch literals (ignoring strings
    in the condition), and skips nested expressions; `TestIntlGenScansJSHelperKeys`
    covers wrappers/ternaries/missing keys. The remaining lookup-table call
    sites were rewritten to call `t("key")` directly (`account.js` pronoun
    labels, `sharing.js` expiry labels, `apps.js` installed-version label) so
    the catalog has no invisible dynamic key.
  - Seven keys used only by the removed Go shell (`apps.unreadable_manifest`,
    `errors.apitokens_create`, `errors.no_login_install`,
    `errors.no_login_shared_links`, `errors.no_login_uninstall`,
    `errors.published_publish`, `powerbox.prepare_failed`) were removed from
    `en.json`; `go generate` leaves the catalog normalized and
    `intlgen -check` passes.
- **R3 (docs and hygiene).** Updated `doc/develop/{testing,ci,i18n,accessibility,debugging,shell-bridge}.md`,
  `doc/hardening.md`, `doc/install.md`, `doc/roadmap.md`,
  `doc/frontend-client-resource-options.md` (option 8 marked implemented by
  M12, option 2 obsolete, baseline rewritten for the JS shell),
  `doc/resource-monitoring-options.md`, `CONTRIBUTING.md`, `Vagrantfile`, and
  code comments referencing the deleted package. `scripts/fixme-allowlist.txt`
  is empty and the `doc/hardening.md` accepted-risk list now records that the
  two wasm-shell markers were removed with the shell.
- **Tests / verification.** `go mod tidy` is stable; `make build` passed with
  TinyGo absent from `PATH` (log shows only the C build, capnp generation and
  Go executables). `./scripts/run-tests.sh -count=1 -timeout 30m`,
  `./scripts/run-js-tests.sh` (156 tests), `./scripts/doc-check.sh`,
  `./scripts/check-fixmes.sh`, `./scripts/ci-lint.sh` (gofmt, vet,
  golangci-lint, intlgen gates, fixme/workflow gates, govulncheck) all pass.
  Repository grep for `webui.wasm|cmd/webui|internal/browser/main|run-wasm-tests|TinyGo|tinygo|WEBUI_SHELL|index-js`
  outside `doc/plan-steps/` returns no matches. The manual browser DoD was not
  run (no browser/dev server here); the root-document serving is covered by
  `TestShellIndexServesJSDocument` and the JS shell suite. No database schema
  change, so no legacy-import parity mapping. This was the last planned step;
  no planned steps remain.
