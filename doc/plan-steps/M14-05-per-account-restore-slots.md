# M14-05 - Cap restore uploads per account

Milestone: M14 - Security audit follow-ups
Plan item: M14.5 (follow-up audit finding 5)
Depends on: M13-08, M14-03
Blocks: nothing
Size: half a day
Status: implemented

## Context

Follow-up security audit of the M13 hardening fixes at commit `53d983d`
(2026-12-22). `M13-08` bounds concurrent `POST /grain/restore` uploads with a
global non-blocking semaphore `server.restoreSlots` (`chan struct{}`, capacity
`restoreMaxConcurrent = 2` in `internal/server/main/bodytimeout.go:36`),
declared at `internal/server/main/server.go:235-239` and initialised in
`newServer` at `server.go:321`. `handleGrainRestore`
(`internal/server/main/restore.go:81-130`) resolves the caller's account and
role at `restore.go:96`, acquires a slot after that check
(`restore.go:112-119`, 429 via `respondRestoreError` before reading the body
and before `receiveRestoreUpload` at `:121`), and releases it with a `defer`.
The longer restore read budget is `restoreBodyReadTimeout = 15 * time.Minute`
(`bodytimeout.go:29`), applied in `receiveRestoreUpload` (`restore.go:195-198`).

Because the cap is global with only two slots, a single authenticated
user-role account can start two slow/trickled restore uploads and hold both
slots for up to 15 minutes each, blocking restores for every other user; it can
repeat this. The per-account identity is already available at `restore.go:96`
(`accountID, role, err := s.restoreAccountID(sess)`).

Existing tests in `internal/server/main/restore_test.go`:

- `TestRestoreConcurrencyLimit` (`:581`) reaches into `srv.restoreSlots`
  (`cap`, `len`, send/release) to hold a slot and assert 429/no temp/no grain,
  then releases and asserts success;
- `TestRestoreSlotReleasedOnError` (`:618`) asserts the slot is released after
  malformed input;
- fixtures: `seedRestoreApp` (`:38`, creates `id_alice` + credential),
  `validBackupZip` (`:98`), `restoreRequest` (`:108`), `countAccountGrains`
  and `dirEntries` helpers; `addTestAccount(t, tx, "id_bob")` and
  `addTestCredential(t, tx, "id_bob")` from other test files can seed a second
  user account.

Line numbers are as of commit `53d983d`.

## Goal

At most one restore upload per account and at most `restoreMaxConcurrent` (2)
uploads globally run at once. A second concurrent restore from the same
account is refused with the existing 429 before its body is read (no temp
file, no grain), while another account's restore can still use the remaining
global slot. Slots are released on every return path.

## Requirements

R1. Replace the `chan struct{}` semaphore with a small concurrency limiter
   in `bodytimeout.go` (and the `server` field in `server.go`):

   - keep `const restoreMaxConcurrent = 2` and add
     `const restoreMaxConcurrentPerAccount = 1`;
   - define a type (e.g. `restoreSlots`) with a mutex, the current global
     active count, and a `map[types.AccountID]int` per-account count.
     Provide `Acquire(accountID types.AccountID) (release func(), ok bool)`
     that atomically refuses when the global count is at
     `restoreMaxConcurrent` or the account's count is at
     `restoreMaxConcurrentPerAccount`, and otherwise increments both and
     returns an idempotent `release` closure that decrements both and deletes
     the account's map entry at zero. The zero value of the limiter must be
     usable (lazy-init the map) or it must be initialised in `newServer`; do
     not copy a limiter containing a mutex.
   - update the `server` field type/comment (`server.go:235-239`) and remove
     the channel initialisation at `server.go:321` if the zero value is
     usable.

R2. In `handleGrainRestore`, replace the `select` on `s.restoreSlots` with:

   ```go
   release, ok := s.restoreSlots.Acquire(accountID)
   if !ok {
       s.respondRestoreError(w, restoreErr(http.StatusTooManyRequests,
           "too many restores in progress; try again later"))
       return
   }
   defer release()
   ```

   Keep the position after `restoreAccountID` (after the user-role check) and
   before `receiveRestoreUpload`, so a refused request reads no body, creates
   no temp file and creates no grain. Keep the 429 message and JSON shape.

R3. Update and extend `internal/server/main/restore_test.go`:

   - rewrite `TestRestoreConcurrencyLimit` and
     `TestRestoreSlotReleasedOnError` to use the new limiter API (or hold
     slots via `Acquire`) instead of channel len/cap hacks; assert the same
     observable outcomes (429, no grain, no temp file, success after release,
     release on validation error);
   - add `TestRestorePerAccountLimit`: seed a second user account
     (`id_bob` via `addTestAccount` + `addTestCredential`) sharing the same
     installed package; hold one restore slot with alice's account (or use a
     blocked/slow upload via the limiter), then assert a second restore from
     alice returns 429 with no temp file/grain while a restore from bob
     succeeds 201 using the remaining global slot;
   - add/assert a global-cap case: with alice and bob each holding one slot,
     a third account's restore returns 429; after releasing one, it
     succeeds;
   - assert the limiter returns to zero active for all accounts after
     success and after errors (no map entry leak).

R4. Update the restore/flooding bullet in `doc/hardening.md:88-98` to say at
   most two restore uploads run concurrently globally and at most one per
   account; further requests are refused with 429 before their body is read.

## Design

```go
const (
    restoreMaxConcurrent           = 2
    restoreMaxConcurrentPerAccount = 1
)

type restoreSlots struct {
    mu         sync.Mutex
    active     int
    perAccount map[types.AccountID]int
}

func (r *restoreSlots) Acquire(account types.AccountID) (func(), bool) {
    r.mu.Lock()
    defer r.mu.Unlock()
    if r.perAccount == nil {
        r.perAccount = make(map[types.AccountID]int)
    }
    if r.active >= restoreMaxConcurrent ||
        r.perAccount[account] >= restoreMaxConcurrentPerAccount {
        return nil, false
    }
    r.active++
    r.perAccount[account]++
    released := false
    return func() {
        r.mu.Lock()
        defer r.mu.Unlock()
        if released {
            return
        }
        released = true
        r.active--
        r.perAccount[account]--
        if r.perAccount[account] == 0 {
            delete(r.perAccount, account)
        }
    }, true
}
```

`server.restoreSlots` becomes a value or pointer of this type. A value field
with the zero value usable means no constructor wiring is required; do not
copy the server struct (it is always used by pointer).

## Steps

1. Replace the channel semaphore with the per-account limiter in
   `bodytimeout.go`; update the `server` field and `newServer` init in
   `server.go`.
2. Update `handleGrainRestore` to acquire/release via the limiter using
   `accountID`.
3. Rewrite the two existing restore-concurrency tests and add the per-account
   and global-cap tests (seed bob with the existing account/credential
   helpers).
4. Update `doc/hardening.md`.
5. Run focused restore tests, the package suite and `make check`.

## Tests

- `TestRestoreConcurrencyLimit` (rewritten): holding the global slots leads
  to 429 before body read, no temp file/grain; release allows success.
- `TestRestoreSlotReleasedOnError` (rewritten): after a malformed upload the
  slot is free and the next restore succeeds.
- `TestRestorePerAccountLimit` (new): alice's second concurrent restore is
  429; bob's restore succeeds while alice holds one slot.
- Global-cap coverage (new test or extended): two accounts hold the two
  slots, a third account gets 429, releasing one allows success.
- Existing restore tests all pass.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l internal/server/main/bodytimeout.go internal/server/main/server.go internal/server/main/restore.go internal/server/main/restore_test.go`
  reports nothing.
- `go test ./internal/server/main -run 'TestRestore' -count=1` passes.
- `go test ./internal/server/main -count=1` passes.
- `make check` passes.

## Pitfalls

- Acquire the slot **after** `restoreAccountID` (so a visitor/unauth caller
  cannot hold a slot and the accountID is known) and **before** reading the
  request body. A refused request must create no temp file and no grain; keep
  the existing 429 message so `TestRestoreConcurrencyLimit`'s substring check
  `"too many restores"` keeps matching.
- Release on every return path with `defer release()`; make the closure
  idempotent or only called once so a double-release cannot underflow.
- Delete the per-account map entry at zero so churn across many accounts does
  not grow the map without bound.
- Do not use `sync.Map` + separate global counter without one mutex; the check
  and increment must be atomic or two concurrent requests can both pass the
  last per-account/global slot.
- The test database is in-memory SQLite: close any transaction before issuing
  the next request (see `TestRestoreConcurrencyLimit`'s comment about
  `countAccountGrains`), and do not leave a transaction open in a fixture.
- `restoreAccountID` returns the account ID and role; do not re-resolve the
  account inside the limiter. Keep the session/role logic unchanged.
- `M14-03` is merged and generalised `bodytimeout.go`
  (`setBodyReadDeadline(w, d)`, `packageUploadBodyReadTimeout`); keep both
  the helper and the new limiter, and branch from a tree that contains them.

## Implementation notes

Implemented as written; no deviations.

Post-step line map:
- `internal/server/main/bodytimeout.go:47-50` — `restoreMaxConcurrent` /
  `restoreMaxConcurrentPerAccount`; `:55-58` — `restoreSlots` struct (imports
  `sync` and `internal/common/types`); `:65-91` — `Acquire`.
- `internal/server/main/server.go:241-245` — `restoreSlots restoreSlots`
  value field (comment updated); the `newServer` channel initialisation was
  removed (the zero value is usable).
- `internal/server/main/restore.go:107-119` — acquire/release around
  `receiveRestoreUpload`, keeping the 429 message and `respondRestoreError`.
- `internal/server/main/restore_test.go:580-590` — `seedRestoreAccount`;
  `:592-602` — `requireRestoreSlotCounts`; `:604-644` —
  `TestRestoreConcurrencyLimit` (two holder accounts fill the global cap);
  `:646-667` — `TestRestoreSlotReleasedOnError`; `:669-703` —
  `TestRestorePerAccountLimit`; `:705-733` — `TestRestoreGlobalConcurrencyLimit`.

Tests as named in the step; `requireRestoreSlotCounts` asserts the limiter's
`active` and `perAccount` map length, including an idempotent double-release
and zero map entries after success and errors. RED proven with three
compiling mutations of `bodytimeout.go`: dropping the per-account cap,
dropping the global cap (`restoreMaxConcurrent` replaced by 1000), and
leaving the zero entry in `perAccount`.

`doc/hardening.md`'s stalled-body/restore-flooding bullet was updated in the
code commit to say at most two restore uploads run globally and at most one
per account. No database schema change, so the legacy importer and the
`M7-05a` parity table are untouched.
