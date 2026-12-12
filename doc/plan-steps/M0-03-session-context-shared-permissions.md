# M0-03 - SessionContext.getSharedPermissions

Milestone: M0 - Correctness and security foundation
Plan item: M0.3
Depends on: M0-02
Blocks: M4-02a
Size: half a day
Status: implemented. Line references in **Context** describe the tree before
this step; the **Implementation notes** section at the end records post-step
line numbers and deviations. `subscribe` remains `Unimplemented` by design and
is carried by `M4-02b`.

## Context

`internal/server/main/session-context.go` is 46 lines of stubs:

```go
type sessionCtxImpl struct{}
func (sessionCtxImpl) GetSharedPermissions(context.Context, grain.SessionContext_getSharedPermissions) error {
    return exc.New(exc.Unimplemented, "sessionCtxImpl", "TODO")
}
```

`server.go:339` constructs it with no arguments:
`sessCtx := grain.SessionContext_ServerToClient(sessionCtxImpl{})`.

The schema (`capnp/grain.capnp:454-467`) says:

```capnp
getSharedPermissions @0 () -> (var :Util.Getter(Identity.PermissionSet));
# Returns an observer on the permissions held by the user of this session.
# This observer can be persisted beyond the end of the session.
```

`Util.Getter(T)` (`capnp/util.capnp:169`) has `get @0 () -> (value :T)` and
`subscribe @1 (setter :Setter) -> (handle :Handle)`.

Apps call this to detect permission loss and self-revoke (e.g. a shared
document that should stop accepting edits when the grant is revoked). Right now
they get an exception and many treat that as fatal.

## Goal

`getSharedPermissions` returns a Getter whose `get()` yields exactly the
permission set the session was created with. `subscribe` may return an
`Unimplemented` exception for now, but must not be silently wrong.

## Requirements

R1. `sessionCtxImpl` carries the resolved permission set:
   `type sessionCtxImpl struct{ perms []bool }`.
R2. `GetSharedPermissions` allocates a `Util.Getter` server that returns
   `perms` as an `Identity.PermissionSet` (`List(Bool)`).
R3. `get()` must copy into the caller's message segment; do not return a
   pointer into another message.
R4. `subscribe()` returns `exc.New(exc.Unimplemented, "SessionContext.getSharedPermissions.subscribe", "...")`
   with a message that says live updates are not implemented yet. Do not return
   a handle that never fires silently - a subscriber that waits forever is worse
   than a clear error.
R5. `server.go` passes the same `[]bool` it used for `UserInfo.permissions`
   into `sessionCtxImpl`. One source of truth; do not recompute.
R6. Other `SessionContext` methods stay `Unimplemented` (they are `M4-02`).

## Design

```go
type sessionCtxImpl struct{ perms []bool }

func (c sessionCtxImpl) GetSharedPermissions(ctx context.Context, p grain.SessionContext_getSharedPermissions) error {
    res, err := p.AllocResults()
    if err != nil { return err }
    return res.SetVar(utilcp.Getter_ServerToClient(permsGetter{perms: c.perms}))
}
```

`Getter` is **not** generic in the generated Go: `type Getter capnp.Client`
(`capnp/util/util.capnp.go:2672`), so there is no
`Identity_PermissionSet` specialisation to look for. The value is passed as a
`capnp.Ptr` through `Getter_get_Results.SetValue(v capnp.Ptr)`. Build a bool
list in the results message:

```go
type permsGetter struct{ perms []bool }

func (g permsGetter) Get(ctx context.Context, p utilcp.Getter_get) error {
    res, err := p.AllocResults()
    if err != nil { return err }
    lst, err := capnp.NewBitList(res.Segment(), int32(len(g.perms)))
    if err != nil { return err }
    for i, b := range g.perms { lst.Set(i, b) }
    return res.SetValue(lst.ToPtr())
}

func (permsGetter) Subscribe(context.Context, utilcp.Getter_subscribe) error {
    return exc.New(exc.Unimplemented, "SessionContext.getSharedPermissions.subscribe", "live updates not implemented")
}

func (permsGetter) Shutdown() {}
```

`pkg/exp/util/assign/getter.go` is a working implementation of this exact
interface (`fixedGetter` with `Get`/`Subscribe`/`Shutdown`) - copy its shape. If
you only need a static value and already have it encoded in a message,
`assign.FixedGetter(ptr)` (used at `external-api.go:123`) is an alternative; it
takes ownership of the pointer's message, so it does not fit a per-session slice
without building a message first.

## Steps

1. Add `perms []bool` to `sessionCtxImpl`; implement `GetSharedPermissions`.
2. Add the getter server (same file is fine; keep it under ~60 lines).
3. In `server.go:339`, construct `sessionCtxImpl{perms: resolvedPerms}` from the
   `resolvePermissions` result computed in `M0-02`.
4. `make build`.

## Tests

`internal/server/main/session_context_test.go` (new):

- `TestGetSharedPermissionsRoundTrip`: create `sessionCtxImpl{perms: []bool{true,false,true}}`,
  call the client stub's `GetSharedPermissions`, then `get()` on the returned
  Getter; assert `[true,false,true]`.
- `TestGetSharedPermissionsEmpty`: zero permissions -> empty list, no error.
- `TestGetSharedPermissionsSubscribeUnimplemented`: assert the exception type is
  `exc.Unimplemented`.

No transport is needed: `pkg/exp/websession/handler_test.go:79` calls
`websession.WebSession_ServerToClient(impl)` and then invokes methods on the
returned client directly (an in-process client). Do the same with
`grain.SessionContext_ServerToClient(sessionCtxImpl{...})`.

## Definition of done

- `./scripts/run-tests.sh ./internal/server/main/` passes.
- `make build` passes. (`go build ./...` cannot pass in this tree: `cmd/webui`
  needs `GOOS=js` and `pkg/exp/spk` needs `unix`; see `00-index.md` Ground
  rules.)
- Proof that the app-visible value equals the grant for a shared grain:
  `TestGetWebSessionContextMatchesPermissions` in `server_test.go` does this
  without a sandbox (fake container, grant of `[true,false]`, then queries
  `SessionContext.getSharedPermissions` on the capability `newSession`
  received). A temporary debug log is only needed if that test is skipped.

## Pitfalls

- `Identity.PermissionSet` is `List(Bool)`, which go-capnp represents as a
  **`capnp.BitList`**, not a struct and not `BoolList`. There is no `NewValue`
  helper on the results: allocate with `capnp.NewBitList(res.Segment(), n)` (an
  `int32` length), set bits with `lst.Set(i, bool)`, and pass `lst.ToPtr()` to
  `SetValue`. `UserInfo.NewPermissions(n)` (`capnp/identity/identity.capnp.go:755`)
  is the same call, and is what `server.go` already uses.
- The list must live in the results message (`res.Segment()`), not in the
  session's own message, or the pointer dangles after the call returns.
- The Getter is returned through `AllocResults().SetVar(...)`. The field is
  named `var` in the schema, which generates a Go method `SetVar`.
- Do not cache the Getter across sessions; it is per-`SessionContext`, and a
  session's permissions are immutable for its lifetime (the key in `M0-02`
  guarantees a new session after a change).
- `subscribe` returning Unimplemented is acceptable for release 1 but must be
  listed in `M4-02` as follow-up work so it is not forgotten.

## Implementation notes

- `internal/server/main/session-context.go`: `sessionCtxImpl` now carries
  `perms []bool`; `GetSharedPermissions` (line ~21) allocates `permsGetter`
  (line ~66) with a copy of the slice, and `permsGetter.Get` (line ~70) builds
  a `capnp.BitList` in the results segment. `Subscribe` returns
  `exc.Unimplemented` with prefix
  `SessionContext.getSharedPermissions.subscribe`; `Shutdown` is a no-op.
- `internal/server/main/server.go:411`: `sessionCtx` is constructed **after**
  the permissions transaction commits, from the same `permissions` slice passed
  to `userInfo.NewPermissions` (R5). It previously sat at the top of the thunk,
  before `resolvePermissions` ran, so it had to move down; nothing else in the
  thunk depends on its position. The client is created once per cached grain
  session, so the value stays consistent with the session cache key that
  `M0-02` added.
- Tests: `internal/server/main/session_context_test.go` (new) has
  `TestGetSharedPermissionsRoundTrip`, `TestGetSharedPermissionsEmpty`, and
  `TestGetSharedPermissionsSubscribeUnimplemented`. `server_test.go` gained
  `TestGetWebSessionContextMatchesPermissions` (the automated form of the
  manual Definition-of-done check) and `fakeMainView` now records the
  `SessionContext` capability from `newSession`'s params.
- Deviation (none material): `permsGetter` lives in `session-context.go`
  rather than its own file; it is ~40 lines including comments.
- `go build ./...` does not pass in this repository for any single `GOOS`
  (`cmd/webui` is js-only, `pkg/exp/spk` is unix-only). `make build` builds both
  and is the correct check; recorded in `00-index.md` Ground rules.
- No database schema change, so no legacy import mapping applies.
