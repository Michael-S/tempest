# M0-05 - Visitor/user distinction in the UI, and an install end-to-end test

Milestone: M0 - Correctness and security foundation
Plan item: M0.5
Depends on: M0-02
Blocks: M1-06, M1-07, M2-01, M7-01a
Size: 2-3 days
Status: implemented (2026-12-11); see Implementation notes.

## Context

The README reports `external.capnp:UserSession.installPackage: call on null client`
when installing apps through the web UI. This is not a capnp regression.

- `internal/server/main/external-api.go:41-69` (`GetSessions`) always sets
  `results.SetVisitor(...)`, but sets `results.SetUser(...)` only when
  `role.Encompasses(types.RoleUser)`.
- `internal/server/database/queries.go:327-354` (`CredentialAccount`) creates
  every unknown credential's account with `Role: types.RoleVisitor`.
- `internal/browser/main/main.go:106-107` stores both capabilities
  unconditionally:
  `Visitor: res.Visitor().AddRef(), User: res.User().AddRef()` - and
  `res.User()` is a null client for a visitor.
- `internal/browser/main/message.go:224` then calls
  `sess.User.ListPackages(...)`, which fails with "call on null client".
- `message.go:272-279` (`InstallPackage`) does the same for
  `userSess = login.User.AddRef()`.

So a freshly dev-logged-in account is a visitor, correctly has no install
rights, and the UI reports a capnp internal error instead of "your account
cannot install apps". `tempest-make-user --type dev --id X --role user` avoids
it, which is why it looked intermittent.

There is also no end-to-end test for install -> create -> open, so nothing
catches this class of bug.

Secondary defect in the same path: `installStream.install`
(`internal/server/main/install-app.go:50-88`) does `INSERT INTO packages` via
`AddPackage`; reinstalling the same package fails on the primary key, and the
error path leaves the unpacked temp directory behind (`// TODO: delete
temporary files`).

## Goal

The shell never calls a null capability. A visitor sees a clear, typed
"insufficient role" message where install/create would be. A test installs a
real `.spk`, creates a grain, opens a session and asserts the app was reached -
without needing root, by injecting a fake container.

## Requirements

R1. `GetSessions` sets both capabilities whenever the role encompasses visitor
   (always true for any known account) and additionally sets an admin session
   when `role.Encompasses(types.RoleAdmin)`. `UserSession` stays absent for
   visitors; that is correct.
R2. The browser model records `Sessions{Visitor, User, Admin}` plus
   `HasUser bool`/`HasAdmin bool` derived from `capnp.Client.IsValid()`. Never
   call a capability that is not valid.
R3. `InstallPackage`, `ListPackages`, `Create` and anything else gated on
   `UserSession` check `HasUser` first and surface
   `errors.New("your account is a visitor; ask an admin to grant the user role")`
   as a normal UI error. `InstallPackage` in the shell (`message.go:272`) is the
   one that produces the README error.
R4. `AddPackage` becomes idempotent: `INSERT ... ON CONFLICT(id) DO NOTHING`,
   and the install stream then reports the existing package instead of failing.
   Reinstalling an already-installed package must succeed.
R5. `installStream.install` removes the unpacked directory on every error path
   (`defer` a cleanup that is skipped on success).
R6. Introduce a container factory seam so tests can avoid the sandbox:
   `type containerFactory func(ctx context.Context, lg *slog.Logger, db database.DB, grainID types.GrainID) (container.Container, error)`
   stored in `serverState` (default: `ContainerSet.Get`). `getWebSession` and
   `pkgController.Create` go through it. Production behaviour unchanged.
R7. New end-to-end test `internal/server/main/install_e2e_test.go` that:
   installs `_build/test-app.spk` through `installStream`, asserts a `packages`
   row with `ready = true`, creates a grain via `pkgController.Create` with the
   fake factory, then calls `getWebSession` and asserts the fake container's
   `MainView.NewSession` was invoked with a valid `WebSession` returned.
   Skip with `t.Skip` if `_build/test-app.spk` is missing, printing
   `run make test-app`.
R8. CI/`make check` runs `make test-app` before the test suite. Add it to the
   `check` target in `Makefile`.

## Design

Factory seam:

```go
type serverState struct {
    grainSessions map[grainSessionKey]grainSession
    containers    ContainerSet
    newContainer  containerFactory   // NEW
}
```

`newServer` sets `newContainer: func(...) { return state.containers.Get(...) }`
- but careful: `newServer` cannot close over a state it is constructing. Set it
in `newServer` to `nil` and resolve in `getWebSession`/`Create`:

```go
newContainer := state.newContainer
if newContainer == nil { newContainer = state.containers.Get }
```

Tests then set `srv.state.With(func(st *serverState){ st.newContainer = fake })`.

Fake container for the test: a `container.Container` whose `Bootstrap` is a
`capnp.Client` exported from a `grain.MainView_ServerToClient(fakeMainView{})`
that implements `GetViewInfo` (returning one permission) and `NewSession`
(recording the params and returning a `websession.WebSession` backed by a
trivial `websession.WebSession_ServerToClient`). `pkg/exp/websession/handler_test.go`
already constructs a fake `WebSession`; copy that shape.

UI changes: `Sessions` in `internal/browser/main/model.go:43-46` becomes

```go
type Sessions struct {
    Visitor external.VisitorSession
    User    external.UserSession
    Admin   external.AdminSession   // added in M3-09; until then omit
}
func (s Sessions) HasUser() bool { return capnp.Client(s.User).IsValid() }
```

## Steps

1. `internal/server/main/external-api.go`: restructure `GetSessions` (R1).
2. `internal/browser/main/main.go`: store sessions with validity; drop the
   unconditional `AddRef` of an invalid client (a null client's `AddRef` is
   legal but pointless - guard anyway).
3. `internal/browser/main/message.go`: guard `InstallPackage`/`ListPackages`;
   add the visitor error message.
4. `internal/browser/main/view.go`: render the error text and hide the
   install/create controls when `!HasUser()`.
5. `internal/server/database/queries.go`: `AddPackage` idempotent.
6. `internal/server/main/install-app.go`: cleanup on error; handle "already
   installed" by returning the existing package.
7. `internal/server/main/server.go` + `containerset.go`: factory seam.
8. `internal/server/main/install_e2e_test.go`: the test.
9. `Makefile`: `check: all test-app` (keep `all` first).
10. `make build`.

## Tests

- `TestGetSessionsVisitorHasNoUserCap` - visitor: `Visitor` valid, `User`
  invalid.
- `TestGetSessionsUserHasBoth` - user: both valid.
- `TestInstallPackageTwice` - second install returns the same package id and
  no error.
- `TestInstallStreamCleansUpOnError` - feed garbage bytes; assert no
  `unpack-spk-*` directory remains under `config.TempDir`.
- `TestInstallCreateOpenE2E` - R7.
- `TestCreateGrainAsVisitorFails` - `pkgController.Create` with a visitor
  credential returns a permission error, not a panic.

## Definition of done

- `make test-app && ./scripts/run-tests.sh` passes.
- `make build` passes (this is the only type-check for the wasm UI).
- Manual: log in as a dev account that is a visitor; the Apps page says the
  account lacks the user role instead of showing a capnp error. Then
  `tempest-make-user --type dev --id X --role user`, restart, and install
  succeeds.

## Pitfalls

- `capnp.Client` zero value is a null client; `IsValid()` is the check. Do not
  compare to `nil`.
- `GetSessions` calls `p.Go()` then `AllocResults()`; the existing stray
  `p.Go()` at line 48 is harmless but confusing - keep the call once, after
  `AllocResults`, as the other methods do.
- The wasm UI cannot be unit-tested by `go test`; `make build` is the gate.
- `installStream.GetPackage` blocks on `s.ready`; if `install` fails it never
  closes `ready` and `GetPackage` hangs until the context is cancelled. R5
  should also `close(s.ready)` (with a stored error) or select on a `done`
  channel so the caller sees the error rather than a hang.
- Do not "fix" this by auto-promoting new accounts to `user`. That would make
  every email login able to install apps - the opposite of Sandstorm's model.

## Implementation notes

- R1: `externalApiImpl.GetSessions` (`external-api.go:39`) always sets
  `Visitor` and sets `User` only when `role.Encompasses(types.RoleUser)`.
  At the time of this step the admin session was absent;
  `M3-09` has since added `Sessions.admin @4` and set it for admins, and
  removed the `TODO(M3-09)`.
- R2/R3: `Sessions` gained `HasUser()` (validity check on the `User` client,
  `model.go:54`) and `Model.HasUser()` (`model.go:59`). The shell
  (`main.go:100`) only `AddRef`s capabilities that are valid; `NewAppPkgFile`
  (`message.go:307`) and the login handler refuse to call `ListPackages` /
  `InstallPackage` without a user session and surface
  `ErrVisitorCannotInstall` (`message.go:236`) as a normal `NewError`. The
  Apps page (`view.go:201`) replaces the install control with the role notice
  when `!HasUser()`.
- R4: `AddPackage` (`queries.go:29`) is `INSERT ... ON CONFLICT(id) DO
  NOTHING`, and the install stream reports the stored row via the new
  `PackageByID` (`queries.go:58`). Reinstall keeps the existing package
  directory and only re-runs `ReadyPackage`.
- R5: `spk.Unpack` (`unpack.go:54`) now removes its scratch tree on every
  error path (and the `tmp/` scratch on success); `installStream.install`
  (`install-app.go:71`) removes the unpacked directory and its parent on
  every path. On failure it records `s.installErr` and closes `ready`, so
  `GetPackage` returns the error instead of hanging.
- R6: `serverState` gained `newContainer containerFactory` and
  `startContainer containerStarter` (`server.go:65-95`); nil means "use the
  sandbox". `getWebSession` resolves `newContainer` and `Create` resolves
  `startContainer`, defaulting to `ContainerSet.Get`/`Start`
  (`containerset.go:50`, which now owns the spawn-and-register logic).
  A second seam was needed because `Create` must pass the init-grain launch
  command while `Get` passes the continue-grain command; the spec's single
  factory signature cannot carry those args.
- Install/Create paths use package-level `tempDir`/`packagesDir`/`grainsDir`
  (`install-app.go:22`) initialised from `config`, so tests can redirect them
  to `t.TempDir()` without root. Production behaviour is unchanged.
- R7/R8: `install_e2e_test.go` adds `TestGetSessionsVisitorHasNoUserCap`,
  `TestGetSessionsUserHasBoth`, `TestInstallPackageTwice`,
  `TestInstallStreamCleansUpOnError`, `TestInstallCreateOpenE2E` and
  `TestCreateGrainAsVisitorFails`. `Create` now checks the credential role and
  returns `ErrInsufficientRole` (`permissions.go:16`) for visitors.
  `Makefile` `check` depends on `all test-app`.
- `make test-app` needs Sandstorm's `spk` tool, which resolves
  `usr/include/sandstorm/package.capnp` and the bridge binaries relative to
  its own `bin/` directory. It is not on `PATH` in every dev environment;
  install/bundle `spk` before running `make check`.
- The manual DoD (log in as a dev visitor, see the notice, promote with
  `tempest-make-user`, restart, install) was not run here because it needs a
  privileged `make dev`; `TestGetSessionsVisitorHasNoUserCap` and
  `TestInstallCreateOpenE2E` cover the same paths in-process.
