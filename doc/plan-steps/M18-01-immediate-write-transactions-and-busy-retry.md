# M18-01 - Immediate write transactions and uniform busy retry

Milestone: M18 - Database concurrency and observability
Plan item: M18.1
Depends on: M0-02, M5-03
Blocks: M18-02, M18-03, M18-04, M18-05, M18-06
Size: 3-4 days
Status: implemented

## Context

Tempest opens one SQLite file (`internal/server/database/database.go`). File
backed databases run WAL with `_foreign_keys=on&_busy_timeout=5000` and a pool
of 8 connections (`maxOpenConnsFile`, `sqliteDSN`, `OpenSQL`,
`database.go:35-105`). `DB` wraps one `*sql.DB` (`database.go:121-131`) and
`BeginTx`/`Begin` call `sqlDB.BeginTx(ctx, nil)` (`database.go:133-143`),
which the go-sqlite3 driver turns into a plain deferred `BEGIN`.

SQLite acquires the write lock lazily in a deferred transaction. When a
transaction reads first and then writes while another writer has committed in
between, SQLite returns `SQLITE_BUSY` immediately on the upgrade attempt and
does not invoke the busy handler, so `_busy_timeout` does not help. The code
already documents and works around this in one place:
`sandstormApiImpl.storeSavedObject` (`internal/server/main/sandstorm-api.go:187-266`)
reads in a separate transaction, retries the write loop 5 times on
`isSQLiteBusy`, and `isSQLiteBusy` (`sandstorm-api.go:270-276`) imports
go-sqlite3 into `servermain` to test error codes. Other read-then-write
handlers open deferred transactions and surface lock contention as a failed
request.

The driver version pinned in `go.mod` (mattn/go-sqlite3 v1.14.53) ignores
`sql.TxOptions`: its `begin` executes the connection's `txlock` string, and
`_txlock=immediate|exclusive|deferred` is parsed from the DSN per connection
(`sqlite3.go:1264-1268`, `1390`, `1459-1469` in the module cache).
Transaction mode is therefore a property of the connection, not of
`BeginTx`.

Line numbers are as of commit `09a73b8`.

## Goal

Transactions that mutate the database acquire SQLite's write lock at `BEGIN`
(`BEGIN IMMEDIATE`), so they wait on `_busy_timeout` instead of failing an
upgrade immediately. A single `database` helper classifies busy errors and
retries lock-contention failures with bounded, context-aware backoff; no
package outside `internal/server/database` imports go-sqlite3. Read-only
transactions keep deferred `BEGIN` so concurrent readers are not serialized.

## Requirements

R1. Add a write-transaction path to the database package:
   - `DB.BeginWriteTx(ctx context.Context) (Tx, error)` opens a transaction
     whose first statement is `BEGIN IMMEDIATE`, and `DB.BeginWrite()` wraps it
     with `context.Background()` for callers without a context (matching
     `Begin`/`BeginTx` at `database.go:133-143`).
   - Implement this without changing the go-sqlite3 dependency or handing a
     raw `*sql.Tx` outside the package. Concretely: `DB` keeps a second
     `*sql.DB` handle (`writeDB`) opened with the same DSN plus
     `_txlock=immediate` and `SetMaxOpenConns(1)` for file-backed databases;
     `InitDB` discovers the database file path with `PRAGMA database_list`
     (as `migrations.go:701` already does) and opens that handle. For
     in-memory paths (`isMemorySQLitePath`) there is only one connection and
     no cross-connection upgrade race, so `writeDB` is the existing handle.
     `DB.Close` closes both handles once.
   - Keep the reader pool bounds (`maxOpenConnsFile = 8`, `maxIdleConnsFile
     = 4`) and the existing `BeginTx`/`Begin` semantics (deferred, read-mostly)
     unchanged. Total open connections for a file database become at most 9.
   - `Tx` keeps wrapping `*sql.Tx` so the ~15k lines of query methods need no
     signature churn.

R2. Move busy classification into the database package:
   - `database.IsBusy(err error) bool` is the single predicate for
     `SQLITE_BUSY`/`SQLITE_LOCKED` (and wrapped errors), replacing
     `isSQLiteBusy` in `internal/server/main/sandstorm-api.go:270-276`.
   - Remove the `github.com/mattn/go-sqlite3` import from `servermain`; the
     driver import stays only in `internal/server/database/database.go` (and
     the blank import in `internal/server/database/legacy/import.go:18` is
     dropped once its callers go through `database.OpenSQL`/`InitDB`).

R3. Add a uniform bounded retry helper:
   - `database.RetryWrite(ctx context.Context, db DB, fn func(Tx) error) error`
     opens a `BeginWriteTx` transaction per attempt, commits on nil error,
     rolls back otherwise, and retries only when `IsBusy(err)` is true (up to
     5 attempts, backoff 10/20/40/80 ms, aborting on `ctx.Done()` and
     returning the last error). A non-busy error is returned immediately.
   - Convert `storeSavedObject` to use it, preserving its behaviour: an
     existing grain-owned ref returns the stored token, a unique-index loss
     returns the winner's token via `findExistingGrainObject`, and any other
     failure is reported as `SandstormApi.save: ...`.

R4. Convert write handlers to the immediate path:
   - Every transaction that performs an `INSERT`, `UPDATE` or `DELETE` starts
     with `BeginWriteTx`/`BeginWrite` (or `RetryWrite` where contention is
     expected); read-only handlers keep `BeginTx`/`Begin`.
   - At minimum convert the write paths in `internal/server/main` that read
     before writing: sandstorm-api capability/grant mutations, admin role/
     disable/delete/transfer handlers, shell bridge mutation endpoints,
     transfers, API token mint/revoke, mail/mailbox mutations, settings
     writes, account merge/convert, and the purge/disk-quota loops; and the
     write helpers in `internal/server/database/admin.go`,
     `convert.go`, `queries_keyring.go`, `queries_grants.go`,
     `queries_grains.go`, `transfers.go`, `apitokens.go`, `mailboxes.go`,
     `organizations`/`orgs.go`, `publish.go`, `trash`/purge queries and
     `scheduledjobs.go`.
   - No transaction may read via one transaction and write via a second one
     to dodge lock upgrades; the split-read pattern in `storeSavedObject`
     remains allowed only where uniqueness races require re-reading the
     winner.

R5. Record the audit in the step's Implementation notes: list which handler
   files were converted, which stayed read-only, and any write transaction
   left deferred with the reason.

No database schema change in this step.

## Design

Why a second handle: `database/sql` exposes transaction mode only through
`TxOptions`, which go-sqlite3 ignores; DSN `_txlock` is per connection. A
single-connection `writeDB` handle gives every write transaction
`BEGIN IMMEDIATE` without touching query code, and a dedicated writer
connection turns concurrent writers into an ordered Go queue instead of a
SQLite busy-handler spin. Readers continue to use the 8-connection WAL pool,
so they are neither blocked by nor blocked by the writer.

`RetryWrite` is the safety net for contention that still reaches SQLite: the
writer handle is one connection inside this process, but the CLI, migrations,
backup (VACUUM INTO) and tests open the same file from other handles and
processes. Retrying whole transactions is safe because nothing is committed
on a failed attempt.

The in-memory fallback matters for tests: each pooled connection to
`:memory:` is a separate database, and `OpenSQL` pins it to one connection
(`database.go:97`), so a second handle would be an empty database. When
`PRAGMA database_list` reports an empty/temp path (or `isMemorySQLitePath`
is true), `writeDB = sqlDB`.

Do not enable `_txlock=immediate` on the reader pool: almost every read uses
`BeginTx`, and making those transactions take the write lock would serialize
all readers behind the writer.

## Steps

1. Add `writeDB`, path discovery, `BeginWriteTx`, `BeginWrite`, `IsBusy`,
   `RetryWrite`, and `Close`/pool wiring in
   `internal/server/database/database.go`; update the package doc comment
   (`database.go:1-10`).
2. Add unit tests in `internal/server/database/database_test.go` on a
   file-backed temp database: deferred read-then-write reproduces immediate
   busy while `BeginWriteTx` waits and commits; retry succeeds after a
   competing writer releases the lock; retry stops on context cancellation;
   in-memory `BeginWriteTx` still works.
3. Replace `isSQLiteBusy` in `internal/server/main/sandstorm-api.go` with
   `database.IsBusy`, rewrite `storeSavedObject` around `RetryWrite`, and
   remove the go-sqlite3 import.
4. Convert write handlers and database write helpers to `BeginWriteTx` /
   `BeginWrite` as listed in R4; keep commits/rollbacks and error text
   unchanged.
5. Run the targeted concurrency tests plus the server and database suites;
   record the audit (R5) in this file's Implementation notes.

## Tests

- `TestBeginWriteTxAcquiresWriteLockBeforeRead`: on a file-backed DB, a
  competing connection holds the write lock; a deferred transaction that
  reads then writes returns a busy error, while `BeginWriteTx` waits until the
  lock is released and then commits.
- `TestRetryWriteRetriesBusyAndStopsOnContextCancel`.
- `TestRetryWriteDoesNotRetryNonBusyError`.
- `TestBeginWriteTxOnMemoryDatabase`.
- `TestStoreSavedObjectConcurrentSavesReturnSameToken` (concurrent goroutines
  saving the same object; all receive one token and no request fails with a
  busy error).
- A package audit test or documented grep in the notes confirming no
  `github.com/mattn/go-sqlite3` import remains under `internal/server/main`.

## Legacy import parity

No database schema change; no import mapping. `internal/server/database/legacy/import.go`
keeps its single atomic transaction and switches its begin call to
`BeginWriteTx` only if it writes (it does), with no data mapping change.

## Definition of done

```
go test ./internal/server/database/... -count=1
go test ./internal/server/main -run 'TestStoreSavedObject|TestAdmin|TestConvert' -count=1
make build
./scripts/run-tests.sh
./scripts/doc-check.sh
```

- No go-sqlite3 import outside `internal/server/database`.
- R1-R5 satisfied and the R5 conversion audit recorded in Implementation
  notes.
- No behavior change to HTTP statuses, error strings, or stored data for
  uncontended requests.

## Pitfalls

- Never read settings (`s.settings.GetBool/GetString`) or open a second DB
  connection while a transaction is open on a file-backed database: the
  layered settings source queries its own connection and the request can
  deadlock or block up to `_busy_timeout`.
- The writer handle is one connection. Do not call `BeginWriteTx` recursively
  (a helper that opens its own write transaction while called with a `Tx` in
  scope deadlocks until context cancellation); helpers must accept the `Tx`
  they are given.
- `_txlock=immediate` must be appended to the writer DSN without dropping
  `_foreign_keys=on`, `_busy_timeout=5000`, `_journal_mode=WAL` and
  `_synchronous=NORMAL`; do not duplicate the DSN builder — extend
  `sqliteDSN` with a mode argument or helper.
- Tests that use `:memory:` must not expect a second handle to see committed
  rows; keep the single-connection fallback and do not remove
  `SetMaxOpenConns(1)` for memory.
- `isSQLiteBusy` is also referenced by tests; search for callers before
  deleting it and point them at `database.IsBusy`.
- `storeSavedObject` currently relies on reading outside the write
  transaction for the unique-index race; preserve the
  `findExistingGrainObject` fallback when rewriting it around `RetryWrite`.
- `busy_timeout` is 5 seconds: a lock held longer still returns an error, so
  do not treat a busy failure as a permanent failure without rollback, and
  keep contexts propagated into `BeginWriteTx` so a canceled request does not
  wait out the timeout.

## Implementation notes

- `internal/server/database/database.go` adds `writeDB` to `DB`,
  `BeginWriteTx`/`BeginWrite` (single-connection `_txlock=immediate` handle),
  `IsBusy`, and `RetryWrite` (five attempts, 10/20/40/80 ms backoff, context
  cancellation aborts and returns the last error). `sqliteDSNMode` keeps the
  production DSN (foreign keys, WAL, synchronous, busy timeout) and appends
  `_txlock`. `Close` closes both handles once; `InitDB` keeps the existing
  single handle for in-memory databases.
- `openWriteHandle` in `schema.go` discovers the file path with
  `PRAGMA database_list` and opens the writer with `SetMaxOpenConns(1)`. It
  mirrors the reader handle's effective `PRAGMA foreign_keys` and
  `PRAGMA journal_mode` so a raw `sql.Open` test fixture (SQLite defaults)
  and production `OpenSQL` (FK on, WAL) each keep matching semantics on both
  handles; the production writer still gets all the flags in `sqliteDSN`.
- `storeSavedObject` now uses `database.RetryWrite`; the existing read-before-
  write lookup and the `findExistingGrainObject` unique-index fallback are
  preserved. `isSQLiteBusy` and the `go-sqlite3` import were removed from
  `servermain`; the driver is imported only by
  `internal/server/database/database.go` (test-file blank imports were
  removed too).
- Existing `TestSaveConcurrent` already exercised the capnp save path under
  concurrency; added `TestStoreSavedObjectConcurrentSavesReturnSameToken` to
  drive `storeSavedObject` directly. Database tests added in
  `internal/server/database/database_test.go`:
  `TestBeginWriteTxAcquiresWriteLockBeforeRead`,
  `TestRetryWriteRetriesBusyAndStopsOnContextCancel`,
  `TestRetryWriteDoesNotRetryNonBusyError`,
  `TestBeginWriteTxOnMemoryDatabase`, plus `TestIsBusy` and
  `TestSQLiteDSNWriterKeepsSettings`. Total open connections for a file
  database remain 8 readers + 1 writer (9).
- Database/CLI write helpers converted: `database.SetSettingValue`
  (`queries_settings.go`) and the legacy importer's single transaction
  (`database/legacy/import.go`). The migration runner's raw
  `sqlDB.Begin()` in `migrations.go` remains deferred deliberately: it runs
  before `InitDB` creates the writer handle and applies migrations
  sequentially at startup, before any request concurrency. No handler read
  then writes through a second transaction to avoid upgrades (the
  `storeSavedObject` split read is the allowed unique-index re-read).

### Write-transaction conversion audit (R5)

Converted files (all now use `BeginWriteTx`/`BeginWrite` for transactions that
write, including transactions that may create an account through
`CredentialAccount`):

- `cmd/tempest-dev-login/main.go`, `cmd/tempest-make-invite/main.go`,
  `cmd/tempest-make-user/main.go`, `internal/e2e/harness.go`,
  `internal/server/mail/mail.go`
- `internal/server/main/`: `admin.go`, `admin_apps.go`, `admin_grains.go`,
  `admin_ldap.go`, `admin_mail.go`, `admin_ops.go`, `admin_session.go`,
  `admin_transfers.go`, `anonymous.go`, `apitoken.go`, `attenuation.go`,
  `auth.go`, `conversion.go`, `demo.go`, `diskquota.go`, `email.go`,
  `email_login.go`, `external-api.go`, `grain_standby.go`, `inbound.go`,
  `install-app.go`, `install_package.go`, `invites.go`, `ipnetwork.go`,
  `market.go`, `orgs.go`, `package-metadata.go`, `powerbox.go`, `profile.go`,
  `publish.go`, `purge.go`, `restore.go`, `saml.go`, `sandstorm-api.go`,
  `schedule.go`, `server.go`, `session-context.go`, `sessions.go`,
  `sharecap.go`, `sharing.go`, `shell_bridge_activity.go`,
  `shell_bridge_apps.go`, `shell_bridge_auth.go`, `shell_bridge_grains.go`,
  `shell_bridge_sharing.go`, `shell_bridge_views.go`, `stayawake.go`,
  `systemlog.go`, `transfers.go`, `viewcontroller.go`, `viewregistry.go`

Files whose transactions stayed deferred (read-only, or read-only after
account lookup; verified by call graph):

- `internal/e2e/app.go`, `internal/server/backup/backup.go`,
  `internal/server/backup/restore.go`, `internal/server/container/container.go`
- `internal/server/main/`: `admin_grain_resources.go`, `admin_resources.go`,
  `avatar.go`, `backup.go`, `icons.go`, `limits.go`, `mail.go`, `notify.go`,
  `permwatch.go`, `powerbox_api_session.go`, `powerbox_provider_handlers.go`,
  `powerbox_session.go`, `shell_bridge.go`, `shell_bridge_powerbox.go`,
  `shell_bridge_standby.go`, `standby.go`, `tied.go`

(`admin.go` also has the read-only delete-confirmation branch;
`viewcontroller.go` uses the write path for authorization transactions because
`CredentialAccount` may create an account, and still commits/rolls back that
transaction before stopping a grain for `updateApp`.)
