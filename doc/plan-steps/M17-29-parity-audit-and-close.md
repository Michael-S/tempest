# M17-29 - Parity audit, documentation sync, and milestone closure

Milestone: M17 - Sandstorm parity completion
Plan item: M17.29
Depends on: M17-01 through M17-28
Blocks: nothing
Size: 1 day
Status: planned

## Context

M17 completes the remaining gaps listed in `~/Documents/projects/tempest_plan.md`
for Sandstorm `dev` at `560c2ab4568e9a6db5ddcb735143d2085c5f40a7`. The plan
index, roadmap, API compatibility page, import parity table, and operator docs
must match the landed features; stale gap wording sends future sessions to
wrong work. Line numbers are as of Tempest commit `9e1fb85`.

## Goal

The repository's status and compatibility docs accurately reflect the
completed M17 features, the implementation steps are marked done, and a
repeatable parity comparison is recorded with both commit hashes.

## Requirements

R1. Update `00-index.md` Progress rows for M17-01..M17-28 to `implemented`
   as their step commits land (or in this closing doc pass with exact commit
   references), update the M17 milestone status/notes, and remove stale "not
   implemented"/"deferred" statements in `doc/develop/api-compat.md` and
   `doc/roadmap.md` only where the code now satisfies them. Do not mark a
   feature done if a step is merely planned; report remaining items explicitly.
R2. Re-run the feature comparison mentally/with the reference tree at the
   recorded Sandstorm commit and update `~/Documents/projects/tempest_plan.md`
   with the post-M17 Tempest commit hash and any still-missing items. Keep the
   `doc/plan-steps/M7-05a` import parity table synchronized for every schema
   change introduced by M17 steps.
R3. Ensure all operator docs mention new settings (with secret/redaction status
   and restart requirements), and `./scripts/doc-check.sh` validates commands.
R4. Run the full verification gates: `make build`, `./scripts/run-tests.sh`,
   `./scripts/run-js-tests.sh` if shell tests exist, `go generate
   ./internal/browser/intl/...`/intl check, `./scripts/doc-check.sh`, and the
   plan validator. Record any environment-gated tests not run.
R5. No production feature work in this step; fix only documentation/stale test
   fixtures and report any parity item that failed or was deferred.

## Design

Treat this as a release closeout: read each step's Implementation notes and
diff/claims, verify every documented setting exists in `capnp/settings.capnp`
and `doc/configure.md`, and update status only from the tree. Do not rewrite
history or mark unimplemented work complete to make the table look green.

## Steps

1. Reconcile index/roadmap/api-compat/import parity docs.
2. Re-run comparison and update `tempest_plan.md` with hashes.
3. Run all gates and record results/deferred items.
4. Commit the doc sync in the plan-doc commit.

## Tests

- Documentation consistency: `./scripts/doc-check.sh`, plan validator.
- Existing full Go/JS suites pass; no new tests required beyond the M17 tests.
- A short audit table in the implementation notes lists each M17 step status
  and any known residual gap.

## Legacy import parity

Confirm every M17 schema change has a row/case in
`M7-05a-import-fixtures-and-mappings.md` and `import_test.go`; run the import
gate tests. No new schema change in this step.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`./scripts/doc-check.sh`; `python3 /home/mswierczek/.hermes/skills/software-development/plan-step-execution/scripts/validate_plan_steps.py doc/plan-steps --strict`.
Report any skipped/privileged checks and remaining gaps honestly.

## Pitfalls

- Do not claim a step is complete based on a merged code commit if its tests
  or docs are missing; check the tree and tests.
- Do not update `tempest_plan.md` with a new hash until the work is actually
  committed and verified.
- Keep the comparison reference commit text; future comparisons depend on it.
