# M10-12 - Repository hygiene: drop `tj/assert`, add SECURITY.md/CODEOWNERS, document releases

Milestone: M10 - Best-practices review
Plan item: M10.12 (review finding 12)
Depends on: nothing
Blocks: nothing
Size: 2-3 hours
Status: implemented

## Context

At commit `a39ffae`:

- `go.mod` has two assertion libraries as direct dependencies:
  `github.com/stretchr/testify v1.12.1` (used in 242 places) and
  `github.com/tj/assert v0.0.3` (used in exactly two files):
  `pkg/exp/websession/handler_test.go:15` and
  `pkg/exp/util/bytestream/bytestream_test.go:11`. `update-deps` in the
  Makefile updates testify but not `tj/assert`.
- No `SECURITY.md`, no `.github/CODEOWNERS` (check `ls -a .github`: currently
  only `actionlint.yaml` and `workflows/`).
- No git tags exist (`git tag` is empty); there is no `CHANGELOG` file. The
  project's history is disciplined (`M9-xx:` commits + docs commits) and
  `doc/plan-steps/` is the roadmap, but there is no written release/tagging
  procedure for a v1.0.0. The README/CONTRIBUTING do not describe a release.
  Tests mention a "v1.0.0 import gate" (`M7-05b` signed off) but tagging is
  still a maintainer action.
- The remote is `github.com:Michael-S/tempest` (GitHub); `.github/` exists.

## Goal

One assertion library; a security disclosure policy and code-owner map that
GitHub recognizes; a documented release/tag checklist that a maintainer can
follow; no invented release tags in this step.

## Requirements

R1. **Remove `github.com/tj/assert`:**
   - In `pkg/exp/websession/handler_test.go` and
     `pkg/exp/util/bytestream/bytestream_test.go`, replace the import with
     `github.com/stretchr/testify/assert` (and `require` if used) and update
     the calls (`assert.Equal`, `assert.NoError`, etc. are API-compatible; if a
     tj-specific helper like `assert.EqualValues`/`assert.True` differs, adapt
     to testify's equivalent). Check the files' full assertion usage before
     editing.
   - Run `go mod tidy`; confirm `github.com/tj/assert` disappears from
     `go.mod` (direct and indirect via `go mod why -m github.com/tj/assert` —
     if another indirect user pulls it in, it may remain as indirect; report
     it rather than forcing `go mod edit -droprequire` if something imports it).
   - Do not edit `update-deps` unless removing tj/assert makes its absence
     inconsistent (it did not list tj/assert, so nothing to remove); `go mod
     tidy` cleans go.sum.

R2. **Add `SECURITY.md` at the repository root** (GitHub recognizes the
   filename):
   - Supported versions: the latest release / `main` (state the current
     status honestly: Tempest is preparing v1.0.0, security fixes land on
     `main` and the latest release).
   - How to report: prefer GitHub private vulnerability reporting at
     `https://github.com/Michael-S/tempest/security/advisories/new` (enable it
     in repo settings if not already; note that as a maintainer follow-up if
     the setting is off). Do not include a personal email unless the
     maintainer provides one; GitHub advisories are the channel. If the
     maintainer wants a fallback, say "open a draft security advisory" rather
     than inventing an address.
   - What to include: affected version/commit, reproduction, impact, whether a
     grain sandbox escape or auth boundary is involved, logs without secrets.
     What **not** to include: session keys, certificates' private keys,
     `session-key`, `config.json` secrets, database dumps.
   - Scope in-scope: Tempest server, sandbox launcher, auth/session, sharing
     links, backup/restore, update verification, public sites, API tokens.
     Out of scope: apps themselves (report to app vendors/Sandstorm), the
     sandbox kernel's own bugs, self-hosted misconfiguration with documented
     accepted risks (`doc/hardening.md`).
   - Acknowledgment/response and coordinated disclosure: best-effort
     acknowledgement (e.g. within 3 business days) and a 90-day disclosure
     target, with a note that fixes and credit are coordinated; do not promise
     a bounty.
   - Mention `doc/hardening.md`'s accepted-risks list as the place known
     non-issues are documented, so reporters can check first.

R3. **Add `.github/CODEOWNERS`:**
   - Assign the maintainer (`@Michael-S`) as code owner for the whole repo or,
     at least, security-sensitive paths so review is requested:
     ```
     *                          @Michael-S
     /c/                        @Michael-S
     /internal/server/auth/     @Michael-S
     /internal/server/session/  @Michael-S
     /internal/server/database/ @Michael-S
     /.github/workflows/        @Michael-S
     /internal/make/            @Michael-S
     ```
   - Use the actual GitHub username from `git remote` (`Michael-S`); verify
     the spelling. CODEOWNERS syntax is path + owner; the `*` rule must come
     last? In CODEOWNERS the last matching pattern wins; put specific paths
     before `*` only if you want `*` as fallback (GitHub applies the last
     matching line, so list `* @Michael-S` last or use only specific paths).
     Read the CODEOWNERS precedence rule and order accordingly (last match
     wins in GitHub's CODEOWNERS implementation).
   - This file does not enforce review until branch protection is configured;
     note that in the commit message, not as code.

R4. **Document the release process** in `CONTRIBUTING.md` (add a short
   "Releasing" section; no new doc page needed so mkdocs/doc-check lists stay
   unchanged) covering:
   - prerequisites: `make check`, the privileged suite + nightly/real-apps gate,
     `M7-05b` import gate signed off; v1.0.0 specifically requires the parity
     gate recorded in `doc/plan-steps/M7-05b-import-gate-and-dry-run.md`.
   - version/tag convention: annotated tag `vX.Y.Z` on a commit on `main`,
     push tag, verify `tempest version` / `.github` release; semver (pre-1.0
     `0.y.z` while unstable; the project targets v1.0.0 at parity).
   - release notes source: summarize commits since the previous tag
     (`git log --oneline <prev>..HEAD`), include operator-visible changes from
     `doc/configure.md`/`doc/upgrade.md`; mention no `CHANGELOG` file exists yet
     and that the first release notes live in the GitHub release (do not
     create a fake changelog of past work).
   - post-release: keep `main` the development branch; `doc/plan-steps` rows
     record work.
   - state explicitly that creating the first git tag is a maintainer action
     and is **not** part of this step (an implementer must not tag).

R5. Optionally add a `README.md` link to `SECURITY.md` and `CONTRIBUTING.md`
   (README already links Contributing; add a one-line Security line if it
   does not make `doc-check.sh` complain — doc-check only checks
   repo-relative paths in known prefixes, `SECURITY.md` is not in the prefix
   list; verify by running `scripts/doc-check.sh`).

## Design

Removing `tj/assert` is mechanical (two test files). SECURITY.md is prose and
must match the actual repository settings (GitHub advisories); do not invent a
mailbox that does not exist. CODEOWNERS must use the real GitHub handle.
Release documentation should not pretend tags exist; the maintainer will tag
after review.

## Steps

1. Replace tj/assert imports in the two test files; `gofmt`, `go mod tidy`,
   run `./scripts/run-tests.sh -count=1`.
2. Add `SECURITY.md`, `.github/CODEOWNERS`; update `README.md` if desired.
3. Add the "Releasing" section to `CONTRIBUTING.md`; check `doc-check.sh`.
4. Commit on `step/M10-12-repo-hygiene` as
   `M10-12: drop tj/assert, add security policy and release notes`.

## Tests

- `go test ./pkg/exp/websession/... ./pkg/exp/util/bytestream/... -count=1`
  passes after the assertion-library swap.
- `go mod tidy` is a no-op after the change (run twice, second run produces no
  diff); `go.mod` no longer lists `github.com/tj/assert` as direct (indirect
  only if a transitive dependency needs it — report).
- `scripts/doc-check.sh` passes (README/CONTRIBUTING changes add no broken
  command/path references).
- No Go tests for markdown; a quick sanity check that
  `SECURITY.md`/`CODEOWNERS` are at the expected paths and readable.

## Legacy import parity

No database schema or column change; importer untouched. `go mod tidy` must
not remove a module the legacy importer uses; run
`go test ./internal/server/database/legacy/...` as part of the suite.

## Definition of done

- `grep -rn 'github.com/tj/assert' .` excludes `.git`/`go.sum` history: no
  imports remain; `go.mod` updated and tidy.
- `SECURITY.md` and `.github/CODEOWNERS` exist and are valid plain text/YAML
  (CODEOWNERS syntax check if `gh`/GitHub UI is available; otherwise verify
  paths exist).
- `CONTRIBUTING.md` has a Releasing section; no git tag was created by the
  step (`git tag` still empty unless maintainer did it separately).
- `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh`, `scripts/ci-lint.sh` pass.
- Branch `step/M10-12-repo-hygiene` merged to `main`; update `Status:` and the
  `M10-12` row in `00-index.md`.

## Pitfalls

- `go mod tidy` may keep `github.com/tj/assert` as an indirect dependency if
  another dependency imports it; check `go mod why -m github.com/tj/assert`
  and do not hack `go.mod` manually if it is genuinely required.
- Testify and tj/assert have slightly different helper names (e.g.
  `assert.ObjectsAreEqual` vs testify's `assert.EqualValues`); inspect the two
  files, do not assume a blind import swap compiles.
- CODEOWNERS precedence: the last matching pattern wins; put specific paths
  after a broad `*` rule only if that is the intended behavior (GitHub uses
  the last matching line). Ensure the file is in `.github/CODEOWNERS` (not
  root `CODEOWNERS`; GitHub also accepts root, but keep it in `.github/`).
- Do not invent a security email address or a bounty policy; use GitHub
  private vulnerability reporting and state it requires the repo setting
  enabled (maintainer follow-up).
- `scripts/doc-check.sh` enumerates required doc pages; adding `SECURITY.md` is
  not in that list, but do not remove or move existing pages. If you add a
  `doc/releases.md` instead of a CONTRIBUTING section, also add it to
  `mkdocs.yml` nav and consider `doc-check.sh` required pages.
- README edits that add `tempest <subcommand>` examples are checked by
  doc-check; keep prose outside code spans or use documented commands only.
- Do not tag a release or create GitHub release notes in this step; that is a
  maintainer action.

## Implementation notes

Implemented on `step/M10-12-repo-hygiene` (commit `M10-12: drop tj/assert, add
security policy and release notes`).

- **R1:** both test files only needed the import line changed; every assertion
  used (`assert.Equal`, `Contains`, `Len`, `Nil`, `NoError`, `NotNil`, `True`)
  exists with the same signature in `github.com/stretchr/testify/assert`. No
  tj-specific helpers were in use. `go mod tidy` removed the direct
  `github.com/tj/assert v0.0.3` line from `go.mod`; `go.sum` still lists its two
  hashes because `go mod why -m github.com/tj/assert` reports
  `capnproto.org/go/capnp/v3/util/rc.test` as a (test-only) importer, so the
  module stays in the build list only through that test dependency. `go.mod`
  was not hand-edited and `update-deps` needed no change. `go mod tidy` is a
  no-op on a second run.
- **R2:** `SECURITY.md` added at the repository root with the supported-version
  statement, GitHub private vulnerability reporting
  (`https://github.com/Michael-S/tempest/security/advisories/new`, with the
  maintainer follow-up to enable private reporting in repo settings), what to
  include/redact, scope in/out, the 3-business-day acknowledgement and 90-day
  disclosure target, no bounty, and a pointer to `doc/hardening.md`'s accepted
  risks. No email address was invented.
- **R3:** `.github/CODEOWNERS` added with `* @Michael-S` **first** and the
  specific paths (`/c/`, `/internal/server/auth/`, `/internal/server/session/`,
  `/internal/server/database/`, `/.github/workflows/`, `/internal/make/`)
  after it, because GitHub uses the last matching line. The step's sketch
  listed `*` last; that ordering would have overridden every specific rule
  (same owner here, but the file now follows GitHub's precedence). All listed
  paths exist. Review is not enforced until branch protection requires code
  owner review (a repository-settings action, as the step notes).
- **R4:** `CONTRIBUTING.md` gained a **Releasing** section (prerequisites
  including `make check`, the privileged/nightly gates and the `M7-05b` v1.0.0
  parity gate; annotated `vX.Y.Z` tag on `main`; release notes from
  `git log --oneline <prev>..HEAD` in the GitHub release, no `CHANGELOG` file;
  keep `main` as development; the first tag is a maintainer action) and a short
  **Security** section pointing at `SECURITY.md`.
- **R5:** `README.md`'s Documentation list now links `SECURITY.md` and mentions
  the release checklist.
- **No deviations** from the Requirements beyond the CODEOWNERS ordering above.
- Verification: `go test ./pkg/exp/websession/... ./pkg/exp/util/bytestream/...
  -count=1`, `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  all pass. `ci-lint.sh` skipped `shellcheck` (not installed on this host; CI
  installs it). `git tag` remains empty; no tag or GitHub release was created.
  The DoD grep for `github.com/tj/assert` now matches only this step file's
  prose (and `go.sum`'s transitive test entry); no Go import remains.
