# Testing

Tempest's tests are layered, deliberately kept separate so the fast
developer loop stays fast.

## Unit and package tests

```sh
./scripts/run-tests.sh          # optionally: ./scripts/run-tests.sh -v -run TestX
```

`run-tests.sh` runs `go test` over `internal/server`, `internal/common`,
`internal/make`, `internal/browser/intl`, `pkg`, `cmd/tempest`, and the CLI
helpers. It skips the rest of `internal/browser` because those packages only
build for `GOOS=js`; the shell's pure-logic tests run under Node via
`scripts/run-wasm-tests.sh` (below), and `make build` type-checks the whole
wasm shell.

Tests that need root (namespaces, mounts, cgroups) are gated on
`TEMPEST_PRIVILEGED_TESTS=1` and the installed launcher (`make install`):

```sh
TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run Sandbox
```

Without the variable they skip with the reason, so an unprivileged checkout
always gets a green unit run.

## Wasm shell tests

```sh
./scripts/run-wasm-tests.sh     # optionally: ./scripts/run-wasm-tests.sh -v -run TestValidTabID
```

The shell (`internal/browser/main`) and its entry point (`cmd/webui`) only build
for `GOOS=js GOARCH=wasm`, so the host `run-tests.sh` suite cannot include them.
`run-wasm-tests.sh` runs `GOOS=js GOARCH=wasm go test` with Go's wasm exec
wrapper (`$(go env GOROOT)/lib/wasm/go_js_wasm_exec`, or `misc/wasm` on older
Go) under Node. Node and the wrapper are required: the script exits 2 with the
missing dependency named on a local machine and exits 1 when `CI` is set, so a
CI runner cannot silently skip the suite. `make check` runs it too.

The wasm tests cover pure shell logic only (`validTabID`, permission-set
helpers, market filtering, path-prefix/URL helpers, and similar table tests),
with a smoke test in `cmd/webui`. Browser/DOM behavior (rendering, clicks,
modals, localStorage, websockets) is not covered by unit tests; it stays
covered by manual checks and the e2e journeys; the persisted-tab state machine
is host-tested in `internal/common/tabstate`.

## JavaScript shell tests

```sh
./scripts/run-js-tests.sh       # optionally: ./scripts/run-js-tests.sh --test-name-pattern=...
```

The JavaScript shell (`internal/server/embed/shell`) uses Node's built-in test
runner (`node --test`) with a small in-repo DOM stub
(`internal/server/embed/jstest/dom_stub.js`); there are no npm dependencies, no
install step and no bundler. `scripts/run-js-tests.sh` requires `node`, exits 2
locally and 1 under `CI` when it is missing, and `make check` runs it next to
`run-wasm-tests.sh`. The wasm shell suite still exists until the migration
removes it.

The server-side shell bridge (`/shell/api/`, `internal/server/main/shell_bridge*.go`)
is covered by ordinary host Go tests in `internal/server/main`: they exercise
bootstrap, session and CSRF handling through the real `server.Handler()`. The
browser-side JSON usage is covered by the JS tests introduced in later steps.
The bridge endpoints and DTO shapes are documented in
[Shell bridge API](shell-bridge.md).

## Coverage

```sh
./scripts/coverage.sh                       # runs the host suite and checks the baseline
./scripts/coverage.sh --check-file _build/coverage.out
./scripts/coverage.sh --update-baseline     # raise the committed floor
```

`coverage.sh` measures statement coverage over the same host package list as
`run-tests.sh` (no `internal/e2e`, no wasm packages) with
`-covermode=atomic -coverprofile=_build/coverage.out`, prints the total computed
by `go tool cover -func`, and compares it with the committed baseline in
`scripts/coverage-baseline.txt` (one percentage number plus comments). A run
fails when the total is more than 1.0 percentage point below the baseline; set
`COVERAGE_SLACK` to override that tolerance locally. An increase is reported
but does not rewrite the baseline: run `./scripts/coverage.sh --update-baseline`
and commit the new value when raising the floor. `--check-file PATH` measures
an existing profile instead of running the tests again, which is how CI reuses
the profile produced by `run-tests.sh`. CI uploads the profile as the
`coverage` workflow artifact (hosted CI is postponed; run `make check`
locally).

## End-to-end journeys (`internal/e2e`)

```sh
make test-app                   # builds _build/test-app.spk and _build/test-app-v2.spk
./scripts/run-e2e.sh            # optionally: ./scripts/run-e2e.sh -v -run TestJourney
```

`scripts/run-e2e.sh` runs the core journey suite (`M7-01a` and `M7-01b`). Each
test starts its own `Harness` (`internal/e2e/harness.go`): a real
`servermain.Server` built by `NewForTest`, an `httptest` server, a temporary
localstatedir, a SQLite database and a fresh session key. Tests call
`t.Parallel()` and share nothing.

The harness speaks the real protocols:

- **Shell API**: capnp over `/_capnp-api` websocket, using the session cookie
  from the real `POST /login/dev` form.
- **Grain routes**: plain HTTP to the `ui-<grain>.<root>` host, after the
  browser's `/_sandstorm-init?sandstorm-sid=...` flow sets the grain cookie.
- **Package install**: the real `_build/test-app.spk` is uploaded through
  `UserSession.installPackage`'s `ByteStream`.
- **Storage**: the database, package directory and grain sandboxes live under
  the harness's temporary root, never the configured install path.

The five `M7-01a` journeys are `TestJourneyInstallOpenWhoAmI`,
`TestJourneyShareLinkOnePermission`, `TestJourneyRevokeLinkDeniesB`,
`TestJourneyRenameTrashRestoreDelete` and `TestJourneyBackupRestoreDataIntact`.
The five `M7-01b` lifecycle journeys are `TestJourneyRestartNewPid`
(restart -> new pid -> app works; plus `TestRestartChangesPid`),
`TestJourneyUpdateAppDataIntact` (install v2 -> `updateApp` -> data intact; the
v2 package is `_build/test-app-v2.spk`, built by `make test-app` with the same
keyring and `appVersion = 1`), `TestJourneyUninstallBlockedByGrain`
(uninstall refused -> delete grain -> uninstall succeeds),
`TestJourneyAnonymousVisitorRedeemsLink` (guest identity redeems a link and
reaches the app) and `TestJourneyLogoutRejectsSession` (logout -> replaying the
old cookie is rejected).

`M7-01b` also added `TestRealAppsSkippedWithoutSpks`, which proves the opt-in
real-app gate reports a visible SKIP (not a pass) when no packages are
present.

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
- `GET /pid` returns the container instance's **synthetic** pid (a monotonic
  counter per harness; there is no OS process behind the double), so a restart
  is observable as a changed pid. Real OS pids stay covered by the privileged
  sandbox suite.
- `GET /version` reads the grain's current package `appVersion` from the
  database, so the update journey observes the package switch.

Everything else in the journey is real. Real sandbox behaviour (privilege
drop, namespaces, cgroup limits, bridge headers from the actual bundle) stays
covered by the `TEMPEST_PRIVILEGED_TESTS` suite.

### Background and cleanup

The server's background loops are cancelled by `Server.Release`, which the
harness calls in `t.Cleanup`. `scripts/run-e2e.sh` snapshots
`tempest-sandbox-launcher` processes before the run with `pgrep` and fails if
the run leaves a new one behind. `TestHarnessCleanupLeavesNoProcesses` checks
the same after an explicit `Harness.Close`.

### Real-app smoke tests (opt-in)

`internal/e2e/apps_test.go` drives the real EtherCalc, Davros, Wekan and ttrss
packages: install the `.spk`, create a grain, open it, probe a known response,
restart the grain and probe again. They are smoke tests (the app boots, serves
its UI, survives a restart); deep app behaviour belongs in the apps' own
repositories.

They only run in the **real sandbox**, which needs the installed layout
(`make install` puts `tempest-sandbox-launcher` in place with its file
capabilities and creates `sandstorm/mnt`) and `TEMPEST_PRIVILEGED_TESTS=1`.
Because the C launcher resolves packages and grains from its compile-time
`LOCALSTATEDIR`, these tests run against the installed state directories
(`Options{RealSandbox: true}`), not a temp localstatedir; the database and
session key are still temporary. They delete the grain and uninstall the
package when they finish.

Fetch the packages from the Sandstorm App Market (<https://apps.sandstorm.org/>):
open each app's page and use its **Download SPK** button (or copy the `url=`
target of its install link, which is an `app-index.sandstorm.io/packages/<id>`
URL; rename the download to end in `.spk`). Put them in one directory with
these names (matched case-insensitively):

- `ethercalc.spk`
- `davros.spk`
- `wekan.spk`
- `ttrss.spk`

Then run:

```sh
TEMPEST_APPS_DIR=/path/to/spks TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-e2e.sh -apps
```

`-apps` runs only the four real-app tests with `-v` so each SKIP is visible,
and it exits with an error if `TEMPEST_APPS_DIR` is unset, any of the four
packages is missing, or `TEMPEST_PRIVILEGED_TESTS` is not `1`; it also sets
`TEMPEST_APPS_REQUIRED=1`, which turns a missing sandbox install into a test
failure instead of a skip. A missing package or unavailable sandbox can never
turn into an all-skipped green run. Without `-apps` the core suite still lists
the real-app tests, and they skip with the reason.

### Packaging documentation test

`doc/develop/packaging.md` has a from-scratch walkthrough that is executed by
`TestDocsPackagingWalkthrough` in `internal/e2e`: it extracts the walkthrough's
Go program and shell block from the page, runs the real `spk init`/`spk pack`/
`spk verify` commands in a temporary app directory (with an isolated `HOME` so
the developer keyring is not touched), installs the resulting `.spk` through the
shell's `installPackage` API, creates a grain and opens it. The test runs in
`scripts/run-e2e.sh`; it skips with remediation when `spk`, `capnp` or `go` is
not on `PATH` (on a host without a Sandstorm install, set `SANDSTORM_INCLUDE` as
described in [Packaging apps](packaging.md)). The app execution is the
in-process double shared by the core journeys; the real sandbox stays in the
privileged suite.

### Adding a journey

Create a `*_test.go` file in `internal/e2e`, call `New(t, Options{})`, and use
`LoginDev`, `InstallSPK`, `CreateGrain`, `OpenGrain`, `GrainRequest`,
`AnonymousClient`, `Logout`, `RestartGrain`, `UpdateApp`, `UninstallPackage`
and the shell helpers. Keep assertions at the user-visible boundary (HTTP
status/body, capnp results) rather than reaching into server internals.

`make check` runs the documentation check, the FIXME check, the unit suite, the
wasm shell tests and then `scripts/run-e2e.sh` (after `make test-app`), so all
layers are required before a merge.

## Continuous integration

Hosted CI is currently **postponed**: the GitHub Actions workflows were removed
from the repository. When restored, they are planned to run the unit suite,
coverage gate, wasm shell tests and lint on every pull request, the privileged
sandbox suite on a self-hosted VM runner, and the real-app smoke tests nightly;
see [Continuous integration](ci.md) for the planned workflow contents, the
runner's kernel requirements and setup, the fail-on-skip gate, the coverage
artifact, and the failure artifacts. Until then, run the same checks locally
(`make check`, `./scripts/ci-lint.sh`, and the privileged/e2e scripts).
