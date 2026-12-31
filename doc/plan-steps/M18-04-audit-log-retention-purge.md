# M18-04 - Audit log retention purge

Milestone: M18 - Database concurrency and observability
Plan item: M18.4
Depends on: M18-02
Blocks: nothing
Size: 1-2 days
Status: implemented

## Context

`purgeLoop` (`internal/server/main/purge.go:25-46`) runs hourly and purges
trashed grains (`grainPurgeRetention` = 30 days), revoked sessions,
activity rows (`purgeActivityBefore`, retention `activityRetention` = 90 days
at `internal/server/main/activity.go:22-24`), published sites, stale transfer
tokens/history, and expired stayAwake handles.

The `auditLog` table (`migrations.go:1041-1057`, with indexes `auditLog_at`
on `at` and `auditLog_org` on `orgId`) receives a row for every admin and
security-sensitive action. Nothing ever deletes from it: it grows without
bound on a long-lived instance, slowing writes, backups and audits. It is
never imported from Sandstorm (`doc/migrate-from-sandstorm.md` notes it
starts empty), so its rows are entirely Tempest-generated.

`M18-02` added the bounded delete helpers (`DeleteActivityBeforeBatch`,
`DeleteSessionsRevokedBeforeBatch`, `DeleteRevokedSitesBeforeBatch`,
`DeleteFinishedTransfersBeforeBatch`), the `purgeInBatches` loop and shared
`purgeDeleteBatchSize` = 1000 constant, the `onPurgeBatch` seam, and the
rowid-subquery `LIMIT` pattern; this step follows that pattern (and reuses
`purgeInBatches`) so an audit purge cannot hold the write lock over a large
delete.

Line numbers are as of commit `09a73b8`.

## Goal

Audit log rows older than a documented retention window are deleted
periodically by the existing purge loop using bounded batched transactions,
with the same scheduling, logging and error-continuation behavior as the
activity purge. Recent audit rows and the admin audit views are unchanged.

## Requirements

R1. Define an audit retention constant in `internal/server/main` beside the
   other retention constants (`activityRetention` in `activity.go`):
   `auditLogRetention = 365 * 24 * time.Hour` (one year). Document the value
   and that it is not user-configurable in this step in the operator-facing
   audit documentation (the admin audit page docstring or
   `doc/troubleshoot.md` where audit behavior is described; check where
   `auditLog` is described under `doc/`). Do not add a settings entry in this
   step; a configurable retention window would require a
   `capnp/settings.capnp` entry, `doc/configure.md` row and `env.sh.example`
   default and is out of scope.

R2. Add a bounded delete query in `internal/server/database/queries_admin.go`
   or the audit query file: `DeleteAuditLogBeforeBatch(cutoff time.Time,
   limit int) (int, error)` deleting at most `limit` rows with `at < cutoff`
   using the M18-02 rowid-subquery pattern, returning rows affected. Keep
   `auditLog_at` as the supporting index.

R3. Add `func (s *server) purgeAuditLogBefore(cutoff time.Time)` in
   `internal/server/main/purge.go` (or `audit.go`): delete in batches with
   `DeleteAuditLogBeforeBatch(cutoff, purgeDeleteBatchSize)` inside the
   existing `purgeInBatches` helper (or an equivalent loop that opens one
   write transaction per batch with the M18-01 write-transaction helper),
   accumulating the count; on error log `purging audit log` with the error and
   stop the pass; on success log `Purged old audit log rows` with the count
   when > 0. Wire it into `purgeLoop` with
   `s.purgeAuditLogBefore(now.Add(-auditLogRetention))` in the same tick as the
   other purges. If `purgeInBatches` is reused, the error log names the purge
   as `purging audit log`; tests can observe committed batches through the
   existing `onPurgeBatch` seam (`"audit log"` kind or whatever name is passed).

R4. Preserve audit behavior: writes to `auditLog` during a purge are
   unaffected (each is its own transaction under the single-writer model);
   rows with `at >= cutoff` are never deleted; `auditLog_org` and
   `auditLog_at` remain valid. The admin audit page and org-scoped audit
   views keep working without SQL changes.

No database schema change beyond the index added by M18-03 (which already
indexes `auditLog_at`); no new table or column.

## Design

One-year retention matches the practical self-hosted audit need while
bounding the table; the activity feed keeps its shorter 90-day window. Use
the same batched-delete shape as session/activity purge so a backlog drains
across bounded transactions rather than one long delete.

Do not delete audit rows inside a request handler or at startup; only the
hourly purge loop owns retention. Do not tie retention to grain purge (a
deleted grain's audit rows have descriptive `target` text and are not
foreign-keyed to grains; they age out by timestamp).

## Steps

1. Add `DeleteAuditLogBeforeBatch` to the database package with unit tests.
2. Add `purgeAuditLogBefore` and wire it into `purgeLoop`; add a test seam or
   direct call path as the other purge functions use (they are called from
   tests directly with a cutoff).
3. Add server tests for cutoff semantics, batching, and purge loop wiring.
4. Update docs/notes with the retention constant and Implementation notes
   (including the observed behavior if the audit docs say retention is
   indefinite — fix that sentence in place).

## Tests

- `TestDeleteAuditLogBeforeBatchRespectsLimitAndCutoff`: seed old and recent
  rows; repeated calls drain only `at < cutoff`, in chunks no larger than the
  limit.
- `TestPurgeAuditLogBeforeDeletesOnlyExpiredRows`: seed an old row and a
  recent row, call `purgeAuditLogBefore`, assert old gone, recent kept, and
  the returned/logged count.
- `TestPurgeAuditLogBeforeStopsOnErrorAndKeepsEarlierBatches`: inject a
  failing batch via a query/test seam if practical, or assert the error path
  by closing the DB; document the substitution in notes if the error path is
  only covered by a database-layer test.
- `TestPurgeLoopIncludesAuditLogRetention`: assert the loop calls the audit
  purge with `now - auditLogRetention` (extract a one-tick helper or use the
  existing test pattern for `purgeLoop`; if no such seam exists, call the
  purge function directly and note it).
- Existing admin audit-page tests remain green.

## Legacy import parity

No database schema change in this step (the `auditLog` table and its indexes
already exist; `auditLog_at` comes from migration 1 and `auditLog_org` from
migration 26). No import mapping change: Sandstorm audit rows are not
imported and Tempest's audit log starts empty.

## Definition of done

```
go test ./internal/server/database/... -count=1
go test ./internal/server/main -run 'TestPurge|TestAudit' -count=1
make build
./scripts/run-tests.sh
./scripts/doc-check.sh
```

- Audit rows older than 365 days are removed by the hourly purge; recent
  rows remain.
- Delete work is batched (no single unbounded delete).
- Retention constant and behavior are documented; no new setting or schema
  entry was added.

## Pitfalls

- `auditLog.at` is Unix seconds; compare with `cutoff.Unix()` and keep the
  strict `<` comparison consistent with `DeleteActivityBefore`.
- The purge loop runs in one goroutine and must not block shutdown; keep
  using `s.db.BeginWriteTx`/`BeginWrite` with the loop context where
  available, matching the loop's cancel/done lifecycle.
- If the admin audit page or docs currently state that audit records are
  kept forever, correct that text in the same change rather than leaving a
  contradiction.
- Do not add a new settings entry silently; a configurable retention setting
  requires the full settings/doc workflow (schema list entry, `doc/configure.md`,
  `env.sh.example`, restart-required list only if read at startup) and was
  deliberately excluded from this step.
- Any test that seeds rows and runs the purge must use a file-backed temp
  database if it exercises a background loop, because `:memory:` connections
  are per-pool-connection databases.

## Implementation notes

- Implemented as specified. `auditLogRetention = 365 * 24 * time.Hour` lives
  in the const block of `internal/server/main/purge.go` beside
  `purgeDeleteBatchSize`; it is not a settings entry and there is no schema
  change (next free migration version stays **28**).
- `DeleteAuditLogBeforeBatch(cutoff, limit)` in
  `internal/server/database/admin.go` uses the M18-02 rowid-subquery pattern
  (`DELETE FROM auditLog WHERE rowid IN (SELECT rowid FROM auditLog WHERE
  at < ? LIMIT ?)`), compares `cutoff.Unix()` with strict `<`, returns rows
  affected, and deletes nothing for `limit <= 0`. `auditLog_at` serves the
  subquery.
- `purgeAuditLogBefore(cutoff)` in `internal/server/main/purge.go` reuses
  `purgeInBatches("audit log", ...)` with `purgeDeleteBatchSize`, so a batch
  failure logs `purging audit log` and stops the pass while earlier batches
  stay committed, and a successful pass logs `Purged old audit log rows` with
  the count when > 0. `onPurgeBatch` reports the `"audit log"` kind.
- The purge loop body was extracted into `(*server).purgeOnce(now)` (called by
  `purgeLoop` on each hourly tick) so tests can assert the loop wiring without
  waiting for the ticker; `purgeOnce` calls
  `purgeAuditLogBefore(now.Add(-auditLogRetention))` alongside the other
  purges.
- Documentation: `doc/users.md`'s admin Audit log bullet now states the
  one-year fixed retention and the hourly purge; no doc claimed audit rows
  were kept forever.
- Tests: `TestDeleteAuditLogBeforeBatchRespectsLimitAndCutoff`
  (`database/purge_test.go`) covers the limit, strict cutoff and
  `limit <= 0`; `TestPurgeAuditLogBeforeDeletesOnlyExpiredRows` covers cutoff
  and the reported batch count; `TestPurgeLoopIncludesAuditLogRetention` calls
  `purgeOnce` and asserts the `now - auditLogRetention` boundary;
  `TestPurgeAuditLogBeforeStopsOnErrorAndKeepsEarlierBatches` seeds
  `purgeDeleteBatchSize+1` rows and closes the database from `onPurgeBatch`
  after the first committed batch, asserting the pass stops with one batch
  kept and the remaining row still present on reopen. RED was proven by four
  mutations: `at < ?` -> `at <= ?` in the database helper, removing the
  `purgeAuditLogBefore` call from `purgeOnce`, changing the batch limit in
  `purgeAuditLogBefore` to 0, and replacing `return total` with `continue` in
  `purgeInBatches`'s error branch.
- Dependency correction: the header's `Blocks: M18-05` contradicted M18-05's
  own `Depends on: M18-01` (the index ordering note already says M18-05 runs
  in parallel and does not need this step), so it now reads `Blocks: nothing`.
