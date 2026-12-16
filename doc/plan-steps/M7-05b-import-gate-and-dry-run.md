# M7-05b - Import dry-run, verification, and release gate

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.5 (part b of two; part a is `M7-05a`)
Depends on: M7-05a, M5-03, M5-08
Blocks: v1.0.0 release
Size: 3-5 days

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
