# M7-01b - E2E lifecycle, identity, and real-app journeys

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.1 (part b of two; part a is `M7-01a`)
Depends on: M7-01a, M1-04, M1-08, M1-09, M2-05, M3-01
Blocks: M7-02
Size: 1-2 weeks
Status: implemented (2026-12-15); see Implementation notes.

## Context

`M7-01a` provides the in-process harness and five core journeys. The remaining
plan exit-criteria journeys cover app lifecycle, visitors, logout, and real
applications (EtherCalc, Davros, Wekan, ttrss), which are large and licensed
separately.

## Goal

The full journey matrix runs from one suite: restart, app update/uninstall,
anonymous visitor, logout, plus opt-in real-app smoke tests.

## Requirements

R1. Journeys, one test each, all against the real stack:

6. restart -> new pid -> app works (the pid is synthetic in the in-process
   double; see Implementation notes)
7. install v2 -> update grain -> data intact
8. uninstall blocked by grain -> delete grain -> uninstall succeeds
9. anonymous visitor redeems a link
10. logout -> session rejected

R2. Real-app tests (EtherCalc, Davros, Wekan, ttrss) live in
   `internal/e2e/apps_test.go` and are skipped unless the `.spk` files are
   present (`TEMPEST_APPS_DIR`), because they are large and licensed
   separately. They also need the real sandbox (see R5). Document how to fetch
   them.
R3. Runtime: the core suite stays under 3 minutes; real-app tests may take
   longer and are opt-in.
R4. Each test is independent (fresh temp dir), parallel-safe, and leaves no
   processes behind (`t.Cleanup` kills containers).
R5. Real apps need `sandstorm-http-bridge` inside the bundle and a writable
   `/var`. The C sandbox launcher resolves packages and grains from its
   compile-time `LOCALSTATEDIR`, so `M7-01a`'s injectable `config.Localstatedir`
   does not reach it: real-app tests run against the installed state
   directories (`Options{RealSandbox: true}`) and require an installed launcher
   (`make install`) plus `TEMPEST_PRIVILEGED_TESTS=1`.

## Design

Real-app tests share one helper that checks for the `.spk`, creates a grain,
opens it, and asserts a known page/response per app. Keep the assertions to a
smoke level (the app boots, serves its UI, survives a restart); deep app
behaviour belongs in the apps' own repositories.

## Steps

1. `internal/e2e/lifecycle_test.go`: journeys 6-10.
2. `internal/e2e/apps_test.go`: real-app smoke tests, env-gated.
3. `scripts/run-e2e.sh`: `-apps` flag / `TEMPEST_APPS_DIR` passthrough.
4. `doc/develop/testing.md`: how to fetch test apps.
5. `make build`.

## Tests

The journeys above are the tests. Additionally:

- `TestRealAppsSkippedWithoutSpks` (the gate is honest, not silently passing).
- `TestRestartChangesPid`.

## Definition of done

- `./scripts/run-e2e.sh` passes with the test app; `TEMPEST_APPS_DIR=...
  TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-e2e.sh -apps` passes with each real
  app present and an installed launcher.
- Each journey test fails if its feature is reverted (spot-check two).
- No leaked `tempest-sandbox-launcher` processes after either run.

## Pitfalls

- A skipped real-app test must be visible in the output; do not let a missing
  `.spk` turn into a green run with no coverage.
- Update tests need a signed v2 package; generate it with the test-app build,
  not by editing a v1 bundle.
- Logout tests must use a fresh client, or a stale cookie in the jar hides the
  revocation.

## Implementation notes

- **Journeys.** `internal/e2e/lifecycle_test.go` adds journeys 6-10:
  `TestJourneyRestartNewPid` (and `TestRestartChangesPid`),
  `TestJourneyUpdateAppDataIntact`, `TestJourneyUninstallBlockedByGrain`,
  `TestJourneyAnonymousVisitorRedeemsLink`, `TestJourneyLogoutRejectsSession`.
  Harness helpers added in `internal/e2e/harness.go`: `RestartGrain`,
  `UpdateApp`, `UninstallPackage`, `Logout`, `AnonymousClient`. The in-process
  double (`internal/e2e/app.go`) gained `GET /pid` and `GET /version` (the
  latter reads the grain's current package `appVersion` from the database).
- **Signed v2 package.** `make test-app` now also builds
  `_build/test-app-v2.spk` (`internal/make/make.go`: `buildTestSpkV2` stages
  `cmd/test-app` under `_build/test-app-v2`, rewrites `appVersion = 0` to `1`
  with `rewritePkgDefAppVersion`, and packs it with the same keyring, so it is
  the same app id and a genuine update). `scripts/run-e2e.sh` requires both
  .spk files. Unit tests: `TestRewritePkgDefAppVersion`,
  `TestTestAppV2SpkArgsReadsIncludeEnv`.
- **Restart pid (deviation 1).** The in-process double has no OS process, so
  `container.NewTestContainerWithPid` gives each instance a synthetic pid
  (monotonic counter in the harness) and the double returns it from `/pid`.
  Real OS pids remain covered by the privileged sandbox suite. To make the
  observation meaningful, the harness now caches one fake container per grain
  and the server records containers obtained from an injected factory
  (`getWebSessionWithOptions` in `server.go`, the create path in
  `external-api.go`) in `state.containers`, so restart/trash/purge/backup kill
  a fake like a real container (previously every new web session conjured a
  new fake instance).
- **Production fix exposed by journey 9.** The guest session cookie minted in
  `mintAnonymousSession` was written to `w.Header()` and then lost when the
  websocket upgrade hijacked the connection and wrote its own 101 response.
  The `/_capnp-api` handler now copies `Set-Cookie` headers from `w.Header()`
  into `ws.HTTPUpgrader.Header`, so the guest cookie (and the expired cookie
  for a rejected session) reaches the client on the handshake. The harness
  captures that 101 `Set-Cookie` in its jar; `AnonymousClient` fails if it is
  absent.
- **Real apps (deviation 2).** `internal/e2e/apps_test.go` has
  `TestRealAppEtherCalc`, `TestRealAppDavros`, `TestRealAppWekan`,
  `TestRealAppTTRSS`, each skipping with a reason naming the app and
  `doc/develop/testing.md` unless `<app>.spk` (matched case-insensitively) is
  in `TEMPEST_APPS_DIR`. They run the real sandbox, so they also require
  `TEMPEST_PRIVILEGED_TESTS=1`, the installed launcher with its file
  capabilities, and the installed state dirs: the C launcher resolves
  packages/grains from compile-time `LOCALSTATEDIR`, so R5 was corrected and
  the harness has `Options.RealSandbox` (real factories, configured dirs; DB
  and session key still temporary). The probes are smoke level: GET `/` 200
  with a non-empty body for EtherCalc/Wekan/ttrss, Depth: 1 PROPFIND `/`
  answering 200/207 for Davros; then restart and probe again. They delete the
  grain and uninstall the package afterwards. `TestRealAppsSkippedWithoutSpks`
  proves an empty/unset `TEMPEST_APPS_DIR` reports the missing file and a
  child-process run prints `--- SKIP`, never `--- PASS`.
- **`-apps` script mode.** `scripts/run-e2e.sh -apps` requires
  `TEMPEST_APPS_DIR`, `TEMPEST_PRIVILEGED_TESTS=1` and all four .spk files,
  runs only the four tests with `-v`, and sets `TEMPEST_APPS_REQUIRED=1` so a
  missing launcher/layout fails instead of skipping (`requireRealSandbox`).
  A plain core run still lists the real-app tests; they skip.
- **Docs.** `doc/develop/testing.md` documents the new journeys, `/pid` and
  `/version`, the `-apps` flow and how to fetch the four packages from the
  Sandstorm App Market; `doc/develop/api-compat.md` notes the opt-in smoke
  tests (not run here).
- **Verification.** `make build`, `./scripts/run-tests.sh -count=1` (all
  packages pass except the pre-existing intermittent `TestConnectProxiesBytes`
  TempDir-cleanup flake in `internal/server/main`, unrelated to these files),
  `./scripts/run-e2e.sh` (66 s, no leaked processes), `scripts/doc-check.sh`
  and `scripts/check-fixmes.sh` pass. RED spot-checks: making
  `uiViewControllerImpl.Restart` a no-op failed `TestJourneyRestartNewPid`
  ("restart must start a fresh container instance"); disabling the grain-count
  guard in both `uninstallPackage` and `database.DeletePackage` failed
  `TestJourneyUninstallBlockedByGrain`. The real-app tests were not run here
  (no real app .spk files, unprivileged host with unwritable installed state
  dirs); `./scripts/run-e2e.sh -apps` was checked to fail loudly without
  `TEMPEST_APPS_DIR` and with a populated directory but no usable sandbox.
  No database schema change, so no importer mapping.
