# M17-29 - Parity audit, documentation sync, and milestone closure

Milestone: M17 - Sandstorm parity completion
Plan item: M17.29
Depends on: M17-01 through M17-28
Blocks: nothing
Size: 1 day
Status: implemented (2026-12-30); see Implementation notes.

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

## Implementation notes

- **Audit result.** Every M17 step `M17-01` through `M17-28` is implemented in
  the tree and recorded in `00-index.md`; status claims were checked against
  step headers, implementation notes and the presence of the code/tests each
  step names. This closing step changed documentation only (no production
  code or schema change).

| Step | Feature | Tree status | Known residual gap or deviation |
|---|---|---|---|
| `M17-01` | Generic OIDC provider | implemented | None recorded. |
| `M17-02` | LDAP login + group-role map | implemented | No group-role import source (Sandstorm has none); mappings configured on `/admin/ldap`. |
| `M17-03` | SAML 2.0 login | implemented | SP signing key lives in `localstatedir`; assertions must be signed. |
| `M17-04` | Inbound mailbox addresses | implemented | No Sandstorm import mapping (table starts empty). |
| `M17-05` | Inbound SMTP delivery + fetch routes | implemented | TLS/limits are config-gated; privileged/live SMTP checks are env-gated. |
| `M17-06` | Mailbox shell + `/admin/mail` | implemented | None recorded. |
| `M17-07` | Sandstorm grain backup format | implemented | Restoring a backup does not restore sharing (documented). |
| `M17-08` | Grain transfer protocol | implemented | No imported transfer records; existing sandstorm tokens stop working. |
| `M17-09` | Transfer shell UI + policy | implemented | None recorded. |
| `M17-10` | Grain standby lifecycle | implemented | Per-grain overrides not imported (NULL uses server defaults). |
| `M17-11` | Standby status/settings UI | implemented | None recorded. |
| `M17-12` | Powerbox provider parity | implemented | Identity/email/web-publishing sources deliberately omitted; provider sessions and provider-side `ApiSession` live-only; bridge config read from on-disk `sandstorm-http-bridge-config`. |
| `M17-13` | Cross-grain offers + attenuation | implemented | Tempest-only extension (no Sandstorm equivalent); attachments not importable. |
| `M17-14` | `SandstormApi.shareCap` membrane | implemented | In-memory live-only membrane; creates no persisted row. |
| `M17-15` | Identity capability handoff | implemented | No contact picker/powerbox Identity source. |
| `M17-16` | Open-connection capability revocation | implemented | In-flight calls may complete and the peer capability stays until connection close. |
| `M17-17` | Multi-view keyring rows | implemented | Only each imported grain's owner root view exists after migration. |
| `M17-18` | Multi-view shell/sharing UI | implemented | Sharing remains grain-level; the share dialog labels that scope. |
| `M17-19` | ApiSession + legacy WebKey compatibility | implemented | Legacy `Basic`/`/.sandstorm-token/` delivery is default-off (`API_TOKEN_LEGACY_AUTH`); saved `ApiSession` capabilities are live-only; legacy share-link WebKeys and query-string tokens unsupported. |
| `M17-20` | UDP IpNetwork port | implemented | None recorded. |
| `M17-21` | Guest account conversion | implemented | Explicit confirmation required; dry-run conflict reporting. |
| `M17-22` | `spk` CLI core | implemented | Tempest still cannot sign apps for the legacy Sandstorm market. |
| `M17-23` | `spk` dev/publish/query | implemented | Same signing limitation; publish is dry-run by default. |
| `M17-24` | Admin system-log download | implemented | Single-use hashed tokens. |
| `M17-25` | Organization admin role | implemented | Imported orgs stay server-admin-only (no source rows). |
| `M17-26` | Installer bundle/uninstall/channels | implemented | Systemd-only install/upgrade path remains. |
| `M17-27` | Alternative init service support | implemented | `tempest update`/bundle `--upgrade` remain systemd-only (documented). |
| `M17-28` | ARM64 sandbox support | implemented | No privileged ARM64 run on this x86_64 host (cross-compile/filter tests run; gate reports the skip). |

- **Docs synced.** `doc/roadmap.md` now marks M17 implemented and leaves only
  M18 planned; `doc/develop/api-compat.md` updates the measurement commit,
  records inbound email and guest conversion as implemented, and adds the
  inbound-email platform bullet; `~/Documents/projects/tempest_plan.md`
  records the post-M17 Tempest commit against the same Sandstorm `dev`
  baseline (`560c2ab4`). The `M7-05a` import parity table already contains a
  row for every M17 schema change (migrations 20–26: LDAP map, mailboxes,
  transfers, standby columns, `sturdyRefs.attenuatedPermissions`, keyring view
  columns, `orgAdmins`); no new migration was added by this step, so the next
  free migration version remains **27**.
- **Operator docs.** `./scripts/doc-check.sh` validates all documented
  commands, required pages and `capnp/settings.capnp` setting rows, including
  the settings added across M17; it passes.
- **Verification.** `make build`, `./scripts/run-tests.sh`, `./scripts/run-js-tests.sh`,
  `go generate ./internal/browser/intl/...`/intl check, `./scripts/doc-check.sh`,
  and the plan validator (`validate_plan_steps.py doc/plan-steps --strict`)
  were run after the edits; see the commit report for results and any
  environment-gated skips (privileged sandbox/live-SMTP tests remain
  env-gated, and the ARM64 kernel run cannot execute on this x86_64 host).
