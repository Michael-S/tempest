# M7-01b - E2E lifecycle, identity, and real-app journeys

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.1 (part b of two; part a is `M7-01a`)
Depends on: M7-01a, M1-04, M1-08, M1-09, M2-05, M3-01
Blocks: M7-02
Size: 1-2 weeks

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

6. restart -> new pid -> app works
7. install v2 -> update grain -> data intact
8. uninstall blocked by grain -> delete grain -> uninstall succeeds
9. anonymous visitor redeems a link
10. logout -> session rejected

R2. Real-app tests (EtherCalc, Davros, Wekan, ttrss) live in
   `internal/e2e/apps_test.go` and are skipped unless the `.spk` files are
   present (`TEMPEST_APPS_DIR`), because they are large and licensed
   separately. Document how to fetch them.
R3. Runtime: the core suite stays under 3 minutes; real-app tests may take
   longer and are opt-in.
R4. Each test is independent (fresh temp dir), parallel-safe, and leaves no
   processes behind (`t.Cleanup` kills containers).
R5. Real apps need `sandstorm-http-bridge` inside the bundle and a writable
   `/var`; use `M7-01a`'s injectable `config.Localstatedir`.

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

- `./scripts/run-e2e.sh` passes with the test app; `TEMPEST_APPS_DIR=... ./scripts/run-e2e.sh -apps` passes with each real app present.
- Each journey test fails if its feature is reverted (spot-check two).
- No leaked `tempest-sandbox-launcher` processes after either run.

## Pitfalls

- A skipped real-app test must be visible in the output; do not let a missing
  `.spk` turn into a green run with no coverage.
- Update tests need a signed v2 package; generate it with the test-app build,
  not by editing a v1 bundle.
- Logout tests must use a fresh client, or a stale cookie in the jar hides the
  revocation.
