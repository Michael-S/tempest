# Testing

Tempest has three test layers, deliberately kept separate so the fast
developer loop stays fast.

## Unit and package tests

```sh
./scripts/run-tests.sh          # optionally: ./scripts/run-tests.sh -v -run TestX
```

`run-tests.sh` runs `go test` over `internal/server`, `internal/common`,
`internal/make`, `pkg`, `cmd/tempest`, and the CLI helpers. It skips
`internal/browser` because that package only builds for `GOOS=js`; the wasm
shell is type-checked by `make build`.

Tests that need root (namespaces, mounts, cgroups) are gated on
`TEMPEST_PRIVILEGED_TESTS=1` and the installed launcher (`make install`):

```sh
TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run Sandbox
```

Without the variable they skip with the reason, so an unprivileged checkout
always gets a green unit run.

## End-to-end journeys (`internal/e2e`)

```sh
make test-app                   # builds _build/test-app.spk
./scripts/run-e2e.sh            # optionally: ./scripts/run-e2e.sh -v -run TestJourney
```

`scripts/run-e2e.sh` runs the M7-01a core journey suite. Each test starts its
own `Harness` (`internal/e2e/harness.go`): a real `servermain.Server` built by
`NewForTest`, an `httptest` server, a temporary localstatedir, a SQLite
database and a fresh session key. Tests call `t.Parallel()` and share nothing.

The harness speaks the real protocols:

- **Shell API**: capnp over `/_capnp-api` websocket, using the session cookie
  from the real `POST /login/dev` form.
- **Grain routes**: plain HTTP to the `ui-<grain>.<root>` host, after the
  browser's `/_sandstorm-init?sandstorm-sid=...` flow sets the grain cookie.
- **Package install**: the real `_build/test-app.spk` is uploaded through
  `UserSession.installPackage`'s `ByteStream`.
- **Storage**: the database, package directory and grain sandboxes live under
  the harness's temporary root, never the configured install path.

The five M7-01a journeys are `TestJourneyInstallOpenWhoAmI`,
`TestJourneyShareLinkOnePermission`, `TestJourneyRevokeLinkDeniesB`,
`TestJourneyRenameTrashRestoreDelete` and `TestJourneyBackupRestoreDataIntact`.

### The in-process app double

A clean-checkout e2e run is unprivileged: it cannot start the real sandbox
(which needs the installed launcher and `CAP_SYS_ADMIN`), and the C launcher's
data paths are compile-time constants. The harness therefore replaces the
container seam (`Server.SetContainerFactories`) with an in-process test double
(`internal/e2e/app.go`) that implements `grain.MainView` and `WebSession`.

The double is faithful at the platform boundary:

- `GetViewInfo` declares the test app's one permission, `editor`.
- `NewSession` receives the real `UserInfo` and derives the same
  `X-Sandstorm-*` headers `sandstorm-http-bridge` would (including the
  `sha256(accountID)`-derived user id).
- `GET /whoami` returns those headers as JSON; `GET /` returns the test app's
  greeting; `PUT`/`POST /note` write a file in the grain's sandbox and
  `GET /note` reads it, so backup/restore can assert data survival.

Everything else in the journey is real. Real sandbox behaviour (privilege
drop, namespaces, cgroup limits, bridge headers from the actual bundle) stays
covered by the `TEMPEST_PRIVILEGED_TESTS` suite.

### Background and cleanup

The server's background loops are cancelled by `Server.Release`, which the
harness calls in `t.Cleanup`. `scripts/run-e2e.sh` snapshots
`tempest-sandbox-launcher` processes before the run with `pgrep` and fails if
the run leaves a new one behind. `TestHarnessCleanupLeavesNoProcesses` checks
the same after an explicit `Harness.Close`.

### Adding a journey

Create a `*_test.go` file in `internal/e2e`, call `New(t, Options{})`, and use
`LoginDev`, `InstallSPK`, `CreateGrain`, `OpenGrain`, `GrainRequest` and the
shell helpers. Keep assertions at the user-visible boundary (HTTP status/body,
capnp results) rather than reaching into server internals. `M7-01b` adds
lifecycle, visitor/logout and opt-in real-app journeys on the same harness.

`make check` runs the documentation check, the FIXME check, the unit suite and
then `scripts/run-e2e.sh` (after `make test-app`), so both layers are required
before a merge.
