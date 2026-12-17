# M10-11 - Complete `.PHONY` and make `run-tests.sh` strict

Milestone: M10 - Best-practices review
Plan item: M10.11 (review finding 11)
Depends on: M10-02 (also edits the Makefile `clean` target)
Blocks: nothing
Size: 1 hour
Status: implemented

## Context

`Makefile:49` (commit `a39ffae`; was 44 before `M10-02`) declares:

```make
.PHONY: all configure build run check clean nuke install uninstall
```

Targets defined in the Makefile: `all` (delegates to `build`), `build install
uninstall dev test-app export-import` (line 2, shell out to `go run
./internal/make $@`), `update-deps` (line 5), `clean` (line 26), `check`
(line 41), `nuke` (line 46) — after `M10-02`; at `a39ffae` `check` was 36 and
`nuke` 41.

Missing from `.PHONY`: `dev`, `test-app`, `export-import`, `update-deps`.
Without `.PHONY`, a file or directory with one of those names would suppress
the recipe (`make dev` would report "up to date"). `configure` is a real
executable file (`./configure`, 60 bytes) rather than a Makefile target, yet
it is listed in `.PHONY`; harmless but odd — note it or leave it.

`scripts/run-tests.sh`:

```sh
#!/usr/bin/env bash
# Runs the test suite, adding any arguments as extra flags to `go test`.
# Takes care of passing paths.
...
cd "$(dirname "$0")/.." || exit 1
go test "$@" \
	./internal/server/... \
	...
```

It lacks `set -euo pipefail` (unlike `scripts/check-fixmes.sh`,
`scripts/run-e2e.sh` (`set -uo pipefail`), `scripts/run-privileged-tests.sh`,
`scripts/ci-lint.sh`, `scripts/doc-check.sh`). Because the script's final
command is `go test`, the exit status is usually preserved, but a failure of
`cd` is only handled by `|| exit 1`, and unset variables/typos would not be
caught. It also has no trailing newline consistency issues to fix.

## Goal

All non-file Make targets are phony, so recipes always run even if a file of
the same name exists; `scripts/run-tests.sh` uses the same strict shell mode
as the other scripts and keeps forwarding args/exit status correctly.

## Requirements

R1. In `Makefile`, update `.PHONY` to include every target that does not
   produce a file named after itself: at minimum add `dev`, `test-app`,
   `export-import`, `update-deps`; keep the existing entries. Decide whether
   `configure` stays (there is a checked-in `./configure` script, not a
   target; either keep it — harmless — or remove it with a comment; do not
   remove `build`, `install`, `uninstall`, `run`, `check`, `clean`, `nuke`,
   `all`). Verify with `make -n update-deps`, `make -n dev`, `make -n test-app`
   that the recipe prints (it is fine that `make -n` shows the `go run` line).

R2. Add an optional regression check? Preferred: keep it simple and verify
   manually that creating a file named `dev` and running `make dev` still
   executes the recipe (delete the file afterwards; do not commit it). A
   shell/CI check for `.PHONY` completeness is optional; if added, put it in
   `scripts/check-workflows.sh` or a new tiny `scripts/check-makefile.sh` and
   call it from `scripts/ci-lint.sh` (coordinate with M10-05/M10-06). Do not
   add a flaky heuristic; this is a static file, manual verification in the
   DoD is enough.

R3. In `scripts/run-tests.sh`:
   - Add `set -euo pipefail` after the shebang/comment block (before `cd`).
   - Keep `cd "$(dirname "$0")/.." || exit 1` and the exact package list
     (do not add/remove packages here; `M10-09` finished without refactoring
     the list, and `scripts/coverage.sh` duplicates it — keep both in sync).
   - Keep `go test "$@" ...` as the last command so its exit status is the
     script's status; with `set -e` a failing `go test` exits immediately with
     that status. Confirm `./scripts/run-tests.sh -run '^$'` (no tests, exit
     0) and a failing run (`-run '^TestNonexistent$'` still exits 0 because no
     tests matched; to test failure use a deliberately failing command or
     rely on existing known test; do not add a permanent failing test).
   - Run `shellcheck scripts/run-tests.sh` (if available) and ensure no
     warnings (the script has no unquoted expansions beyond `"$@"`).

R4. Do not touch `scripts/run-e2e.sh`/`run-privileged-tests.sh` in this step
   (`run-e2e.sh` intentionally avoids `-e` to capture `status=$?` after the
   test command; `run-privileged-tests.sh` uses `set -uo pipefail` and
   `PIPESTATUS` deliberately — leave them).

## Design

`.PHONY` is purely declarative; missing entries are a latent bug only when a
file with the target's name exists. Listing all recipe-only targets is
standard. For `run-tests.sh`, `set -e` is safe because `cd ... || exit 1` is
explicit and `go test` is the final command; `pipefail` has no pipes in the
script but keeps the convention uniform.

## Steps

1. Edit `Makefile` `.PHONY` line.
2. Edit `scripts/run-tests.sh` to add `set -euo pipefail`.
3. Run checks and shellcheck.
4. Commit on `step/M10-11-phony-run-tests` as
   `M10-11: complete .PHONY and enable strict mode in run-tests.sh`.

## Tests

- `shellcheck scripts/run-tests.sh` (if installed) passes.
- Manual phony check: `touch dev && make dev; rm dev` executes the recipe
  (then ensure `dev` is removed).
- `./scripts/run-tests.sh -count=1` still passes and forwards args
  (e.g. `-run TestFoo`).
- `scripts/doc-check.sh` still parses the Makefile targets (do not rename
  them).

## Legacy import parity

No database schema or column change; importer untouched.

## Definition of done

- `.PHONY` contains all the recipe-only targets; `make -n dev`,
  `make -n update-deps`, `make -n test-app` print recipes.
- `shellcheck scripts/run-tests.sh` is clean; `./scripts/run-tests.sh -count=1`
  passes.
- `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass.
- Branch `step/M10-11-phony-run-tests` merged to `main`; update `Status:` and
  the `M10-11` row in `00-index.md`.

## Pitfalls

- Do not add `set -e` to `scripts/run-e2e.sh` in this step: it deliberately
  captures `$?` after `go test` and needs the non-`-e` behavior. `run-tests.sh`
  is the only script changed.
- `make -n dev` prints `go run ./internal/make dev ...`; that is expected
  because the targets shell out via `go run`. Do not replace the delegated
  build system.
- Keeping `configure` in `.PHONY` is harmless even though it is a checked-in
  script; do not remove targets that `doc-check.sh` validates against docs
  (`build`, `check`, `install`, `test-app`, etc. are referenced).
- Do not alter the package list in `run-tests.sh`; that list is coupled to
  `scripts/run-tests.sh` comments and the GOOS split.
- If you add a CI check for `.PHONY`, avoid fragile Makefile parsing; the
  existing doc-check parser at `scripts/doc-check.sh` already shows the regex
  used for targets — reuse it if needed.

## Implementation notes

- `.PHONY` now lists `dev`, `test-app`, `export-import` and `update-deps` in
  addition to the existing entries (`all configure build run check clean nuke
  install uninstall`). `configure` was kept: there is a checked-in `./configure`
  script, not a target, and the entry is harmless; `run` also has no target in
  the Makefile today and was kept for the same reason.
- `scripts/run-tests.sh` gained `set -euo pipefail` before `cd`. The package
  list is unchanged and still matches `scripts/coverage.sh`.
- The optional `.PHONY` CI check (R2) was not added; verification is manual
  with `make -n`.
- Verified: `make -n dev`, `make -n update-deps` and `make -n test-app` print
  the `go run ./internal/make ...` recipes; `touch dev && make -n dev` still
  printed the recipe and the file was removed afterwards; `bash -n
  scripts/run-tests.sh` is clean. `shellcheck` is not installed on this host
  (`scripts/ci-lint.sh` skipped it; CI installs it), so the shellcheck DoD item
  was not run locally. `./scripts/run-tests.sh -count=1`,
  `scripts/check-fixmes.sh`, `scripts/doc-check.sh` and `scripts/ci-lint.sh`
  all pass. No new test was added (static change); no database schema change,
  importer untouched.
