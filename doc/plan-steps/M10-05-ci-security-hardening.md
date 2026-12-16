# M10-05 - CI security hardening: gate the privileged runner, pin actions, add Dependabot

Milestone: M10 - Best-practices review
Plan item: M10.5 (review finding 5)
Depends on: nothing
Blocks: M10-06 (both edit workflow/lint plumbing; do M10-05 first)
Size: half a day
Status: implemented

## Context

Workflows at commit `a39ffae`:

- `.github/workflows/ci.yml` — triggers `push` to `main`, `pull_request`,
  `workflow_dispatch`. Jobs: `unit` and `lint` on `ubuntu-latest`; `privileged`
  on `[self-hosted, linux, tempest-privileged]` and it runs `sudo make install`,
  `sudo -u sandstorm`, `sudo rm -rf /usr/local/var/lib/sandstorm`, cgroup setup,
  etc. There is no `if:` guard on `privileged`, so it runs for pull requests.
- `.github/workflows/nightly.yml` — schedule + `workflow_dispatch`, job
  `real-apps` on the same self-hosted runner.
- Workflow-level `permissions: contents: read` is present in both.
- Actions are referenced by floating major tags: `actions/checkout@v4`,
  `actions/cache@v4`, `actions/upload-artifact@v4` across both files.
- No `.github/dependabot.yml`.
- `.github/actionlint.yaml` exists (documents the custom runner label) but
  `actionlint` is not installed or run anywhere (`scripts/ci-lint.sh` has no
  actionlint step). Wiring it is part of `M10-06`.

Risk: a pull request (from a fork or a compromised/untrusted contributor) runs
arbitrary code on the self-hosted runner with `sudo`, granting host access.
Pinned-by-tag actions can be retagged upstream (supply-chain risk).

## Goal

Untrusted pull requests never execute on the privileged self-hosted runner;
all third-party actions are pinned to full commit SHAs with version comments;
Dependabot keeps Go modules and action pins current; a checked-in script
enforces these rules so they cannot regress.

## Requirements

R1. **Gate `privileged` in `ci.yml`.** Add to the `privileged` job:

   ```yaml
   if: github.event_name == 'push' || github.event_name == 'workflow_dispatch'
   ```

   Because the `push` trigger is already limited to `branches: [main]`, this
   restricts privileged execution to post-merge/main and manual runs. Update
   the comment at the top of `ci.yml` and the table in `doc/develop/ci.md`
   (privileged now runs on push to main and manual dispatch, **not** on pull
   requests; contributors needing sandbox proof run `make check`/the
   privileged commands locally or a maintainer dispatches the workflow).
   Keep `unit` and `lint` on `pull_request`.

   If the maintainer explicitly prefers PR feedback from the privileged job,
   the alternative is a GitHub Environment with required reviewers (and no
   deployment from forks); do not implement the alternative in this step
   without maintainer confirmation. The default implemented here is the
   `if:` guard.

R2. **Pin every `uses:` to a full 40-hex commit SHA** in
   `.github/workflows/*.yml`, keeping a `# vX.Y.Z` comment for humans. Examples
   of what the lines should look like (use the actual resolved SHAs, not the
   placeholders):

   ```yaml
   - uses: actions/checkout@<40-hex-sha> # v4.x.y
   - uses: actions/cache@<40-hex-sha> # v4.x.y
   - uses: actions/upload-artifact@<40-hex-sha> # v4.x.y
   ```

   Resolve each tag with a command such as:

   ```sh
   gh api repos/actions/checkout/git/ref/tags/v4 --jq '.object.sha'
   # if object.type is "tag", resolve the tag object to the commit:
   gh api repos/actions/checkout/git/tags/<sha> --jq '.object.sha'
   ```

   or `git ls-remote --tags https://github.com/actions/checkout`. Record the
   resolved commit and the exact version in the comment. If you cannot resolve
   a SHA (no network), stop and report rather than inventing one.

R3. Add `.github/dependabot.yml`:

   ```yaml
   version: 2
   updates:
     - package-ecosystem: gomod
       directory: /
       schedule:
         interval: weekly
     - package-ecosystem: github-actions
       directory: /
       schedule:
         interval: weekly
   ```

   Optionally group minor/patch updates; keep `github-actions` updates so the
   SHA pins and comments are refreshed automatically. Dependabot respects
   pinned SHAs and updates them.

R4. Add `scripts/check-workflows.sh` (executable, `set -euo pipefail`, no
   network) that fails when:
   - any line matching `^[[:space:]]*uses:` in `.github/workflows/*.yml` does
     not match `uses: <owner>/<repo>@<40 hex chars>` (allow an optional
     `# comment` after the SHA); local `./` actions are not used today, so
     reject unless they are repo-relative and exist;
   - `.github/dependabot.yml` is missing or lacks a `gomod` and
     `github-actions` entry;
   - the `privileged` job in `ci.yml` has no `if:` guard restricting
     `pull_request` (assert the exact `if: github.event_name == 'push' || github.event_name == 'workflow_dispatch'`
     line exists inside the job; keep the check simple and update it with the
     workflow).
   Print `check-workflows: OK (...)` on success, errors to stderr, exit 1 on
   failure. Call it from `scripts/ci-lint.sh` (M10-06 will also touch that
   file; coordinate if both land in parallel). Allow running with an optional
   root argument like `scripts/check-fixmes.sh` so its own behavior is
   testable.

R5. Update `doc/develop/ci.md`: table/trigger description for `privileged`,
   the security rationale (untrusted PR code must not run on the self-hosted
   runner), action pinning policy, Dependabot, and the new check script.
   `scripts/doc-check.sh` must still pass (no new `tempest` commands).

## Design

The privileged job is the whole risk. The `if:` guard is the smallest robust
change: the job is skipped (not failed) on PRs, so required checks must not
require the `privileged` job's name on pull requests; document that branch
protection should require `unit` and `lint` only. Pinning actions by SHA is the
standard supply-chain hardening; add a workflow check so a future PR cannot
reintroduce a tag reference. Dependabot handles updates.

`scripts/check-workflows.sh` can use `awk`/`grep` (matching the shell style of
the existing scripts); if it grows complex, a small Python parser is
acceptable but `python3` is already assumed by
`scripts/collect-ci-artifacts.sh`. Keep it dependency-free beyond coreutils.

## Steps

1. Edit `.github/workflows/ci.yml`: add the `if:` on `privileged`, update the
   top comment.
2. Resolve SHAs and replace every `uses:` tag in `ci.yml` and `nightly.yml`.
3. Add `.github/dependabot.yml`.
4. Add `scripts/check-workflows.sh` and call it from `scripts/ci-lint.sh`.
5. Update `doc/develop/ci.md`.
6. Commit on `step/M10-05-ci-security` as
   `M10-05: gate privileged CI job, pin actions, add Dependabot`.

## Tests

- `scripts/check-workflows.sh` passes on the edited tree.
- Negative test manually (or in a temporary copy): change one `uses:` back to
  `@v4` and confirm the script fails; remove the `if:` guard and confirm it
  fails.
- Validate YAML syntax (Python `yaml.safe_load` if PyYAML is available, or
  `actionlint` once M10-06 installs it). Do not rely solely on grep if a YAML
  parser is available.
- No Go tests are expected; `scripts/doc-check.sh` must still pass.

## Legacy import parity

No database schema or column change; no importer impact.

## Definition of done

- `scripts/check-workflows.sh` passes; both workflow files parse as YAML.
- `gh workflow view`/`actionlint` (if available) shows no syntax errors; the
  `privileged` job is absent from the workflow's PR run checks by construction
  of the `if:`; document the expected required checks.
- `scripts/doc-check.sh` and `scripts/ci-lint.sh` pass.
- Branch `step/M10-05-ci-security` merged to `main`; update `Status:` and the
  `M10-05` row in `00-index.md`.

## Pitfalls

- Do not use `pull_request_target` or check out PR code into a privileged
  context; the guard must skip the job on `pull_request`, not just change
  permissions.
- Branch protection must not require the `privileged` check name when the job
  is skipped on PRs; either remove it from required checks or document a
  maintainer-run process.
- Resolve annotated tag objects to commits; a tag object SHA is not a commit
  SHA for pinning (GitHub accepts either for `uses:` but commit SHAs are the
  correct pin, and Dependabot expects them).
- Do not pin `actions` to versions not yet released/verified with the Go
  version; pick the current major compatible with the workflows' Node runtime.
- `scripts/check-workflows.sh` must not depend on `actionlint` being installed
  (it is part of M10-06); keep it a plain shell check.
- `nightly.yml` also runs on the self-hosted runner but only on schedule and
  manual dispatch; do not add a `pull_request` trigger.

## Implementation notes

Implemented on `step/M10-05-ci-security` (merged to `main`).

- `.github/workflows/ci.yml`: the `privileged` job gained
  `if: github.event_name == 'push' || github.event_name == 'workflow_dispatch'`;
  the top comment now explains the PR gate and the SHA-pin policy.
  `.github/workflows/nightly.yml` comment notes there is deliberately no
  `pull_request` trigger and that actions are SHA-pinned.
- All 12 `uses:` lines across the two workflows are pinned with resolved
  commits (verified with `git ls-remote --tags`; the tags are lightweight, no
  dereference needed):
  - `actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0`
  - `actions/cache@0057852bfaa89a56745cba8c7296529d2fc39830 # v4.3.0`
  - `actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02 # v4.6.2`
  The floating `v4` tags pointed at the same commits at resolution time.
- `.github/dependabot.yml` (new): weekly `gomod` and `github-actions` updates.
- `scripts/check-workflows.sh` (new, executable, `set -euo pipefail`, no
  network, optional `ROOT` argument like `scripts/check-fixmes.sh`) fails when
  a `uses:` line is not a 40-hex SHA pin (or an existing repo-relative `./`
  action), when Dependabot is missing or lacks `gomod`/`github-actions`, or
  when the `privileged` job in `ci.yml` lacks the exact guard line. Called from
  `scripts/ci-lint.sh` as step 6.
- `doc/develop/ci.md`: the trigger table separates `privileged` from
  `unit`/`lint`, documents the security rationale and that branch protection
  must require only `unit` and `lint` on PRs, adds `scripts/check-workflows.sh`
  to the lint list, and has a new "Supply-chain hardening" section covering the
  pinning policy, SHA resolution, Dependabot and the check script.
- Deviation 1 (R4 regex): the requirement's pattern
  `^[[:space:]]*uses:` misses the YAML list-item form `- uses:` that every
  step in these workflows actually uses, so it would silently skip 8 of 12
  lines. The script matches `^[[:space:]]*(-[[:space:]]+)?uses:` and strips
  the optional dash before validating, so all action lines are enforced.
- Tests: negative cases run on temp copies of the tree — unpinning `checkout`
  in `ci.yml` fails (3 errors), unpinning `cache` in `nightly.yml` fails,
  deleting the `if:` guard fails, deleting the `github-actions` Dependabot
  entry fails; the edited tree prints
  `check-workflows: OK (12 uses: line(s) pinned, 2 workflow(s), dependabot
  configured, privileged job gated)`. Both workflows and `dependabot.yml`
  parse with Python `yaml.safe_load` (`gh` and `actionlint` are not installed
  on this host; M10-06 wires `actionlint`). `./scripts/doc-check.sh` and
  `./scripts/ci-lint.sh` pass (shellcheck is not installed locally, so that
  step skipped as it does by design). No Go tests or schema changes.
