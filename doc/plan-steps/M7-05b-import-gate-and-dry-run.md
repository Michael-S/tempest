# M7-05b - Import dry-run, verification, and release gate

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.5 (part b of two; part a is `M7-05a`)
Depends on: M7-05a, M5-03, M5-08
Blocks: v1.0.0 release
Size: 3-5 days
Status: implemented (2026-12-16); see Implementation notes.

## Context

`M7-05a` makes the fixture import correctly and proves the matrix. It also
already makes `legacy.Import` return `(Summary, error)` (counts and warnings,
no secrets) and refuse a target database that holds rows
(`database.ErrDatabaseNotEmpty`), and ships the deterministic fixture under
`internal/server/database/legacy/testdata/`. This part adds the verification
pass, dry-run, CLI surface and documentation gate; do not re-implement those.
The importer
still needs an operator-facing dry-run, a verification summary, migrations
before import, and a documentation gate that matches the parity table.

## Goal

`tempest import --snapshot-dir ... --dry-run` prints what would be imported
without writing; a real import runs migrations first, prints a summary, and the
operator docs match the parity table row for row. This is the v1.0.0 release
gate.

## Requirements

R1. Verification pass at the end of import: compare counts against the snapshot
   and print a summary (users, credentials by type, packages, grains, grants,
   invites). Any skipped item prints a warning naming it.
R2. `tempest import --snapshot-dir ... --dry-run` prints the summary without
   writing.
R3. The import tool must run migrations (`M5-03`) and then import, so the
   resulting DB is at the current version. Since `M5-03`, `database.InitDB`
   (which `legacy.Import` already calls) applies them, so this is automatic;
   `TestImportMigratesToLatest` asserts it.
R4. Release gate: `doc/migrate-from-sandstorm.md` (`M5-08`) must match the
   parity table in `M7-05a` exactly. A row marked "accepted gap" must have a
   user-facing consequence sentence.
R5. Exit codes: 0 on success, non-zero with a one-line reason on refusal
   (non-empty DB, unreadable snapshot, migration failure, verification
   mismatch). A dry-run never writes.
R6. The summary must not contain credentials or invite tokens - counts only.

## Design

```text
$ tempest import --snapshot-dir /backup --dry-run
users: 2 (1 admin, 1 user)
credentials: 2 (dev 1, email 1)
packages: 2
grains: 3 (grants: 2)
invites: 1
warnings: 0
dry-run: no changes written
```

Verification compares the expected counts computed from the snapshot with the
rows actually inserted; a mismatch is an error, not a warning, because it means
the importer dropped something silently.

## Steps

1. `internal/server/database/legacy`: `Summary` and skip warnings already
   exist from `M7-05a`; add `Verify` (expected counts from the snapshot).
2. CLI: `--dry-run`, `--snapshot-dir`, migrations-first, exit codes.
3. Docs: update `doc/migrate-from-sandstorm.md` to match the table.
4. Tests.
5. `make build`.

## Tests

- `TestDryRunWritesNothing`.
- `TestImportMigratesToLatest` (implemented by `M5-03`; a v0 DB is migrated
  before rows are added).
- `TestSummaryCounts` (fixture counts).
- `TestVerificationMismatchFailsImport`.
- `TestImportExitCodes`.
- `TestSummaryRedactsSecrets`.

## Definition of done

- `./scripts/run-tests.sh ./internal/server/database/legacy/` passes.
- Dry-run on the fixture prints the expected summary and leaves the DB
  untouched.
- A real import into a fresh directory migrates, imports, verifies, and exits 0.
- `doc/migrate-from-sandstorm.md` matches the table row for row, including the
  consequence sentence for every accepted gap.
- Release sign-off recorded in the step file or the release checklist.

## Pitfalls

- Do not compute the summary by re-reading the DB only; compare against the
  snapshot, or a silent drop looks like a successful import.
- Migrations and import must share one connection/transaction policy; a
  migration failure must not leave a half-imported DB.
- A dry-run that opens the SQLite file must not create it; use a read-only
  validation path or an in-memory copy.
- The parity table is the source of truth; if an implementation deviates,
  change the table and the doc together.

## Implementation notes

- **Status/summary.** Implemented (2026-12-16); this was the last step in plan
  order and closes the plan (`M6-04` remains conditional and unscheduled,
  `M6-07` is an out-of-scope marker).
- **Verification pass (R1).** `legacy.Import(sqlitePath, snapshotDir,
  Options)` (the `Options` parameter `M7-05a` deferred) runs a verification
  pass inside the import transaction before committing. `expectedCounts`
  (`internal/server/database/legacy/verify.go`) re-reads the snapshot and
  computes what a faithful import must produce, using the same
  `decodeGrainDoc`/`decodeAPITokenDoc` decoders the importer now calls
  (extracted from `importGrains`/`importApiTokens` so the two passes cannot
  read a document differently); it applies the importer's skip rules
  (unsupported credential services, unresolvable permissions, revoked/expired/
  saved tokens, share links, missing accounts or grains) so skipped items are
  excluded from the expectation. `database.Tx.ImportCounts`
  (`internal/server/database/importtarget.go`) reads back the rows actually
  inserted per table (accounts by role, credentials by type, packages, grains,
  grants, invites, apiTokens, orgs, publishedSites) on the same transaction.
  `verifyCounts` compares every count, collects all mismatches, and returns an
  error wrapping the new `ErrVerificationMismatch` (`import verification
  failed: grains: expected 4, imported 3; ...`). A failed import returns a zero
  `Summary` and the deferred rollback leaves no imported rows.
- **Dry run (R2, R5).** `Options{DryRun}` runs the whole import and
  verification against an in-memory SQLite database (`database.OpenSQL(
  ":memory:")` with `SetMaxOpenConns(1)` because each pooled `:memory:`
  connection is its own database) and never opens the `--sqlite-path` file.
  `TestDryRunWritesNothing` asserts the target is not created and that an
  existing populated database stays byte-for-byte identical; `InitDB` still
  applies the migrations to the in-memory copy, so the dry run exercises the
  same migration code. R3 is unchanged: `Import` calls `database.InitDB`,
  which applies pending migrations before any row is written;
  `TestImportMigratesToLatest` asserts the resulting schema version.
- **Summary (R1, R6).** `Summary.Format(dryRun)` prints counts only:
  `users: N (A admin, U users[, V visitors])`, `credentials: N (by sorted
  type)`, `packages`, `grains (grants)`, `invites`, `apiTokens`, `orgs`,
  `publishedSites`, `warnings: N` followed by one line per warning, and
  `dry-run: no changes written` when dry-running. Every skip now produces a
  warning naming what was skipped: unsupported credential service, skipped
  legacy `users` share (no account / owner is grantee / account not imported),
  and each skipped `apiTokens` entry (revoked/expired/saved capability/share
  link/unknown grain or account/unresolvable permissions). Warnings carry
  service names and grain/account ids but never credential identifiers,
  invite tokens or API-token secrets (`TestSummaryRedactsSecrets`).
- **CLI (R2, R3, R5).** New `cmd/tempest/import.go` implements `tempest import
  [--snapshot-dir DIR] [--sqlite-path PATH] [--dry-run]` (default snapshot
  dir `./mongo-snapshot`, default db `database.DBPath()`), dispatched from
  `cmd/tempest/main.go` (`cliDeps.importSnapshot`, `usageText`). Exit codes:
  0 on success, 1 with one line `tempest: import: <reason>` (newlines folded)
  on non-empty DB, unreadable snapshot, migration failure or verification
  mismatch, 2 on usage errors. `cmd/sandstorm-import-tool import` keeps
  working with the new `--dry-run` flag, the same `Format` output and a
  one-line error plus exit 1 instead of `Chkfatal`.
- **Doc gate (R4).** `doc/migrate-from-sandstorm.md` now uses `tempest import`
  in the operator instructions, documents `--dry-run`, the summary format and
  exit codes, and replaces the separate "What maps" / "Known gaps" sections
  with one table whose "Sandstorm data" labels match the `M7-05a` parity table
  exactly, row for row and in the same order, with a user-facing consequence
  sentence for every row that is not fully imported. `TestMigrateDocMatchesParityTable`
  (`internal/server/database/legacy/doc_parity_test.go`) parses both tables
  and fails on a missing/extra/reordered row or a missing/empty consequence
  sentence.
- **Tests.** `TestDryRunWritesNothing`, `TestSummaryCounts`,
  `TestVerificationMismatchFailsImport`, `TestSummaryRedactsSecrets`,
  `TestVerificationComparesEveryCount`, `TestMigrateDocMatchesParityTable` in
  `internal/server/database/legacy/`, and `TestImportExitCodes` in
  `cmd/tempest/`; `TestImportMigratesToLatest` already existed from `M5-03`.
  RED proven by seven compiling mutations (each restored in the same run):
  forcing the dry-run branch off (`TestDryRunWritesNothing` failed), disabling
  the verification call (`TestVerificationMismatchFailsImport`),
  putting the raw credential document into a warning
  (`TestSummaryRedactsSecrets`), dropping the CLI's dry-run option and its
  failure exit code (`TestImportExitCodes`), replacing a doc consequence
  sentence with `—` (`TestMigrateDocMatchesParityTable`), and dropping the
  expected grain count (`TestSummaryCounts`).
- **Deviations.** (1) A dry run ignores the target database entirely instead
  of opening it read-only: it runs against an in-memory copy (the Pitfalls
  sanction an in-memory copy), so it reports what an import would do even if
  the target exists and is non-empty; a real import still refuses such a
  target. (2) Dead or non-applicable `apiTokens` entries (revoked, expired,
  suspended, trashed, saved capabilities, share links) now warn as well,
  because R1 says any skipped item warns; there is no warning cap, so a real
  snapshot with many share links prints many warning lines. (3) The
  expectation pass mirrors importer resolution rules rather than counting raw
  snapshot documents, because skipped items must be excluded; the shared
  decoders keep the two sides aligned. (4) `Options.DryRun` is the only
  option added: verification is not optional (no `Verify` flag). No database
  schema change, so `import.go`'s mappings and the `M7-05a` parity table are
  unchanged and next free migration version is still **20**.
- **Verification / release sign-off.** `./scripts/run-tests.sh -count=1`,
  `./scripts/run-tests.sh ./internal/server/database/legacy/`,
  `make build`, `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and
  `scripts/ci-lint.sh` pass (shellcheck skipped: not installed on this host;
  the full suite's pre-existing intermittent `TestConnectProxiesBytes`
  TempDir flake did not recur on the final runs). Fixture dry-run prints the
  expected summary (`users: 3 (1 admin, 2 users)`, `credentials: 5 (dev 1,
  email 2, github 1, google 1)`, `packages: 2`, `grains: 3 (grants: 2)`,
  `invites: 1`, `apiTokens: 1`, `orgs: 0`, `publishedSites: 1`, `warnings: 0`,
  `dry-run: no changes written`) and writes nothing; a real import into a
  fresh directory migrates, imports, verifies and exits 0; the parity doc
  matches row for row (enforced by test). **Release sign-off (this part's
  DoD): signed off 2026-12-16 — the import gate is met; tagging v1.0.0 is the
  remaining release action.**
