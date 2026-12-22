# M7-01a - E2E harness and core journeys

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.1 (part a of two; part b is `M7-01b`)
Depends on: M0-05 (install e2e), M1-02a/b, M1-03a/b, M2-03
Blocks: M7-01b
Size: 2 weeks
Status: implemented (2026-12-15); see Implementation notes.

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
status without parsing JSON. (`M13-02` later moved backup to
`POST /grain/{id}/backup` with `X-Tempest-CSRF`; the e2e journey fetches the
token from `GET /shell/api/bootstrap` first.)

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

## Implementation notes

- **Harness.** `internal/e2e/harness.go`: `New` (`:105`) creates the temp root,
  session key, database, `servermain.Server` and an `httptest.Server`. The
  harness's HTTP client dials the listener regardless of URL host and sets the
  root/`ui-<id>.<root>` host names, so no DNS is needed; the capnp shell is over
  the real `/_capnp-api` websocket with the real login cookie. `Close` (`:205`)
  closes websockets/listener/server; `New` registers it with `t.Cleanup`.
  `LoginDev` (`:279`) seeds a user-role dev account then POSTs `/login/dev`.
  `InstallSPK` (`:487`) uploads the real `.spk` through
  `UserSession.installPackage` and keeps the returned package controller for
  `CreateGrain` (`:557`). `OpenGrain` (`:739`) resolves the view via the
  keyring `Sync` stream and drives `/_sandstorm-init` -> `/`. Keyring lookups
  use `collection.Pusher` because `Puller.key` is unimplemented on the server.
- **App double (deviation 1).** `internal/e2e/app.go` implements
  `grain.MainView` and `WebSession`, injected through
  `Server.SetContainerFactories` (`internal/server/main/dirs.go:87`). It
  derives bridge-style `X-Sandstorm-*` headers from `UserInfo` and serves
  `/whoami`, `/`, and `PUT`/`POST`/`GET /note` (writing a file in the grain's
  sandbox for the backup/restore journey). A real sandbox is not possible from
  a clean checkout: it needs the installed launcher with
  `CAP_SYS_ADMIN`, and the C launcher's package/grain paths are compiled in
  (`config.h`), so it cannot use the harness temp root. Real sandbox and bridge
  behaviour remains covered by the `TEMPEST_PRIVILEGED_TESTS` suite (M0-08,
  M4-01, M6-06).
- **Path injection.** `config.Localstatedir` and the derived directories are
  variables (`internal/config/derived.go:5-46`), the generated `config.go` is
  emitted as `var` by `internal/make` (`GoSrc`), and `config.SetLocalstatedir`
  (`derived.go:57`) recomputes them. `servermain.Config.Dirs`
  (`internal/server/main/config.go:32`) is a per-server override resolved by
  `internal/server/main/dirs.go`; empty fields fall back to the package vars
  so the older unit tests that redirect them after `newServer` keep working.
  `database.DBPath` became a function (`database.go:21`) and the legacy
  importer's `appsDir` now defaults empty + `packagesRoot()` so the setter
  applies. `Server` is a type alias (`dirs.go:22`), `NewForTest` is at
  `dirs.go:79`.
- **Design questions.** One `clarify` call (three questions: app double vs
  real sandbox, global vs per-server paths, visitor vs seeded user for
  `LoginDev`) timed out; the recommended options were taken and are recorded
  above. The sandbox choice is the largest deviation; the others are the
  per-server `Config.Dirs` and seeding a user-role account.
- **Journey 3 wording (deviation 2).** R2 says "revoke link -> B's next request
  denied", but M2-03/M0-04 define revoking a link as stopping new redemptions
  without removing already-redeemed grants. The test revokes first, then B's
  redemption is refused and B's grain request is denied; changing the
  revocation semantics was not done.
- **Install speed.** `InstallSPK` writes 512 KiB chunks (the 16 MiB capnp
  message cap); the 12 MiB test app still takes ~13 s inside `spk.Unpack`,
  which is pre-existing and not changed here. The five journeys run in parallel
  and finish in ~47 s wall time.
- **Script/docs.** `scripts/run-e2e.sh` requires `_build/test-app.spk`, adds
  `-count=1 -timeout 5m`, forwards extra flags to `go test`, and diffs
  `pgrep -u $(id -u) -f tempest-sandbox-launcher` before/after. `Makefile`
  `check` runs it after `run-tests.sh`. `doc/develop/testing.md` is new and was
  added to `scripts/doc-check.sh`'s required pages; `doc/index.md` and
  `mkdocs.yml` link it.
- **Tests.** `internal/e2e/journeys_test.go`:
  `TestJourneyInstallOpenWhoAmI` (`:71`),
  `TestJourneyShareLinkOnePermission` (`:97`),
  `TestJourneyRevokeLinkDeniesB` (`:118`),
  `TestJourneyRenameTrashRestoreDelete` (`:143`),
  `TestJourneyBackupRestoreDataIntact` (`:192`),
  `TestHarnessUsesTempLocalstatedir` (`:250`),
  `TestHarnessCleanupLeavesNoProcesses` (`:275`). RED spot-checked by
  mutating attach-on-redeem (`external-api.go` Restore) and `Trash` to a
  no-op (`viewcontroller.go`): both failed their journey and were restored.
- **Verification.** `make build`, `./scripts/run-tests.sh -count=1`,
  `./scripts/run-e2e.sh` (47 s, no leaked processes), `scripts/doc-check.sh`
  and `scripts/check-fixmes.sh` pass. The privileged sandbox suite was not
  re-run. No database schema change, so no importer mapping was needed.
