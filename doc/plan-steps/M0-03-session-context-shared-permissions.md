# M0-03 - SessionContext.getSharedPermissions

Milestone: M0 - Correctness and security foundation
Plan item: M0.3
Depends on: M0-02
Blocks: M4-02
Size: half a day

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
    return res.SetVar(grain... /* Util.Getter(PermissionSet) */)
}
```

The concrete type is `utilcp.Getter` specialised on `Identity.PermissionSet`.
Generate it with a small server type in `internal/server/main/permissions-getter.go`:

```go
type permsGetter struct{ perms []bool }

func (g permsGetter) Get(ctx context.Context, p utilcp.Getter_get) error {
    res, err := p.AllocResults()
    if err != nil { return err }
    value, err := res.NewValue(int32(len(g.perms)))
    if err != nil { return err }
    for i, b := range g.perms { value.Set(i, b) }
    return nil
}
```

Register with the generic server helper for the specialised type (the generated
package provides `utilcp.Getter_ServerToClient`; check the generated signature
for `Identity_PermissionSet` specialisation and follow what
`capnp/external.capnp.go` does for `Keyring`).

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

Use `capnp.Client` directly with a `rpc.NewConn` over `net.Pipe()` if the
generated client requires a transport; `pkg/exp/websession/handler_test.go`
shows the local-call pattern used in this repo.

## Definition of done

- `./scripts/run-tests.sh ./internal/server/main/` passes.
- `go build ./...` passes.
- A temporary debug log proves the app-visible value equals the grant for a
  shared grain; remove the log before commit.

## Pitfalls

- `Identity.PermissionSet` is `List(Bool)`, not a struct. `NewValue(n)` takes an
  `int32` length.
- The Getter is returned through `AllocResults().SetVar(...)`. The field is
  named `var` in the schema, which generates a Go method `SetVar`.
- Do not cache the Getter across sessions; it is per-`SessionContext`, and a
  session's permissions are immutable for its lifetime (the key in `M0-02`
  guarantees a new session after a change).
- `subscribe` returning Unimplemented is acceptable for release 1 but must be
  listed in `M4-02` as follow-up work so it is not forgotten.
