# M12-04 - Add the grain snapshot and lifecycle bridge

Milestone: M12 - JavaScript web client migration
Plan item: M12.4
Depends on: M12-02
Blocks: M12-05, M12-09, M12-11, M12-16
Size: one to two days
Status: implemented

## Context

The wasm shell gets grains through `VisitorSession.views()` and
`VisitorSession.trashedViews()` (`internal/browser/main/main.go` and
`messages_grains.go`). Each `UiView.Keyring.Sync` pushes `Clear` plus one
`Upsert` per grain (`viewsPuller.Sync` in `internal/server/main/external-api.go`,
which uses `database.Keyring.AllUiViews` / `AllTrashedViews`, `tx.UpdatableGrains`,
`tx.GrainViewInfo`, `session.GrainSession.Seal`, and a
`uiViewControllerImpl`).

The shell converts each `UiView` to its plain `Grain` model in
`internal/browser/main/grainpusher.go` (`uiViewToGrain`,
`viewInfoToModel`): title, session token, subdomain, cached ViewInfo
(permissions with name/title/description/obsolete, roles with title/verb
phrase/description/permissions/default/obsolete), `viewInfoKnown`, app version,
update availability/version/upgradable. `RenameGrain` updates in place and
deliberately does not resync (a resync mints a new session token, changing the
iframe URL and reloading the app); trash/restore/update resync.

Controller actions live in `internal/server/main/viewcontroller.go`
(`uiViewControllerImpl`): `Rename`, `Trash`, `Restore`, `DeletePermanently`,
`Restart`, `UpdateApp`, plus `renameGrain` and `authorizeGrainWrite`.
Container creation from a package is `pkgController.Create`
(`internal/server/main/external-api.go`), which builds the title from the
manifest app title and action noun phrase and starts the container.

Backup download and restore already use HTTP: `GET /grain/{id}/backup`
(`internal/server/main/backup.go`) and `POST /grain/restore`
(`internal/server/main/restore.go`); the bridge must not duplicate them.
(`M13-02` later changed the backup endpoint to `POST /grain/{id}/backup` with
`X-Tempest-CSRF`; the bridge still does not duplicate it.)

## Goal

The bridge exposes JSON endpoints for the grain list/trash snapshot, grain
creation from a package, rename, trash, restore, permanent delete, restart and
app update; every operation reuses the existing authorization and state
transitions and returns the same consequences (container stop, purge, backup,
session invalidation) as the capnp methods.

## Requirements

R1. Add `internal/server/main/shell_bridge_grains.go` with:

   - `GET /shell/api/grains` (session-gated): returns
     ```json
     {"grains":[grainDTO...],"trashed":[grainDTO...]}
     ```
     `grainDTO`:
     ```json
     {"id":"...","title":"...","sessionToken":"...","subdomain":"...",
      "viewInfoKnown":false,
      "viewInfo":{"permissions":[{"name":"...","title":"...","description":"...","obsolete":false}],
                  "roles":[{"title":"...","verbPhrase":"...","description":"...",
                            "permissions":[false],"default":false,"obsolete":false}]},
      "appVersion":0,"updateAvailable":false,"updateAppVersion":0,"updateUpgradable":false}
     ```
     Build live/trash lists exactly like `viewsPuller.Sync`: resolve the
     account from the session credential, `tx.AccountKeyring(accountID)`,
     `AllUiViews`/`AllTrashedViews`, `tx.UpdatableGrains(accountID)`, and
     `session.GrainSession{GrainID: id, SessionID: sess.SessionID, AccountID: string(accountID)}.Seal(s.sessionsStore)`
     (use the server's actual store field) for each token. `subdomain` is the
     grain id, as in `viewsPuller.Sync`. Copy ViewInfo into a plain DTO with a
     helper (do not return capnp structs; literal localized text uses
     `DefaultText()` as in `viewInfoToModel`). `matchRequests` are not needed
     by the JS shell (powerbox matching is server-side in M12-16), so omit
     them. Omit a grain whose cached ViewInfo is unreadable? Follow the capnp
     path: `setUiViewViewInfo` leaves `viewInfoKnown=false` and empty ViewInfo
     if the cache is absent/invalid; do not fail the whole list. Sort live and
     trashed lists by title then id for a stable snapshot (the old shell sorts
     for display; sorting here is harmless and deterministic).

   - `POST /shell/api/grains` (user role; CSRF): body
     `{"pkgId":"...","actionIndex":0}`. Extract the body of
     `pkgController.Create` (after reading args) into an unexported helper
     (e.g. `func (s *server) createGrainFromPackage(ctx, sess, pkg, actionIndex) (database.GrainInfo / grainDTO, error)`)
     and call it from both the capnp method and this handler. The server
     computes the title exactly as the shell did (`requestL10N(req).T("grains.untitled",
     appTitle, nounPhrase)`), validates `actionIndex < manifest actions length`,
     checks the user role and `packageAccessibleTo`, creates the sandbox dir,
     DB row, project quota, starts the container and caches ViewInfo (errors
     around the cache are logged, not fatal, as today). Return 200 with the
     created `grainDTO` (including session token/subdomain) and `{"id":"..."}`
     fields; accept the `pkgId` only when the caller can see the package.
     Map unknown/inaccessible package to 404/403, role failure to 403.

   - `POST /shell/api/grains/{id}/rename` (CSRF): body `{"title":"..."}`.
     Call the existing `renameGrain(tx, sess.Credential, id, title)` in a
     transaction (or the helper extracted from `uiViewControllerImpl.Rename`).
     Return 200 `{"id":"...","title":"<trimmed>"}`. `ErrInvalidTitle` -> 400,
     `ErrNoAccess`/admin mismatch -> 403, missing grain -> 404.
     Do not mint a new session token or stop the container.

   - `POST /shell/api/grains/{id}/trash`, `.../restore`, `.../delete`,
     `.../restart`, `.../update-app` (CSRF): call the same logic as
     `uiViewControllerImpl.Trash/Restore/DeletePermanently/Restart/UpdateApp`
     by extracting a shared helper from each body or by constructing a
     `uiViewControllerImpl{GrainID: id, Session: sess, DB: s.db, Server: s}`
     and calling an extracted method. Preserve the post-commit side effects
     (trash -> `s.dropGrainData(id)`; delete -> `s.purgeGrain(id)` after the
     read-only authorization check; restart -> `dropGrainRuntime` and `Wait` on
     the killed container, refusing a trashed grain with `ErrGrainTrashed`;
     update-app -> stop, backup under `backupsDir`, switch package, return the
     same `{ok, message}` result). Statuses: 200 on success; `update-app`
     returns 200 `{"ok":false,"message":"..."}` for the intentional refusals
     (`already up to date`, no app identity, min-upgradable) and a non-2xx
     error for authorization/IO failures. Do not expose internal paths in
     messages.

R2. Do not change `GET /grain/{id}/backup`, `POST /grain/restore`, or the
   capnp `UiView.Controller` behaviour. Share helpers, not HTTP handlers.

R3. Add tests in `internal/server/main/shell_bridge_grains_test.go` (reuse
   `newTestServer`, database seed helpers, `serveHTTP`):
   - `TestShellGrainsSnapshot`: seeds a visible grain, a trashed grain, a
     cached ViewInfo and an update target; asserts both lists, DTO fields,
     tokens/subdomains, update flags and that a grain the caller cannot see is
     absent.
   - `TestShellCreateGrainFromPackage`: creates a grain from an installed
     package action; asserts 200, DB row, sandbox dir, returned DTO and that a
     non-user visitor gets 403; a bad action index gets 400; an inaccessible
     package is refused.
   - `TestShellRenameGrain`: trims, validates empty/too-long (400), refuses a
     non-owner visitor (403), and does not change the session token.
   - `TestShellTrashRestoreDelete`: trash hides from live list and stops the
     runtime; restore returns it; delete purges rows/dir; non-owner refused;
     restart refuses a trashed grain.
   - `TestShellUpdateGrainApp`: an update target returns ok true and changes
     the package; a min-upgradable refusal returns 200 ok false with the
     message; no app identity returns ok false.

R4. Document the endpoints and their DTO shape in a short section of
   `doc/develop/api-compat.md` or a new `doc/develop/shell-bridge.md` (create
   the latter if it does not exist; link it from `doc/develop/testing.md`).

## Design

The snapshot endpoint replaces the keyring capability with one authenticated
read: the shell does not need a capability handle, only the grain id and a
fresh session token. Tokens are minted at snapshot time exactly as
`viewsPuller.Sync` does; a rename deliberately does not call this endpoint
again, matching the M1-01 fix (see the `GrainRenamed` comment in
`messages_grains.go`). Trash/restore/update do call it again. That preserves
the "rename does not reload the iframe" behaviour; the JS client must keep the
same rule.

The lifecycle endpoint paths use the grain id as a path segment
(`mux.Vars(req)["id"]`); validate that it is a non-empty id and let database
lookups return `ErrNoSuchGrain` -> 404. All mutating handlers call
`requireShellSession`, then `requireShellCSRF`, then perform their work in a
transaction. Keep the existing sentinel errors and map them in one helper
(`shellErrorStatus(err) (int, string)`) so status/message mapping is consistent
across bridge files.

## Steps

1. Add DTO helpers and the `GET /shell/api/grains` handler; add its test.
2. Extract the shared create/lifecycle helpers from `pkgController.Create` and
   `uiViewControllerImpl`; add the POST handlers; keep the capnp methods as
   thin wrappers.
3. Add the remaining tests and the developer doc section.
4. Run the Definition of done, commit on
   `step/M12-04-bridge-grains`, flip the index row, merge to `main`.

## Tests

Named in R3: `TestShellGrainsSnapshot`, `TestShellCreateGrainFromPackage`,
`TestShellRenameGrain`, `TestShellTrashRestoreDelete`,
`TestShellUpdateGrainApp`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(GrainsSnapshot|CreateGrainFromPackage|RenameGrain|TrashRestoreDelete|UpdateGrainApp)' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Commit `M12-04: add shell bridge grain snapshot and lifecycle endpoints` on
  branch `step/M12-04-bridge-grains`.
- No schema change, so no legacy-import parity mapping is required.

## Pitfalls

- `tx.UpdatableGrains(accountID)` returns update state keyed by grain id; map
  by id, as `viewsPuller.Sync` does. Do not query per grain.
- `viewsPuller.Sync` commits after building views because setting ViewInfo
  reads the same transaction. Keep the read transaction alive until the DTO
  is built, and never call the layered settings source inside it.
- The grain update path stops the container before writing the backup and
  switches packages in a new transaction (`UpdateApp` comment in
  `viewcontroller.go`). Reusing the helper preserves that ordering; do not
  reimplement a simpler sequence.
- A guest/visitor has a live session but not the user role: creating a grain
  must fail with 403 (`ErrInsufficientRole`), while reading the grain list is
  allowed.
- `DeletePermanently` uses `s.purgeGrain`, which stops the container and
  removes the directory in its own transaction; do not call it inside an open
  transaction.
- The session token is a bearer credential for the grain iframe; never log it
  and never return it from endpoints other than the grain snapshot/create DTO.

## Implementation notes

- Endpoints live in `internal/server/main/shell_bridge_grains.go` and are
  registered in `registerShellBridge` (`shell_bridge.go`) as separate
  `r.Host(...).Path(...)` chains: `GET/POST /shell/api/grains`,
  `POST /shell/api/grains/{id}/rename`, `POST /shell/api/grains/{id}/trash`,
  `.../restore`, `.../delete`, `.../restart`, `.../update-app`.
- Snapshot: `handleShellGrains` opens one read transaction, uses
  `tx.AccountKeyring(accountID).AllUiViews()`/`AllTrashedViews()`, one
  `tx.UpdatableGrains(accountID)` mapped by grain id, and
  `session.GrainSession{...}.Seal(s.sessionStore)` per grain. `shellViewInfoDTO`
  copies permissions/roles with default localized text via
  `localizedDefaultText`; `matchRequests` are omitted. `viewInfoKnown=false`
  with empty (non-nil) lists when the cache is absent; an unreadable cache is
  logged and the grain still listed (`shellGrainDTOs`). Both lists are sorted
  by title then id. The response shape and every status mapping are documented
  in `doc/develop/shell-bridge.md` (linked from `doc/develop/testing.md`).
- Create: `server.createGrainFromPackage(ctx, sess, pkg, actionIndex, title,
  into external.UiView)` in `shell_bridge_grains.go` is the extracted body of
  `pkgController.Create`; the capnp method is now a thin wrapper that allocates
  its result view and passes it as `into`. `cacheGrainViewInfo` now returns
  `(shellViewInfoDTO, bool, error)` (it must convert the ViewInfo while the
  future's message is alive) and still copies into a valid `UiView`. The bridge
  resolves the package, checks role and `packageAccessibleTo`, validates the
  action index, computes `requestL10N(req).T("grains.untitled", appTitle,
  nounPhrase)` and returns the created `shellGrainDTO` at top level.
- Rename reuses `renameGrain` in a transaction; the response is
  `{"id","title":<trimmed>}` and no token or container is touched.
- Trash/restore/delete/restart construct
  `uiViewControllerImpl{GrainID, Session, DB, Server}` and call the existing
  capnp-named methods with empty params (`Trash`, `Restore`,
  `DeletePermanently`, `Restart`), preserving their post-commit side effects.
- Update-app needed a real extraction: `uiViewControllerImpl.updateApp(ctx)
  (ok bool, message string, err error)` holds the body and
  `UpdateApp` only allocates the capnp results and copies them. The bridge
  returns 200 `{"ok","message"}` for success and intentional refusals.
- `shellErrorStatus(err)` maps `ErrInvalidTitle` 400, `ErrInsufficientRole` /
  `ErrNoAccess` 403, `ErrNoSuchGrain` / `ErrNoSuchPackage` 404,
  `ErrGrainTrashed` 409, everything else 500 (logged, never echoed).
- Deviations/decisions: (1) an unready package in create is refused with 409
  (the step named only 404/403/400; the bridge contract reserves 409 for a
  state conflict); (2) restarting a trashed grain returns 409 for the same
  reason; (3) create answers the created `grainDTO` at top level (it already
  carries `id`); (4) successful trash/restore/delete/restart answer
  `{"ok":true}` (the step did not fix a body).
- Tests: `internal/server/main/shell_bridge_grains_test.go` with the five named
  tests (`TestShellGrainsSnapshot`, `TestShellCreateGrainFromPackage`,
  `TestShellRenameGrain`, `TestShellTrashRestoreDelete`,
  `TestShellUpdateGrainApp`, the last with three subtests). RED proven by six
  compiling mutations (sort by id, empty session token, title without noun
  phrase, controller without server, update ok forced true, rename response
  untrimmed), all restored afterwards.
- DoD: the named tests, `./scripts/run-tests.sh -count=1`, `make build` and
  `./scripts/doc-check.sh` pass. No schema/capnp change, so no legacy-import
  parity mapping.
