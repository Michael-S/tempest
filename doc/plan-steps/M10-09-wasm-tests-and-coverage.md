# M10-09 - Add wasm-shell tests and a coverage gate/artifact

Milestone: M10 - Best-practices review
Plan item: M10.9 (review finding 9)
Depends on: nothing
Blocks: nothing
Size: half a day
Status: implemented

## Context

Test coverage today:

- 159 `_test.go` files; concentrated in `internal/server/main` (68),
  `internal/server/database` (21), `cmd/tempest` (10), `internal/server/session`
  (5), `internal/server/database/legacy` (5), `internal/common/powerbox` (5),
  `internal/server/settings` (4), `internal/e2e` (4), etc.
- **No tests in `internal/browser/main` or `cmd/webui`** (only
  `internal/browser/intl` has tests). `internal/browser/main` imports
  `syscall/js` and builds only for `GOOS=js GOARCH=wasm`, so
  `scripts/run-tests.sh` deliberately skips it (`run-tests.sh:5-15` comment).
  `make build` only type-checks it.
- `internal/browser/main/tabid.go` has pure functions (`validTabID`,
  `randomTabID` uses JS) but is wasm-only; `tabstate.go`, `view.go`,
  `message.go` hold pure logic mixed with `syscall/js` access.
- Go 1.27.5 ships `$(go env GOROOT)/lib/wasm/go_js_wasm_exec` (and
  `wasm_exec_node.js`); `node` is present on this host and on GitHub
  `ubuntu-latest` runners. It lets `go test` run wasm test binaries under Node:

  ```sh
  GOOS=js GOARCH=wasm go test -exec="$(go env GOROOT)/lib/wasm/go_js_wasm_exec" ./internal/browser/main
  ```

  (`misc/wasm/go_js_wasm_exec` exists on older Go versions; check both paths
  in the script.)
- No coverage measurement: `scripts/run-tests.sh` passes a fixed package list
  to `go test` without `-coverprofile`; CI (`ci.yml` unit job) runs
  `./scripts/run-tests.sh -race` and uploads only failure artifacts.
- `doc/develop/testing.md` documents the layered suite but not a coverage
  workflow.

## Goal

The wasm shell has at least a real test suite covering pure logic runnable
under Node in CI; every host test run produces a coverage profile, CI uploads
it, and a checked-in baseline prevents silent coverage regressions.

## Requirements

R1. Add `scripts/run-wasm-tests.sh`:
   - `#!/usr/bin/env bash`, `set -euo pipefail`, cd to repo root.
   - Resolve the wasm exec wrapper:
     `"$(go env GOROOT)/lib/wasm/go_js_wasm_exec"` if present, else
     `"$(go env GOROOT)/misc/wasm/go_js_wasm_exec"`; if neither exists or
     `node` is not on `PATH`, print a clear message and exit 2 (local
     developers) or exit 1 if `CI` is set (CI must not silently skip).
   - Run `GOOS=js GOARCH=wasm go test -exec="$wrapper" "$@" ./internal/browser/main ./cmd/webui`.
     Note: `cmd/webui` has no tests yet; `go test` compiles and runs its test
     binary (with no tests) under Node; keep it so package-level init is
     exercised. If `cmd/webui` has no non-test files that support a test binary
     under Node, drop it from the script and say why in a comment (verify by
     running).
   - Ensure CI's `unit` job installs/expects Node (ubuntu-latest has Node); add
     the script invocation to `ci.yml`'s unit job (after `run-tests.sh` or
     before; do not require TinyGo) and to `make check` only if it works in the
     local environment (it should on this host; if `node` is absent, `make
     check` can leave it to CI — prefer requiring it since Node is present and
     document the dependency in `doc/develop/testing.md` and
     `CONTRIBUTING.md`).

R2. Add tests in `internal/browser/main/*_test.go` that run under the wasm exec
   and avoid touching the DOM:
   - `tabid_test.go`: `TestValidTabID` (accepts 22-char base64url, rejects short
     `abc`, long >64, invalid chars/`=` padding, CR/LF per `validTabID` rules;
     mirror `internal/server/main/tabid_test.go`'s cases and
     `internal/common/tabstate` limits where applicable).
   - If `tabstate.go`/`route.go`/`message.go` contain pure helpers (no
     `js.Global`), add focused table tests for one or two (e.g. `chooseFocus`-
     equivalent in `Model`, tab persistence decision helpers). Do not write
     tests that require `window`, `document`, `localStorage`, or a websocket;
     those need a browser harness and are out of scope.
   - If a pure helper is only reachable through a `js.Global()` call, extract
     the pure part into a new host-buildable package under
     `internal/common/...` (e.g. `internal/common/ui` or extend
     `internal/common/tabstate`) and test it normally in
     `scripts/run-tests.sh`, then call it from the wasm shell. Either approach
     is acceptable; do not force a large refactor.
   - Tests must be deterministic and fast under Node; avoid timers/`setTimeout`.

R3. Coverage workflow:
   - Add `scripts/coverage.sh` (executable, `set -euo pipefail`) that runs the
     same host package list as `scripts/run-tests.sh` (read it from that script
     or duplicate the list with a comment; prefer a shared variable if you
     factor `run-tests.sh`) with `-covermode=atomic -coverprofile=_build/coverage.out`
     and extra args, computes the total using
     `go tool cover -func=_build/coverage.out | tail -1`, prints it, and
     compares against `scripts/coverage-baseline.txt`.
     - Baseline file format: one line, `NN.N` (e.g. `37.4`) plus a comment
       line/description; `--update-baseline` rewrites it from the current run.
     - Fail if total < baseline − 1.0 percentage points (document the slack);
       allow a tolerance env override `COVERAGE_SLACK` for local use.
     - If coverage increased, print the new total but do not auto-update the
       baseline; instruct to commit `--update-baseline` when raising the floor.
   - Create the baseline by running the suite once during implementation and
     committing the measured value (do **not** guess a number; the committed
     baseline must come from a real run on the current tree).
   - Wire into `.github/workflows/ci.yml` unit job: run
     `./scripts/run-tests.sh -race -coverprofile=coverage.out -covermode=atomic`?
     `run-tests.sh` already forwards args to `go test`, so change the CI step
     to pass `-coverprofile=coverage.out -covermode=atomic` (note `-race` and
     `-covermode=atomic` are compatible) and then run
     `./scripts/coverage.sh` (or a `--check` mode that reads the existing
     profile to avoid running tests twice; design `coverage.sh` to accept a
     profile path / `--check-file _build/coverage.out` so CI runs tests once).
     Upload `coverage.out` as a workflow artifact (e.g. name `coverage`,
     `if: always()` or on success+failure) in the unit job.
   - Keep `scripts/run-tests.sh`'s behavior unchanged when called with no
     coverage args.

R4. Document in `doc/develop/testing.md`:
   - the wasm test command and Node requirement (`scripts/run-wasm-tests.sh`);
   - the coverage command, baseline file, update procedure, and CI artifact;
   - that browser/DOM behavior is still covered by manual checks/e2e, not unit
     tests.
   `CONTRIBUTING.md`'s build/test section mentions the new scripts.

## Design

Wasm tests under Node: `go test` builds a wasm binary and the `-exec` wrapper
runs it with `node` plus `wasm_exec.js`. Package `internal/browser/main` imports
`syscall/js`; its `init` functions must not call `js.Global()` at startup or
the test binary panics under Node (if it does, the test step reveals that and
tests only pure files that can be split out — inspect `main.go`/`init` before
writing tests). Test function names and assertions are normal Go; no DOM
needed for pure helpers. Keep a comment in the test file explaining it runs
only under `GOOS=js`.

Coverage: `go test -coverprofile` counts only the packages listed; the e2e
package (`internal/e2e`) is separate and not included in the host run list
(`run-tests.sh` doesn't include `./internal/e2e/...`). Do not include e2e in
the coverage baseline (it needs `_build/test-app.spk` and slow harness). The
coverage number is a floor, not a target; the goal is to prevent regressions.

CI step ordering: the existing unit job runs `make test-app` before tests;
coverage args do not change that. `-race` + `-covermode=atomic` are compatible;
with `-race` alone the profile mode defaults to `set`; pass `-covermode=atomic`
explicitly. If converting `run-tests.sh`'s output to a log with `tee`
(`ci.yml` uses `2>&1 | tee "$CI_TEST_LOG"`), preserve `PIPESTATUS` via the
existing pattern or add `set -o pipefail`; do not lose the test exit code.

## Steps

1. Inspect `internal/browser/main` for `init()`/package-level `js.Global()`
   calls; write pure tests and the wasm runner script.
2. Add `scripts/coverage.sh`, measure baseline, commit
   `scripts/coverage-baseline.txt`.
3. Update `ci.yml` unit job (coverage args, `coverage.sh --check-file`,
   artifact upload, wasm tests) and `doc/develop/testing.md`,
   `CONTRIBUTING.md`.
4. Run checks; commit on `step/M10-09-wasm-tests-coverage` as
   `M10-09: add wasm shell tests and coverage baseline`.

## Tests

- `scripts/run-wasm-tests.sh` runs `TestValidTabID` (and any other new wasm
  tests) green under Node; with no `node`, exits with a clear message.
- `scripts/coverage.sh` passes at the committed baseline, and fails when given
  a profile below baseline − slack (test with a temporary/fake profile or
  `--check-file`).
- Existing `./scripts/run-tests.sh -count=1` still behaves the same without
  coverage args.
- `TestValidTabID` etc. fail when `validTabID` is mutated (RED proof).

## Legacy import parity

No database schema or column change; importer untouched.

## Definition of done

- `scripts/run-wasm-tests.sh` passes on this host (node present); CI unit job
  runs it and uploads `coverage.out`.
- `scripts/coverage.sh --check-file` passes against a fresh CI-style run.
- `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh`, `scripts/ci-lint.sh` pass.
- `doc/develop/testing.md` and `CONTRIBUTING.md` document the new commands.
- Branch `step/M10-09-wasm-tests-coverage` merged to `main`; update `Status:`
  and the `M10-09` row in `00-index.md`.

## Pitfalls

- Do not run `go test ./internal/browser/main` on the host; it fails with
  "build constraints exclude all Go files" / missing `syscall/js`. Always set
  `GOOS=js GOARCH=wasm` and `-exec=<wrapper>`.
- `go_js_wasm_exec` needs `node` on `PATH`; CI's `ubuntu-latest` includes it,
  but local dev machines may not. Make the failure message name the missing
  dependency.
- Do not add DOM/websocket tests; they will hang or panic under Node without a
  browser harness. Test pure helpers or extract them into a host-buildable
  package.
- The coverage baseline must be measured, not invented; if tests are flaky or
  the number moves between runs by more than the slack, investigate before
  committing a baseline. `-race` can change timing but not coverage.
- Preserve the exit status through `tee` in `ci.yml`; the existing unit step
  uses `2>&1 | tee "$CI_TEST_LOG"` without pipefail, so a failing `go test`
  can be masked if you are not careful. Add `set -o pipefail` or use
  `PIPESTATUS` (the lint/cli pattern in `run-privileged-tests.sh` is a good
  reference).
- Coverage from `-race` + `-coverprofile` works, but use `-covermode=atomic`
  explicitly; `-covermode=set` with `-race` may be rejected or inaccurate.
- `scripts/coverage.sh` must not include `./internal/e2e/...` or wasm packages
  (they cannot build on the host / need build assets).
- The `internal/browser/intl` tests are host-buildable and already in
  `run-tests.sh`; do not move them.

## Implementation notes

Implemented on `step/M10-09-wasm-tests-coverage`:

- **R1:** `scripts/run-wasm-tests.sh` resolves
  `$(go env GOROOT)/lib/wasm/go_js_wasm_exec` then
  `misc/wasm/go_js_wasm_exec`, checks `node`, and exits 2 locally (1 when `CI`
  is set) with the missing dependency named. It runs `GOOS=js GOARCH=wasm go
  test -exec=... "$@" ./internal/browser/main ./cmd/webui`. **Deviation:** the
  exec wrapper is prefixed with `env -i HOME=... PATH=... TMPDIR=...` because
  Go's wasm loader has a 12 KiB limit on argv+environment and a normal
  developer shell exceeds it (the test binary needs no more). **Deviation:**
  added `cmd/webui/main_test.go` (`TestMainBuildsUnderWasm`) because `go test`
  on a package with no test files does not build/run a test binary under Node;
  the smoke test gives `cmd/webui` a real test binary, so the package stays in
  the script. `make check` now runs the script.
- **R2:** `internal/browser/main/tabid_test.go` has `TestValidTabID` (12 cases:
  valid 16/22/64-char base64url and url-alphabet ids; empty, short, >64,
  `=` padding, invalid char, CR/LF). `internal/browser/main/shell_pure_test.go`
  adds pure table tests `TestAllPermissions`, `TestRolePermissions`,
  `TestMarketCategories`, `TestFilterMarketEntries`, `TestTruncateRunes`,
  `TestEatPrefix`, `TestServerAddr`; both files carry `//go:build js && wasm`
  and a no-DOM comment. **Deviation/bug fix:** both shell and server
  `validTabID` now reject CR/LF explicitly (Go's base64 decoder ignores
  newlines, so a newline-padded id passed the old length+decode check); locked
  by `TestValidTabID` and the new host test
  `TestValidTabIDRejectsNewlines` in `internal/server/main/tabid_test.go`.
  RED proven by temporarily removing the shell length/CRLF guards: the named
  cases failed; restored. No DOM/localStorage/websocket tests were added.
- **R3:** `scripts/coverage.sh` duplicates the `run-tests.sh` host package list
  (R3 allowed; `run-tests.sh` is unchanged, and `M10-11`'s note now says so),
  runs with `-covermode=atomic -coverprofile=_build/coverage.out`, prints the
  `go tool cover -func` total, fails below baseline minus `COVERAGE_SLACK`
  (default 1.0), and supports `--check-file PROFILE` and `--update-baseline`.
  `scripts/coverage-baseline.txt` was measured once on the current tree:
  **65.4**. Verified `--check-file` passes at 65.4 on a fresh
  `-race -coverprofile=_build/ci-coverage.out -covermode=atomic` run, fails at
  0.0 on a synthetic low profile, and the `COVERAGE_SLACK=100` override passes
  that low profile. CI `unit` now runs tests with `set -o pipefail` + coverage
  args, runs `coverage.sh --check-file`, runs `run-wasm-tests.sh`, and uploads
  `_build/coverage.out` as the `coverage` artifact (always, 14 days).
- **R4:** `doc/develop/testing.md` documents the wasm tests, Node requirement,
  coverage workflow/baseline/CI artifact, and that DOM behavior is manual/e2e
  only; `CONTRIBUTING.md` adds Node to prerequisites and the two scripts to the
  test/full-gate sections. `doc/develop/ci.md` was also updated because its
  `unit` job description became stale.
- **Legacy import parity:** no database schema/column change; importer and
  `M7-05a` parity table untouched.
- **Verification:** `make build`, `./scripts/run-tests.sh -count=1`,
  `./scripts/run-tests.sh -race -coverprofile=_build/ci-coverage.out
  -covermode=atomic`, `./scripts/coverage.sh --check-file
  _build/ci-coverage.out`, `./scripts/run-wasm-tests.sh`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass (`shellcheck` is not
  installed on this host; govulncheck run with `GOVULNCHECK_OFFLINE=1`). The
  then-flaky `TestSaveConcurrent` (`database is locked`) and
  `TestConnectProxiesBytes` (`TempDir` cleanup) each failed once during full
  runs, passed standalone, and passed on rerun; both have since been fixed
  (`TestSaveConcurrent`'s save path avoids SQLite's read-to-write upgrade and
  retries lock contention, and the network audit row is written before the
  connection leaves the server's open set). Manual browser/DOM checks were not
  run (no browser harness); the
  wasm tests avoid the DOM by design.
