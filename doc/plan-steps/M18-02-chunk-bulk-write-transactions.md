# M18-02 - Bounded bulk write transactions

Milestone: M18 - Database concurrency and observability
Plan item: M18.2
Depends on: M18-01
Blocks: M18-04, M18-05
Size: 2-3 days
Status: planned

## Context

Two maintenance paths write an unbounded amount of data in a single SQLite
write transaction:

- The periodic disk-quota pass `measureGrainDisksAt`
  (`internal/server/main/diskquota.go:133-205`, run from `diskQuotaLoop` at
  `diskquota.go:229-243`) lists every grain, measures every sandbox off the
  request path, then opens one transaction and calls
  `SetGrainDiskUsage` (`internal/server/database/diskquota.go:77-90`) once per
  grain before committing. It also calls `allocateGrainProjectID`
  (`diskquota.go:209-224`) per grain, which opens and commits its own
  transaction from inside the loop.
- The hourly purge (`purgeLoop`, `internal/server/main/purge.go:25-46`) runs
  `purgeSessionsBefore` (`purge.go:80-99`) and `purgeActivityBefore`
  (`purge.go:105-124`), each deleting all matching rows with one unbounded
  `DELETE` (e.g. `DeleteActivityBefore`,
  `internal/server/database/queries_activity.go:220-231`).

With one writer per database (M18-01), a transaction over thousands of rows
holds the write lock for the whole pass and queues every user write behind
it. A crash mid-pass also rolls back all progress.

Some single transactions are deliberately atomic and must NOT be chunked:
the legacy import runs in one transaction and verifies row counts before
commit (`internal/server/database/legacy/import.go:129-153`), and account
merge/convert (`internal/server/database/convert.go:301+`) must commit or
roll back the whole merge as one operation. Those are interactive or
maintenance-window operations with correctness requirements, not periodic
background work.

Line numbers are as of commit `09a73b8`.

## Goal

Periodic maintenance work (disk usage measurements and retention deletes)
writes in bounded batches, each in its own short write transaction, so the
write lock is released between batches and partial progress survives a
failure. Caller-visible atomic operations (import, account merge) stay
single-transaction.

## Requirements

R1. Batch the disk-quota writes:
   - `measureGrainDisksAt` still measures off the request path and logs
     per-grain measurement errors without stopping the pass, but writes
     results in batches of at most `diskQuotaWriteBatchSize` grains (constant,
     default 100). Each batch opens its own write transaction
     (`BeginWriteTx`/`BeginWrite` from M18-01), writes all rows in the batch,
     and commits. A batch failure is logged and the pass continues with the
     next batch; the failure does not discard earlier committed batches.
   - Project-id allocation for a grain that lacks one happens inside the same
     batch transaction as its usage row (add a database method that reads the
     current max project id and updates the grain within the given `Tx`, or a
     batched variant); do not open a nested transaction per grain inside the
     loop.
   - Add an unexported test seam (e.g. `var onDiskQuotaBatch = func(batchSize
     int) {}`) called after each committed batch so tests can observe batch
     boundaries without timing.

R2. Bound retention deletes:
   - Add batched delete helpers in the database package, each returning the
     number of rows deleted in one transaction with a `LIMIT` (e.g.
     `DeleteActivityBeforeBatch(cutoff time.Time, limit int) (int, error)` and
     the sessions equivalent `DeleteSessionsRevokedBeforeBatch`), using a
     SQLite-compatible bounded delete such as
     `DELETE FROM activity WHERE rowid IN (SELECT rowid FROM activity WHERE
     createdAt < ? LIMIT ?)`. Keep the existing unbounded
     `DeleteActivityBefore`/`DeleteSessionsRevokedBefore` for callers/tests
     that want one shot, or have them loop over the batched helper.
   - `purgeActivityBefore` and `purgeSessionsBefore` loop the batched helper
     with a batch size (e.g. 1000) until it returns fewer than the limit or
     zero, opening a fresh write transaction per batch and logging the total
     deleted. If a batch fails, log the error and stop that purge pass (the
     next hourly pass resumes); do not roll back already-committed batches.
   - `purgePublishedSitesBefore` (`internal/server/main/publish.go:438`) and
     transfer cleanup (`internal/server/main/transfers.go:2143`) are audited:
     if their deletes are unbounded, bound them the same way; if they are
     already per-row/small, note that in Implementation notes.

R3. Keep interactive atomic work atomic:
   - `legacy/import.go` keeps its single transaction and verification pass.
   - `convert.go`/account merge keeps one transaction per merge.
   - Document the rule in the database package doc comment or
     `doc/develop/database.md` (added by M18-06): periodic repeatable
     maintenance writes are batched; externally visible atomic mutations stay
     one transaction.

R4. Do not change query semantics: the same rows are measured, updated, or
   deleted, in the same eventual state; only the commit granularity changes.
   Ordering of `ListGrainDisks` (`ORDER BY id`) and project-id allocation
   remains deterministic for the grains in a pass.

No database schema change in this step.

## Design

A pass that takes one write transaction for N rows makes worst-case lock hold
time O(N) and makes a failed commit throw away all work. A batch of 100
single-row updates on a WAL database with `synchronous=NORMAL` is a few
milliseconds of write lock; the next batch yields the lock to queued user
writes. Measuring disk usage walks grain directories (slow) and must stay
outside any transaction, as it already does.

Batch deletes use `rowid IN (SELECT ... LIMIT n)` because SQLite is built
with `SQLITE_ENABLE_UPDATE_DELETE_LIMIT` off by default; do not write
`DELETE ... LIMIT` directly. Loop until the helper returns 0 so a large
backlog drains across iterations instead of one giant transaction; each
iteration is a trivial write transaction.

Do not add goroutines or concurrency to the purge/disk loop: it runs on the
hourly ticker and is already off the request path. Batching alone is the fix.

## Steps

1. Add the batched disk-usage write and project-id-in-tx database methods in
   `internal/server/database/diskquota.go`.
2. Add batched delete helpers in `internal/server/database/queries_activity.go`
   and `queries_sessions.go` (or the sessions query file), plus tests for the
   limit and cutoff semantics.
3. Rewrite `measureGrainDisksAt` to write in batches with its own transaction
   per batch and the test seam; remove the per-grain nested transaction from
   `allocateGrainProjectID`.
4. Rewrite `purgeActivityBefore`/`purgeSessionsBefore` to loop batched
   deletes; audit published-sites and transfer cleanup deletes.
5. Add server tests for batch boundaries and failure continuation; update
   `Pitfalls`/Implementation notes with the audit outcome for import and
   merge atomicity.

## Tests

- `TestMeasureGrainDisksWritesInBoundedBatches`: seed more than one batch of
  grains, run `measureGrainDisksAt`, assert all rows updated and the batch
  seam observed more than one committed batch, each at most the configured
  size.
- `TestDiskQuotaBatchFailureContinuesWithRemainingBatches`: inject a failing
  write for one batch (or close/corrupt one row update via a test seam) and
  assert other batches still commit.
- `TestDeleteActivityBeforeBatchRespectsLimitAndCutoff`: rows before and
  after the cutoff, limit smaller than matching count; repeated calls drain
  exactly the old rows.
- `TestPurgeActivityDeletesInBoundedBatches` and
  `TestPurgeSessionsDeletesInBoundedBatches`: assert all expired rows are
  gone, live/recent rows remain, and the operation used more than one
  transaction when the seeded count exceeds the batch size.
- `TestImportAndConvertRemainSingleTransaction` (or a documented
  Implementation-note check): existing import/merge tests still observe
  all-or-nothing behavior.

## Legacy import parity

No database schema change; no import mapping. The legacy importer's atomic
transaction is intentionally preserved. New database query helpers do not
change imported row semantics.

## Definition of done

```
go test ./internal/server/database/... -count=1
go test ./internal/server/main -run 'TestMeasureGrainDisks|TestDiskQuota|TestPurge' -count=1
make build
./scripts/run-tests.sh
./scripts/doc-check.sh
```

- R1-R4 satisfied; import and account merge remain single-transaction.
- No new goroutines or background loops; existing cancel/done lifecycle
  for `diskQuotaLoop` and `purgeLoop` is unchanged.
- Batch sizes are named constants (not magic numbers) and documented in
  Implementation notes.

## Pitfalls

- Do not run the disk-usage measurement while holding a write transaction;
  only the row updates belong in the batch transaction.
- `allocateGrainProjectID` currently opens its own transaction; calling it
  from inside a batch transaction would deadlock on the single writer
  connection. Read the max project id and update the grain within the
  passed `Tx` instead.
- Tests that run the background pass must use a file-backed temp DB (the
  `:memory:` pool is one connection; a second handle sees an empty database)
  and must not rely on the hourly ticker — call the pass function directly.
- A batched `DELETE` subquery must filter the same predicate as the original
  delete (`createdAt < ?` for activity, revoked-before-cutoff for sessions);
  keep the cutoff comparison strict to match existing tests.
- Do not swallow batch failures silently: log with the error and batch index
  so an operator can see partial progress.
- `rowid` is available on both tables (they are ordinary rowid tables), but
  check any `WITHOUT ROWID` table before converting its delete to this form.
