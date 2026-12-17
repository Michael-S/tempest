# Contributing to Tempest

Thanks for helping. This page covers how to build and test the tree, how work
is split into step files under `doc/plan-steps/`, and the rules that keep
migrations from Sandstorm lossless.

## Build and test

Prerequisites are listed in [Install](doc/install.md): Go 1.27.5+,
`capnp`/`capnpc-go`, tinygo (or `--use-tinygo=false` in `./configure`),
`bpf_asm`, `spk` (only for packaging the test app), and Node.js (to run the
wasm shell tests under `scripts/run-wasm-tests.sh`).

```sh
./configure
make build
make test-app
```

`make build` is the whole-tree build check (it also type-checks the wasm shell
in `internal/browser`). `make test-app` packs `_build/test-app.spk` and
`_build/test-app-v2.spk` and needs `spk` on `PATH` and, on a host without a
Sandstorm install, `SANDSTORM_INCLUDE` pointing at a Sandstorm source tree's
schema directory (`bundle/usr/include`).

The tests are layered (see [Testing](doc/develop/testing.md)):

```sh
./scripts/run-tests.sh
./scripts/run-wasm-tests.sh
./scripts/coverage.sh
./scripts/run-e2e.sh
```

`run-tests.sh` runs the unit and package tests over the host-buildable packages;
tests that need root, namespaces or the installed launcher skip unless
`TEMPEST_PRIVILEGED_TESTS=1`. `run-wasm-tests.sh` runs the shell's pure-logic
tests (`internal/browser/main`, `cmd/webui`) under Node with the Go wasm exec
wrapper and fails with a clear message when Node is missing (in CI it exits
non-zero instead of skipping). `coverage.sh` runs the host suite with a coverage
profile, compares the total with `scripts/coverage-baseline.txt` and fails when
coverage drops more than 1.0 percentage point below the baseline (override the
slack with `COVERAGE_SLACK`); raise the committed floor with
`./scripts/coverage.sh --update-baseline` when coverage increases.
`run-e2e.sh` runs the in-process journeys in `internal/e2e` against the real
server and the built test-app packages.

Before opening a pull request, run the full gate:

```sh
make check
```

`make check` builds, builds the test-app packages, runs `scripts/doc-check.sh`
(required doc pages, settings inventory, documented `tempest`/`spk`/`make`
commands and repo path references), `scripts/check-fixmes.sh`, the unit suite,
the wasm shell tests and the e2e suite. CI adds `scripts/ci-lint.sh` (gofmt, go
vet on host and wasm packages, shellcheck, the translation-catalog gate, the
FIXME gate), runs the coverage gate against the profile from the unit run and
uploads it as the `coverage` artifact; see
[Continuous integration](doc/develop/ci.md).

Run `go build -o /dev/null ./cmd/<x>/` (not `go build ./cmd/<x>/`) for a quick
type-check: `go build` names the output after the package and leaves a binary
in the repository root. Do not use `go build ./...` as a check: no single
`GOOS` compiles both the host-only packages and the wasm packages.

## Step-file workflow

The implementation plan lives in `doc/plan-steps/`. Start with
`doc/plan-steps/00-index.md`: it names the next unimplemented step whose
`Depends on` are merged, the branch and commit conventions, and the ground
rules (no SQL outside `internal/server/database/`, capnp fields are appended
with new ordinals only, and so on).

1. Read the index and the step file. Check `Depends on` before starting; the
   step's **Context**, **Requirements**, **Tests** and **Definition of done**
   are the specification.
2. Branch per step from `main`:

```sh
git switch -c step/M7-04-developer-docs
```

3. Implement the requirements in the step's order, prove the new tests fail
   before the fix (or for a new behavior, mutate the behavior to a no-op and
   confirm the named test fails), then satisfy the Definition of done.
4. Commit as `Mx-yy: <one-line summary>`, merge the finished step into `main`
   (`git switch main && git merge --ff-only step/<name>`), and delete the
   branch. Finished work belongs on `main`; do not leave a completed step on a
   feature branch.
5. Update the plan docs: flip the row in the index's Progress table, add the
   step's `Status:` line and **Implementation notes** (post-step line numbers,
   tests added, deviations with the step that will close them), and fix any
   "next step" or future-work claims the step invalidates. When the user asks
   for a separate documentation commit, keep `doc/plan-steps/` changes out of
   the code commit; operator docs that a requirement demands
   (`doc/configure.md` for a new setting, `doc/hardening.md`, `doc/develop/`)
   stay in the code commit.

The ground rules in the index are authoritative; this section is a summary.
When a step's Requirements and Steps disagree, the Requirements win: implement
the observable contract and record the choice in the step's Implementation
notes. When a Requirement's premise turns out to be false (an API or file that
does not exist, a consumer contract that rejects the value), do the equivalent
honest thing, record it as a numbered deviation, and correct the stale prose in
the step file.

## Legacy import parity

Tempest must be able to import every schema Sandstorm ships. End users migrate
once, at feature parity, so the importer
(`internal/server/database/legacy/import.go`) is a supported product surface,
not a development convenience.

Any change to the database schema or to the meaning of an existing column must,
in the same commit:

1. update `internal/server/database/legacy/import.go` so imported data lands in
   the new shape (or explicitly document why no import mapping exists);
2. extend `internal/server/database/legacy/import_test.go` with a case covering
   the new column or table;
3. add or update a row in the parity table in
   `doc/plan-steps/M7-05a-import-fixtures-and-mappings.md` describing what the
   importer now covers.

Schema changes are versioned migrations appended to
`internal/server/database/migrations.go`; never renumber or reuse an ordinal or
migration version. The full matrix is proved by `M7-05b`, the v1.0.0 import
gate. Operator-facing consequences of an accepted import gap belong in
`doc/migrate-from-sandstorm.md` as well.

## Releasing

Release tags are cut by the maintainer from a commit on `main`; creating a tag
is a maintainer action, not part of a feature or step commit.

Prerequisites before tagging a release:

- `make check` passes on the release commit (the unit, wasm, e2e and doc gates).
- The privileged suite and the nightly/real-apps gate are green on the commit:
  `./scripts/run-privileged-tests.sh` with `TEMPEST_PRIVILEGED_TESTS=1` on an
  installed layout, and the nightly workflow's real-app run.
- For v1.0.0 specifically, the Sandstorm import parity gate in
  `doc/plan-steps/M7-05b-import-gate-and-dry-run.md` is signed off.

Version and tag convention:

- Semantic versioning: `0.y.z` while the project is pre-1.0 (the project
  targets v1.0.0 at feature parity with Sandstorm); after v1.0.0, `X.Y.Z` with
  breaking changes only in a major bump.
- Create an annotated tag named `vX.Y.Z` on a commit on `main` (`git tag -a
  vX.Y.Z -m "vX.Y.Z"`), push it (`git push origin vX.Y.Z`), and verify that the
  built binary reports the expected version with `tempest version` and that the
  GitHub release points at that tag.

Release notes:

- There is no `CHANGELOG` file yet. Write the first release notes in the GitHub
  release, summarizing the commits since the previous tag (`git log --oneline
  <prev-tag>..HEAD`) and calling out operator-visible changes: new or changed
  settings from `doc/configure.md`, upgrade steps from `doc/upgrade.md`, and
  any documented migration or import consequences from
  `doc/migrate-from-sandstorm.md`.
- Do not invent history for releases that predate the first tag.

After the release:

- Keep `main` as the development branch; released work lands there first and
  tags point into it.
- Update the relevant rows in `doc/plan-steps/` to record what shipped.

## Security

Report security issues privately as described in [SECURITY.md](SECURITY.md);
do not open a public issue for a vulnerability.

## Licensing

Tempest is distributed under the license in `license.txt`. By contributing you
agree your changes are licensed under the same terms.
