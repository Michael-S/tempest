# M10-06 - Broaden static analysis: staticcheck, gosec, govulncheck, actionlint

Milestone: M10 - Best-practices review
Plan item: M10.6 (review finding 6)
Depends on: M10-05 (workflow edits; do that first to avoid merge conflicts)
Blocks: M10-13 (enables errcheck on top of this toolchain)
Size: 1 day
Status: not started

## Context

`scripts/ci-lint.sh` (commit `a39ffae`) runs:

1. `gofmt -l .`
2. `go vet` on host packages list + `GOOS=js GOARCH=wasm go vet ./internal/browser/... ./cmd/webui/`
3. `shellcheck scripts/*.sh` (if installed)
4. `(cd internal/browser/intl && go generate ./...)` + `git diff` check +
   `go run ./internal/browser/intl/cmd/intlgen -root . -check`
5. `./scripts/check-fixmes.sh`

`scripts/ci-install-tools.sh` installs Go, `capnpc-go`, TinyGo, `spk`, and
`bpf_asm` into `$TEMPEST_CI_PREFIX` (default `~/.local`, cache key in
`ci.yml` hashes `scripts/ci-install-tools.sh` and `go.mod`).

Gaps:

- No `staticcheck`, no `gosec`, no `govulncheck` (dependency vulnerability
  scan). `errcheck` is intentionally deferred to `M10-13` because the current
  tree has ignored-error calls that need triage first.
- `.github/actionlint.yaml` exists but `actionlint` is not installed or run.
- No shell lint beyond shellcheck (no shfmt).

The common Go binary golangci-lint bundles staticcheck, gosec, misspell,
revive, errcheck, etc. and is the simplest way to add several linters at once
with one pinned binary and one config file.

## Goal

CI fails on staticcheck/gosec findings (with documented exceptions), shell
workflow YAML errors (actionlint), and known Go vulnerabilities (govulncheck),
using pinned tool versions installed by `ci-install-tools.sh` and cached like
the rest of the toolchain. Local developers can run the same lint via
`scripts/ci-lint.sh`.

## Requirements

R1. **Install tools in `scripts/ci-install-tools.sh`** (all version-pinned
   constants at the top next to `GO_VERSION` etc.):
   - `golangci-lint` — use the official release binary download for
     `linux-amd64` into `$prefix/bin/golangci-lint` (mirror the TinyGo
     version-check pattern: run `"$prefix/bin/golangci-lint" version` and
     compare to the pinned version; tarball URL from
     `https://github.com/golangci/golangci-lint/releases/download/v<VER>/golangci-lint-<VER>-linux-amd64.tar.gz`,
     extract the binary). Alternatively `GOBIN="$prefix/bin" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v<VER>`
     if the release tarball is unavailable; pick one and document it.
     Install in both default and `--minimal` modes (lint job uses
     `--minimal`).
   - `actionlint` — download the official `linux_amd64` release tarball to
     `$prefix/bin/actionlint`, pinned version, version-checked like the
     others.
   - `govulncheck` — `GOBIN="$prefix/bin" go install golang.org/x/vuln/cmd/govulncheck@v<VER>`
     with a pinned version (verify it resolves with the Go toolchain; add to
     the default and minimal installs).
   - `shellcheck` remains a system package installed by the workflow's apt
     step (not this script); keep the graceful skip in `ci-lint.sh`.
   Increment the cache key automatically because the cache hashes
   `scripts/ci-install-tools.sh`.

R2. Add `.golangci.yml` for golangci-lint v2 (use `version: "2"` schema; if
   the pinned version is v1, use the matching schema and say so in a comment):
   - enable: `staticcheck`, `govet`, `gosec`, `misspell`, `revive` (or
     `unused`, `ineffassign` if revive is noisy), `bodyclose`, `unconvert`,
     `errorlint` where practical. Do **not** enable `errcheck` yet (M10-13);
     list it as a known-disabled linter with a comment.
   - exclude generated code paths: `^capnp/.*\.capnp\.go$`,
     `^internal/config/config\.go$` (generated at build time) and testdata.
   - configure any unavoidable exemptions explicitly with a comment (e.g.
     `gosec` G104 etc. should be fixed or `//nolint:gosec // reason`), and
     avoid a blanket `exclude-use-defaults` disable.
   - Run it once on the current tree and **fix all findings** or add
     justified `//nolint:<linter> // <reason>` lines. Do not silence whole
     packages.

R3. Update `scripts/ci-lint.sh`:
   - Replace/keep the existing checks; add `golangci-lint run` for host
     packages using the same explicit package list as the go vet section
     (`./internal/server/... ./internal/common/... ./internal/make/... ./pkg/... ./cmd/tempest/... ./cmd/tempest-grain-agent/... ./cmd/tempest-make-invite/... ./cmd/tempest-make-user/... ./cmd/tempest-release-key/... ./cmd/sandstorm-import-tool/... ./cmd/test-app/...`; add `./cmd/tempest-*` if any are missing from the vet list — keep vet and golangci-lint package lists identical) and
     `GOOS=js GOARCH=wasm golangci-lint run ./internal/browser/... ./cmd/webui/`
     for the wasm packages. If golangci-lint is not installed locally, fail
     with a clear "run scripts/ci-install-tools.sh" message (unlike shellcheck,
     which is optional) **or** skip with a loud warning — pick one; CI must
     always have it and must fail if missing in CI. Recommended: require it in
     CI, locally print how to install and exit 1 if absent when `CI` is set,
     warn+skip otherwise.
   - Add `govulncheck` over the same host package list and the wasm packages
     (`GOOS=js GOARCH=wasm govulncheck ./internal/browser/... ./cmd/webui/`).
     govulncheck needs the vulnerability database network; in CI it is
     available. Locally, if offline, allow `GOVULNCHECK_OFFLINE=1` to skip with
     a warning, and document that CI does not skip. If the current tree has
     known vulnerabilities, fix or pin fixed versions; if the only fix is an
     unreleased dependency, record it in `doc/hardening.md` under accepted
     risks with the advisory id (do not silently ignore).
   - Add `actionlint` (run at repository root; it picks up
     `.github/actionlint.yaml`): `actionlint` with no args. Make missing
     actionlint a CI failure (installed by R1).
   - Keep gofmt, go vet, shellcheck, intlgen check, and FIXME gate.

R4. Update `doc/develop/ci.md`'s `lint` job list to name the new tools, the
   pinned versions, the `.golangci.yml` config, and govulncheck's network
   dependence. Mention the local command (`./scripts/ci-install-tools.sh` then
   `./scripts/ci-lint.sh`).

R5. No new `make` target is required, but keep `make check` as-is (it runs
   doc-check/fixmes/tests/e2e; CI runs ci-lint separately per the existing
   docs). Optionally add a `lint` Makefile target — if you do, `doc-check.sh`
   validates make targets in docs; update the docs if referenced.

## Design

One config (`golangci.yml`) instead of many ad-hoc linters keeps CI fast (one
pass over the packages) while enabling staticcheck/gosec/misspell. `go vet` is
already run and golangci-lint's govet is partly redundant; keep both initially
(the explicit package split for GOOS=js is required either way) and note that a
future step may drop the duplicated vet call.

Run order in `ci-lint.sh`: gofmt → vet → golangci-lint → shellcheck → actionlint
→ intlgen → fixmes → govulncheck (govulncheck last because it is network/slow
and produces a lot of output on findings).

Baseline risk: enabling staticcheck/gosec may surface dozens of findings in a
3-year-old codebase. Budget time to fix real ones; for false positives, add a
targeted `//nolint:<name> // reason` at the line and mention it in the commit
message/Implementation notes. Never add `exclude-all-files` or disable a whole
linter without maintainer sign-off; if the volume is unmanageable, enable the
linter in `warn`/soft mode only with a follow-up step recorded (prefer fixing
over warning).

## Steps

1. `scripts/ci-install-tools.sh`: add pinned versions and install logic for
   golangci-lint, actionlint, govulncheck.
2. `.golangci.yml`: create config; run against host and wasm packages; fix or
   annotate findings.
3. `scripts/ci-lint.sh`: add the three tool invocations + missing-tool policy;
   align the host package list with the vet list.
4. Fix any findings in Go code (across packages) and run gofmt.
5. `doc/develop/ci.md`: document tools.
6. Commit on `step/M10-06-static-analysis` as
   `M10-06: add staticcheck/gosec, govulncheck, and actionlint to CI lint`.

## Tests

No new Go tests are required for tooling. Verification:

- `./scripts/ci-install-tools.sh --minimal` (in a temp prefix or the real
  `~/.local`) installs the pinned tools and prints PATH/env; rerunning is a
  no-op (version check).
- `./scripts/ci-lint.sh` passes on the final tree.
- Negative checks: a deliberate `gosec`-flagged pattern or a staticcheck issue
  in a scratch copy causes the lint to fail (run, observe, then remove the
  scratch change); a broken workflow YAML makes `actionlint` fail.
- `scripts/check-workflows.sh` (M10-05) still passes.
- `go test ./internal/...` + `make build` unaffected by linter-only changes.

## Legacy import parity

No schema or column change; importer untouched. Any dependency change from
govulncheck (if it requires bumping a module) must still pass the legacy
importer tests (`go test ./internal/server/database/legacy/...`).

## Definition of done

- `./scripts/ci-install-tools.sh` installs golangci-lint, actionlint, and
  govulncheck with pinned versions; `ci-lint.sh` runs them.
- `./scripts/ci-lint.sh` passes; `actionlint` parses all workflows.
- `make build` and `./scripts/run-tests.sh -count=1` pass.
- `scripts/doc-check.sh` and `scripts/check-fixmes.sh` pass.
- Branch `step/M10-06-static-analysis` merged to `main`; update `Status:` and
  the `M10-06` row in `00-index.md`.

## Pitfalls

- golangci-lint's `govet`/`staticcheck` may need the generated `*.capnp.go`
  and `internal/config/config.go` present; the lint job already runs
  `./configure --use-tinygo=false && make build` before `ci-lint.sh`, and the
  local command must do the same (`make build` first).
- `golangci-lint` must not be run as `run ./...` because of the wasm/host
  split; run the two package groups explicitly (same split as the existing
  `go vet`).
- `gosec` can be noisy about `G304` (file path variables) and `G204`
  (subprocess with variables) in the launcher/make code; triage those with
  comments or justified nolint lines. Do not globally exclude the rules
  without documenting why.
- `govulncheck` reports runtime symbols, not just modules; a finding may have
  no reachable path. Still handle it (upgrade or document).
- actionlint reads `.github/actionlint.yaml` for the self-hosted label; keep
  that config (do not delete it as "unused" after wiring the tool).
- Do not change the CI cache key path list beyond what is needed; the cache is
  keyed on `scripts/ci-install-tools.sh` so version bumps invalidate it.
- `ci-install-tools.sh --minimal` is used by the lint job; if you install the
  new tools only in the non-minimal path, the lint job will not have them.
