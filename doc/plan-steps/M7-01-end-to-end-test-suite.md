# M7-01 - End-to-end test suite

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.1
Depends on: M0-05 (install e2e), M1-02, M1-03, M2-03
Blocks: M7-02
Size: 3-4 weeks

## Context

Tests exist for the database (`query_test.go`, `sturdyref_test.go`), sessions
(`session/*_test.go`), the websession handler (`handler_test.go`), and unpacking
(`unpack_test.go`). There is no test that exercises a user journey, and the
README's install bug went unnoticed for two years because of it.

`M0-05` adds the container-factory seam and the first install/create/open test.

## Goal

A single suite that runs the real server in-process (httptest + a temp
localstatedir) and walks the user journeys in the plan's exit criteria, using
the test app and, where available, real apps.

## Requirements

R1. `internal/e2e/` package with a harness:

```go
type Harness struct { Server *servermain.Server; BaseURL *url.URL; DB database.DB; Dir string }
func New(t *testing.T, opts Options) *Harness   // temp localstatedir, sqlite, session key
func (h *Harness) LoginDev(name string) *http.Client
func (h *Harness) InstallSPK(path string) string
func (h *Harness) CreateGrain(pkgID, title string) types.GrainID
func (h *Harness) OpenGrain(client *http.Client, id types.GrainID) *http.Response
```

   It must speak the real protocols: capnp over websocket for the shell API
   (`websocketcapnp` has a client) and plain HTTP for grain routes. Do not call
   internal functions where a user would go through HTTP.
R2. Journeys (one test each, all against the real stack):

1. install test-app -> create grain -> open -> `/whoami` shows identity headers
2. share link with one permission -> redeem as user B -> B sees one permission
3. revoke link -> B's next request denied
4. rename -> trash -> restore -> permanent delete
5. backup download -> restore upload -> data intact
6. restart -> new pid -> app works
7. install v2 -> update grain -> data intact
8. uninstall blocked by grain -> delete grain -> uninstall succeeds
9. anonymous visitor redeems a link
10. logout -> session rejected

R3. Each test must be independent (fresh temp dir), parallel-safe
   (`t.Parallel()` with unique ports or `httptest` handlers), and leave no
   processes behind (`t.Cleanup` kills containers).
R4. Real-app tests (EtherCalc, Davros, Wekan, ttrss) live in
   `internal/e2e/apps_test.go` and are skipped unless the `.spk` files are
   present (`TEMPEST_APPS_DIR`), because they are large and licensed
   separately. Document how to fetch them.
R5. Runtime: the whole suite under 5 minutes on a laptop with the test app;
   real-app tests may take longer and are opt-in.
R6. `make check` runs `./scripts/run-tests.sh` (unit) and a new
   `./scripts/run-e2e.sh` (this suite). Keep them separate so the fast loop
   stays fast.

## Design

The harness needs a `servermain.Server` constructor that accepts a config
struct and a DB rather than reading the environment. `newServer` is unexported;
add `servermain.NewForTest(cfg, lg, db, store)` or export `New`. Keep the
production path unchanged.

Ports: use `httptest.NewServer(srv.Handler())` and derive `BASE_URL` from its
URL. The grain routes need a host header of `ui-<id>.<root>`; use a custom
`http.Client` with a `DialContext` that always dials the test server and set
`req.Host` explicitly (no DNS needed).

## Steps

1. `servermain.NewForTest` + `Options`.
2. `internal/e2e/harness.go`.
3. The ten journey tests.
4. `scripts/run-e2e.sh`, `Makefile`.
5. `doc/develop/testing.md`.

## Definition of done

- `./scripts/run-e2e.sh` passes from a clean checkout after `make build && make test-app`.
- Each journey test fails if its feature is reverted (spot-check two).
- No leaked `tempest-sandbox-launcher` processes after the run (`pgrep` check in
  the script).

## Pitfalls

- `httptest` + subdomain routing: `req.Host` must be set on the client request,
  not the URL, or `mux` will not match.
- Sealed cookies are tied to the session key file; the harness must create one
  per temp dir, not reuse the developer's.
- Container startup is slow (~1s); do not start one per assertion.
- Real apps need `sandstorm-http-bridge` inside the bundle and a writable
  `/var`; the harness must use a real `config.Localstatedir` (a temp dir), not
  the compiled-in one. That means `config` must become injectable - a
  prerequisite refactor; do it first and keep it small.
