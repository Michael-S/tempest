# M7-01a - E2E harness and core journeys

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.1 (part a of two; part b is `M7-01b`)
Depends on: M0-05 (install e2e), M1-02a/b, M1-03a/b, M2-03
Blocks: M7-01b
Size: 2 weeks

## Context

Tests exist for the database (`query_test.go`, `sturdyref_test.go`), sessions
(`session/*_test.go`), the websession handler (`handler_test.go`), and unpacking
(`unpack_test.go`). There is no test that exercises a user journey, and the
README's install bug went unnoticed for two years because of it.

`M0-05` adds the container-factory seam and the first install/create/open test.

Journey 5's endpoints exist as of `M1-03b`: `GET /grain/{id}/backup` streams a
zip (`metadata` + `var/`) and `POST /grain/restore` takes a raw
`application/zip` body and returns `{"id": "<new grain id>"}` with 201. A
failure is a 4xx with a plain-text reason, so the harness can assert on the
status without parsing JSON.

## Goal

A harness that runs the real server in-process (httptest + a temp
localstatedir) and five core journeys: install/open, sharing, revocation,
trash/restore/delete, and backup/restore. Lifecycle and identity journeys plus
real apps are `M7-01b`.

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

R3. Each test must be independent (fresh temp dir), parallel-safe
   (`t.Parallel()` with unique ports or `httptest` handlers), and leave no
   processes behind (`t.Cleanup` kills containers).
R4. Runtime: this part under 3 minutes on a laptop with the test app.
R5. `make check` runs `./scripts/run-tests.sh` (unit) and a new
   `./scripts/run-e2e.sh` (this suite). Keep them separate so the fast loop
   stays fast.
R6. Make `config.Localstatedir` injectable (a prerequisite refactor): the
   harness must use a temp dir, not the compiled-in one. Keep the production
   path unchanged.

## Design

The harness needs a `servermain.Server` constructor that accepts a config
struct and a DB rather than reading the environment. `newServer` is unexported;
add `servermain.NewForTest(cfg, lg, db, store)` or export `New`.

Ports: use `httptest.NewServer(srv.Handler())` and derive `BASE_URL` from its
URL. The grain routes need a host header of `ui-<id>.<root>`; use a custom
`http.Client` with a `DialContext` that always dials the test server and set
`req.Host` explicitly (no DNS needed).

## Steps

1. Injectable `config.Localstatedir` + `servermain.NewForTest`.
2. `internal/e2e/harness.go`.
3. The five core journey tests.
4. `scripts/run-e2e.sh`, `Makefile`.
5. `doc/develop/testing.md`.
6. `make build`.

## Tests

The journeys above are the tests. Additionally:

- `TestHarnessCleanupLeavesNoProcesses` (pgrep check).
- `TestHarnessUsesTempLocalstatedir`.

## Definition of done

- `./scripts/run-e2e.sh` passes from a clean checkout after
  `make build && make test-app`.
- Each journey test fails if its feature is reverted (spot-check two).
- No leaked `tempest-sandbox-launcher` processes after the run (`pgrep` check in
  the script).

## Pitfalls

- `httptest` + subdomain routing: `req.Host` must be set on the client request,
  not the URL, or `mux` will not match.
- Sealed cookies are tied to the session key file; the harness must create one
  per temp dir, not reuse the developer's.
- Container startup is slow (~1s); do not start one per assertion.
- The `config` refactor touches many call sites; do it as its own commit and
  keep the compiled-in default for production.
