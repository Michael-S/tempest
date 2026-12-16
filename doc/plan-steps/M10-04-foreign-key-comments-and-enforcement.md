# M10-04 - Reconcile stale foreign-key comments with the enforced DSN

Milestone: M10 - Best-practices review
Plan item: M10.4 (review finding 4)
Depends on: nothing (coordinate with M10-03, which edits `database.go`)
Blocks: nothing
Size: 2-3 hours
Status: implemented

## Context

`internal/server/database/database.go:57-82` enables foreign keys on every
connection (the same block now also enables WAL for file paths, `M10-03`):

```go
//   - _foreign_keys=on: SQLite does not enforce foreign keys by default, and
//     several schema constraints (grains.packageId, sessions.accountId,
//     keyringEntries.sha256) are only real with enforcement on.
...
	dsn := path + sep + "_foreign_keys=on&_busy_timeout=5000"
	if !isMemorySQLitePath(path) {
		dsn += "&_journal_mode=WAL&_synchronous=NORMAL"
	}
```

The schema has real references in `internal/server/database/migrations.go`
(e.g. `grains.packageId REFERENCES packages(id)`,
`keyringEntries.sha256 REFERENCES sturdyRefs(sha256)`, `grants` FKs) and
`migrations_test.go:220-231` (`TestForeignKeysEnforced`) proves enforcement and
`ON DELETE CASCADE`. `go test ./internal/server/database/...` passes on the
current tree (`a39ffae`).

Several comments claim the opposite:

- `internal/server/database/queries.go:388-390` — "The check is explicit rather
  than left to the foreign key: database.Open does not enable PRAGMA
  foreign_keys, so a plain DELETE would succeed and orphan the grains."
- `queries.go:707-710` — "ErrNoSuchPackage ... the schema's foreign keys are
  not enforced (database.Open does not enable PRAGMA foreign_keys), so a typo
  would otherwise silently make the grain unusable."
- `queries.go:887-891` — "The deletes are explicit and ordered rather than left
  to the schema's ON DELETE CASCADE, because database.Open does not enable
  PRAGMA foreign_keys (so no cascade ever fires), and because even with it on,
  keyringEntries.sha256 has no ON DELETE clause and would block deleting a
  sturdyRef that an entry still references."
- `internal/server/database/admin.go:304-306` — "Foreign keys are not enforced
  in SQLite (no PRAGMA foreign_keys), so the ordering here is the only guard."
- `internal/server/database/purge_test.go:20-25` — a test comment says deleting
  sturdyRefs before keyring entries "would fail if foreign keys were enforced"
  (they are enforced now).

This drift is dangerous: a future reader may rely on "FKs are off" and write a
delete/insert that actually fails, or delete the explicit ordering because
they think cascades fire.

## Goal

All database comments describe the real behavior (foreign keys enforced, plus
where explicit ordering is still required and why), and a test asserts the
actual state so the comments cannot drift again.

## Requirements

R1. Rewrite the four code comments (queries.go x3, admin.go x1) to state the
   truth:
   - `DeletePackage` (queries.go:384 onward): the explicit grain-reference
     check is still required because `DeletePackage` must return a friendly
     `ErrPackageInUse` instead of a raw `FOREIGN KEY constraint failed`; it is
     not because FKs are off.
   - `SetGrainPackage` / `ErrNoSuchPackage` (queries.go:702-710): the explicit
     package row check is required because a missing package would otherwise
     return an opaque FK error rather than the documented
     `ErrNoSuchPackage` (and because the query's transaction should fail
     cleanly). Keep the helper behavior; correct the rationale.
   - `PermanentlyDeleteGrain` (queries.go:883-900): ordering is still
     required because `keyringEntries.sha256` has no `ON DELETE` clause and
     would block deleting a `sturdyRef` an entry references (so keyring entries
     must go first); other tables may cascade, but explicit deletes keep the
     operation deterministic and schema-version independent. Verify against
     the actual migration DDL before writing the exact table list.
   - `admin.go:303-308` (`DeleteAccount` or whatever function encloses the
     comment): say FKs are enforced, and the ordering is needed because
     `accounts(id)` is referenced by many tables with no cascade (verify each
     against `migrations.go`; at least `grains.ownerId`/`sessions.accountId`
     etc.).
   - `purge_test.go:20-25`: update the comment to say the test is a guard for
     the required delete order *now that FKs are enforced* (deleting
     `sturdyRefs` first would fail with a FK error).

R2. Search the whole tree for other stale phrasing:
   `grep -rn "PRAGMA foreign_keys\|not enforced\|no cascade\|foreign key" internal/server/database`.
   Update any remaining comment that says enforcement is off. Do not change
   comments that describe a real "no ON DELETE clause" condition.

R3. Add/keep a test that locks the invariant:
   - `TestForeignKeysEnforced` already asserts enforcement for `grains`;
     extend it (or add `TestForeignKeyEnforcementAndCascadeState`) to assert:
     - inserting a `keyringEntries` row whose `sha256` has no `sturdyRefs` row
       fails with `FOREIGN KEY constraint failed`;
     - deleting a grain row with `ON DELETE CASCADE` children (find the exact
       table from the DDL, e.g. `grains` children) removes the cascaded rows;
     - a table with a `REFERENCES` and no `ON DELETE` (e.g. `keyringEntries` /
       `grants`) blocks deleting its parent and returns a FK error (this
       proves why the explicit ordering exists).
   Use only SQL in the test through the existing `db.sqlDB` / `tx.sqlTx`
   helpers (test files are allowed raw SQL; production SQL stays in
   `database`).

R4. No production query logic changes unless a test reveals a real bug. If
   editing a comment reveals the code's ordering is unnecessary (because the
   schema now cascades), still keep the ordering in this step (avoid behavior
   change); note it in Implementation notes. If a test shows a real failure on
   the current tree, stop and report it before changing production logic.

## Design

This step is documentation and tests only. The invariant to document at each
site is: *FKs are enforced; explicit checks/ordering exist for error quality or
because a referenced table lacks a cascade*. Do not weaken checks because "the
FK would catch it" — the error types are part of the API.

## Steps

1. Read the exact DDL for every table referenced by the four sites in
   `migrations.go` (later migrations may add columns/tables) so the comments
   are accurate.
2. Edit the four comments and the purge test comment; grep for other stale
   statements and fix them.
3. Extend the FK test(s) as in R3.
4. `gofmt`, run the database tests and the full suite.
5. Commit on `step/M10-04-fk-comments` as
   `M10-04: correct foreign-key comments and lock enforcement invariants`.

## Tests

- `TestForeignKeysEnforced` (existing; keep).
- `TestForeignKeyCascadeAndNoCascade` (new) — cascade fires where declared,
  and a `REFERENCES` without `ON DELETE` blocks a parent delete with the
  expected error.
- Existing `TestPermanentDeleteRemovesKeyringEntries`,
  `TestPermanentDeleteKeepsOtherGrains`, `TestDeletePackage*`, and all database
  tests must pass.

## Legacy import parity

No schema or column change. `import.go` and the `M7-05a` parity table are
untouched.

## Definition of done

- `grep -rn "does not enable PRAGMA foreign_keys\|foreign keys are not enforced" internal/server/database`
  returns nothing.
- `go test ./internal/server/database/... -count=1` passes with the new test.
- `make build`, `./scripts/run-tests.sh -count=1`, `scripts/check-fixmes.sh`,
  and `scripts/ci-lint.sh` pass.
- Branch `step/M10-04-fk-comments` merged to `main`; update `Status:` and the
  `M10-04` row in `00-index.md`.

## Pitfalls

- `M10-03` edits `database.go` (DSN/pool) and may conflict on the same file;
  this step does not need to edit `database.go` unless its comment is stale
  (it is correct today). Rebase/merge order is whichever runs first.
- Test files use raw SQL via `tx.sqlTx`/`db.sqlDB`; production packages must
  still obey "no SQL outside `internal/server/database/`" (the test is inside
  the database package, so it is permitted).
- Some tables were created by later migrations; check `initialSchemaStatements`
  including `ALTER TABLE` additions, not only the first `CREATE TABLE`.
- Do not change error types/messages that tests assert (`ErrPackageInUse`,
  `ErrNoSuchPackage`, `ErrNoSuchGrain`) while "fixing" comments.

## Implementation notes

Implemented on branch `step/M10-04-fk-comments`. Comments and tests only; no
production query logic changed (R4).

- `queries.go` `DeletePackage`: the comment now states FKs are enforced and the
  explicit count is kept because `grains.packageId` has no `ON DELETE` clause:
  a raw delete would fail with `FOREIGN KEY constraint failed` instead of
  returning the documented `ErrPackageInUse`.
- `queries.go` `SetGrainPackage`: the explicit target-package check is kept so
  a missing package returns `ErrNoSuchPackage` rather than SQLite's raw FK
  error.
- `queries.go` `PermanentlyDeleteGrain`: documents the verified DDL —
  `keyringEntries.sha256` -> `sturdyRefs(sha256)` and `grants.grainId` /
  `publishedSites.grainId` -> `grains(id)` have no `ON DELETE` clause and
  block a parent delete; only `sturdyRefs.grainId` declares `ON DELETE
  CASCADE`; `activity`, `ongoingNotifications`, `scheduledJobs` and
  `apiTokens` have no FK on `grainId`, so the explicit deletes keep the purge
  complete and schema-version independent.
- `admin.go` `DeleteAccount`: states FKs are enforced; the ordering and NULLs
  clear every row referencing `accounts(id)` (credentials, sessions,
  keyringEntries, grants, orgMembers, invites, activity, ongoingNotifications,
  publishedSites, settings, auditLog, with `grains.ownerId` guarded above)
  before the account delete.
- `purge_test.go`: comment now frames the test as a guard for the required
  delete order now that FKs are enforced.
- R2 grep found no other stale "not enforced" / "no cascade" / "PRAGMA
  foreign_keys" statements in `internal/server/database` (`database.go` and
  `legacy/import_test.go` already described enforcement correctly).
- Tests: `TestForeignKeysEnforced` kept, and new
  `TestForeignKeyCascadeAndNoCascade` in `migrations_test.go` asserts a
  dangling `keyringEntries.sha256` insert is refused, deleting a referenced
  `sturdyRefs` row or a `grains` row with a `grants` row fails with
  `FOREIGN KEY constraint failed`, and after the grant is removed the grain
  delete succeeds and cascades its `sturdyRefs` row. RED: flipping the DSN to
  `_foreign_keys=off` fails the new test; the file was restored byte-for-byte.
- No schema change, so `import.go` and the `M7-05a` parity table are
  untouched. `go test ./internal/server/database/... -count=1`, `make build`,
  `./scripts/run-tests.sh -count=1`, `scripts/check-fixmes.sh`,
  `scripts/ci-lint.sh` and the DoD grep pass.
