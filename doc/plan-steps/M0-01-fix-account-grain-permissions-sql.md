# M0-01 - Fix AccountGrainPermissions SQL

Milestone: M0 - Correctness and security foundation
Plan item: M0.1
Depends on: nothing
Blocks: M0-02, M0-03, M0-04, M2-03
Size: half a day
Status: implemented. Line references below are annotated with the tree before
this step (`54663de`) and after it, since the fix shifts everything below
`queries.go:225`.

## Context

`internal/server/database/queries.go:225-249` (line numbers as of commit
`54663de`; after this step it is `queries.go:237-286`) implements
`(tx Tx) AccountGrainPermissions(accountID, grainID) ([]bool, error)`.

It is wrong in three ways:

1. The join predicate is a tautology:

   ```sql
   WHERE keyringEntries.sha256 = keyringEntries.sha256
   ```

   It should join `keyringEntries.sha256 = sturdyRefs.sha256`. As written, the
   query cross-joins every sturdyRef with every keyring entry and returns
   whichever row SQLite produces first - the permissions of an unrelated grain.

2. It uses `QueryRow` and scans a single `appPermissions` string, so it cannot
   represent the union of several grants (an account can hold more than one
   entry for the same grain; see `M0-04`).

3. It returns `(nil, sql.ErrNoRows)` when the account simply has no grant,
   which callers cannot distinguish from a database failure. `viewcontroller.go`
   wraps that as "failed to fetch permissions" and fails the request.

`query_test.go:52-66` (as of `54663de`) contains a **commented-out**
`TestAccountGrainPermissions`. Do not uncomment it: it calls a 4-argument
`NewSharingToken(grainID, accountID,
perms, note)` that no longer exists (the real signature at `queries.go:251-255`
as of `54663de`; `queries.go:288-292` after this step
is 3 arguments, no account), it imports `require` which the file does not, and
it expects a *sharing token* to create a keyring grant - which it does not: a
share token is an `external-api` sturdyRef, not a `keyringEntries` row. Delete
the block as part of this step and replace it with the tests below.

`fmtPermissions`/`parsePermissions` (`queries.go:375-406` as of `54663de`;
`queries.go:413-445` after this step) encode a permission
set as a string of `t`/`f`. `fmtPermissions(nil)` is `""` and
`parsePermissions("")` is an empty slice, not an error - rely on that, do not
"fix" it.

## Goal

`AccountGrainPermissions` returns the union (bitwise OR) of every live grant the
account holds on the grain's root view, and reports "no grant" with a sentinel
error so callers can treat it as an authorization outcome rather than a bug.

## Requirements

R1. The join is `keyringEntries.sha256 = sturdyRefs.sha256`.
R2. All matching rows are read (use `Query`, not `QueryRow`), and their
    permission strings are unioned element-wise. The result length is the
    maximum length seen across rows.
R3. Zero rows returns `nil, ErrNoGrant` where `ErrNoGrant` is an exported
    sentinel (`var ErrNoGrant = errors.New("account has no grant on grain")`)
    in package `database`.
R4. Rows with `sturdyRefs.objectId IS NOT NULL` are excluded: those are
    app-saved objects, not the root view. Keep that predicate.
R5. Expired sturdyRefs (`expires <= now`) are excluded. Keep that predicate.
R6. A malformed `appPermissions` string still returns the parse error, not
    `ErrNoGrant`.
R7. Callers in `internal/server/main` continue to compile; update them in
    `M0-02` if the signature changes. Keep the signature
    `([]bool, error)` so this step is self-contained.

## Design

```go
var ErrNoGrant = errors.New("account has no grant on grain")

func (tx Tx) AccountGrainPermissions(accountID types.AccountID, grainID types.GrainID) ([]bool, error) {
    rows, err := tx.sqlTx.Query(
        `SELECT keyringEntries.appPermissions
         FROM sturdyRefs
         JOIN keyringEntries ON keyringEntries.sha256 = sturdyRefs.sha256
         WHERE sturdyRefs.grainId = ?
           AND sturdyRefs.objectId IS NULL
           AND sturdyRefs.ownerType = 'userkeyring'
           AND sturdyRefs.owner = ?
           AND sturdyRefs.expires > ?`,
        grainID, accountID, time.Now().Unix())
    if err != nil { return nil, exc.WrapError("AccountGrainPermissions", err) }
    defer rows.Close()

    var union []bool
    for rows.Next() {
        var perm string
        if err := rows.Scan(&perm); err != nil { return nil, err }
        bits, err := parsePermissions(perm)
        if err != nil { return nil, err }
        if len(bits) > len(union) {
            union = append(union, make([]bool, len(bits)-len(union))...)
        }
        for i, b := range bits { union[i] = union[i] || b }
    }
    if err := rows.Err(); err != nil { return nil, err }
    if union == nil { return nil, ErrNoGrant }
    return union, nil
}
```

Note the ordering of the join: start from `sturdyRefs` (the table that owns
grain/owner/expiry) and join the entry table. That keeps the existing
predicates meaningful.

## Steps

1. Add `ErrNoGrant` and rewrite the method in
   `internal/server/database/queries.go`.
2. Delete the commented-out `TestAccountGrainPermissions` at
   `query_test.go:52-66` (see Context for why it cannot be revived as written).
3. Add the table-driven test described below to
   `internal/server/database/query_test.go`. That file already has the helpers
   you need: `testWithTx(t, func(tx Tx) {...})` opens a fresh database and
   commits, and `addTestData(t, tx)` seeds accounts `id_alice` / `id_bob` and
   grain `grain123` owned by alice. It uses `testify/assert` (not `require`).
4. Check that `viewcontroller.go:34` still compiles. It will now see
   `ErrNoGrant` for accounts with no grant; leave behaviour unchanged here,
   `M0-02` fixes the semantics.
5. Run `./scripts/run-tests.sh ./internal/server/database/`.

## Tests

`TestAccountGrainPermissions` in `internal/server/database/query_test.go`,
wrapping the body in `testWithTx`. The database is in-memory by default; set
`TEST_DB_PATH` to inspect it after a failure (`openTestDB` honours it):

| Case | Setup | Expect |
|---|---|---|
| owner, no keyring entry | account A owns grain G, no attach | `ErrNoGrant` |
| single grant | attach G to B with `[true,false]` | `[true,false]` |
| union of two grants | attach G to B twice, `[true,false]` and `[false,true]` | `[true,true]` |
| different lengths | `[true]` and `[false,true,true]` | `[true,true,true]` |
| expired grant | attach, then set `sturdyRefs.expires` to the past | `ErrNoGrant` |
| other grain | attach G2 to B, ask about G | `ErrNoGrant` |
| other account | attach G to C, ask about B | `ErrNoGrant` |
| objectId set | attach, then set `objectId` non-null | `ErrNoGrant` |

Helper: `addTestData` creates `grain123` through `AddGrain`, which calls
`AttachGrain(grainID, nil)` - so alice already has one keyring entry encoding
`""`. For the "owner, no keyring entry" case, either add a second grain with a
raw `INSERT INTO grains`, or `DELETE FROM keyringEntries WHERE id = 'grain123'`
inside the test. Do not assume the table starts empty.

`Keyring.AttachGrain` cannot produce the "two grants" rows yet: `keyringEntries`
has `UNIQUE (id, accountId)` and `AttachGrain` reuses the grain ID as the entry
ID, so the second attach fails on that constraint (the upsert that fixes this
arrives in `M0-04`). Build the multi-grant cases directly: call
`tx.SaveSturdyRef` with a `userkeyring` key, then `INSERT INTO keyringEntries`
with a distinct `id`. The reference test helper does exactly this.

The union test must fail against the pre-fix implementation. Restoring only the
tautological join predicate is **not** enough to see the failure: with `Query`
and the OR loop still in place, the cross join exposes every keyring entry and
the union can still come out right. Restore the whole pre-fix body (`QueryRow`
plus the tautological join) to observe the failure, then reapply the fix.

## Definition of done

- `./scripts/run-tests.sh ./internal/server/database/` passes.
- `make build` passes (not `go build ./...`; see `00-index.md` Ground rules).
- `git diff` touches only `queries.go` and `query_test.go`.

## Pitfalls

- `AddGrain` (`queries.go:134-143`) calls `AttachGrain(grainID, nil)`, so every
  grain you create in a test already has one keyring entry with empty
  permissions. That entry counts as "a grant of zero permissions", not "no
  grant" - the union of one empty entry is `[]`, not `ErrNoGrant`. Test the
  sentinel case explicitly.
- `keyringEntries.sha256` is `BLOB` and `sturdyRefs.sha256` is the primary key;
  comparing them is the intended join. Do not join on `id`.
- Do not add `GROUP BY`/`MAX()` SQL aggregation: the union is element-wise on
  encoded strings, so it belongs in Go.
- `sturdyRefs.expires` is a Unix timestamp in an `INTEGER` column and may be
  `NULL` in theory (schema says nullable, code always writes a value). If you
  make it nullable-aware, treat `NULL` as "never expires" and say so in a
  comment.
- On a non-js host `go build ./...` fails only on `cmd/webui`, which imports
  `syscall/js`. That failure is pre-existing and unrelated: check the rest with
  `go build $(go list ./... | grep -v cmd/webui)`.
