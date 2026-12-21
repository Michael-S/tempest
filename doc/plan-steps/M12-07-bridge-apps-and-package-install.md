# M12-07 - Add the apps/packages bridge (list, upload install, uninstall)

Milestone: M12 - JavaScript web client migration
Plan item: M12.7
Depends on: M12-02
Blocks: M12-08, M12-18
Size: one to two days
Status: implemented

## Context

The wasm shell lists packages through `UserSession.listPackages` (capnp
`Pusher`), converts every `external.Package` manifest with
`internal/common/appinfo.Group`, and renders the Apps page
(`internal/browser/main/view_apps.go`, `apps.go`, `messages_packages.go`).

`appinfo.Group` (`internal/common/appinfo/appinfo.go`) collapses packages by
`appId` (resolving Sandstorm app-ID replacements via `appids.Resolve`), groups
legacy empty-`appId` packages by package id with `Unknown=true`, sorts by title
with unknown apps last, builds `Actions` from the newest manifest
(`Index/Title/NounPhrase/Description`), and returns warnings for unreadable
manifests. `pkgPusher`/`uiViewToGrain`-style conversion happens in
`internal/browser/main/pkgpusher.go` and `apps.go`.

Uploading an `.spk` from the browser uses `UserSession.installPackage` ->
`Package.InstallStream` (`internal/server/main/install-app.go`:
`startInstallStream`, `installStream.install`, `GetPackage`). The shared
`install-app.go` already has a post-unpack duplicate guard and global/admin
role check for `force=false`/`global=true`. Uninstall uses
`server.uninstallPackage` (`internal/server/main/uninstall.go`) plus
`s.removePackageDir`; refusals are returned as `ok=false` with a reason
(`ErrInsufficientRole`, grain-count text, global admin text, no-such-package
text). The icon endpoint `/app-icon/{appId}/{context}` already exists
(`internal/server/main/icons.go`).

## Goal

The bridge returns the grouped Apps-page data as JSON (with warnings), accepts
an uploaded `.spk` from the browser and returns the installed package id
(including the existing duplicate guard and global/admin checks), and allows
uninstalling a package with the same refusal reasons and cleanup as the capnp
method.

## Requirements

R1. Add `internal/server/main/shell_bridge_apps.go` with:

   - `GET /shell/api/apps` (session-gated; requires the user role, otherwise
     403 JSON): reads `tx.CredentialPackages(sess.Credential)` (the same query
     as `ListPackages`), builds `[]appinfo.Package{ID, AppID, Version:
     manifest.AppVersion(), Manifest: dbPkg.Manifest}` (treat a missing
     `AppId` field as `""` as the old shell does; `tx.CredentialPackages`
     already returns the database `Package` with `AppID`), calls
     `appinfo.Group`, and returns:
     ```json
     {"apps":[{"key":"...","unknown":false,"title":"...","description":"...",
               "marketingVersion":"...","website":"...",
               "packages":[{"id":"...","version":0}],
               "actions":[{"index":0,"title":"...","nounPhrase":"...",
                           "description":"..."}]}],
      "warnings":["..."]}
     ```
     Copy the appinfo structs field-for-field; do not add manifest bytes or
     controller handles. Keep the order `appinfo.Group` returns (sorted).
     `warnings` are the plain strings `Group` returns; the shell localizes the
     unreadable-manifest warning by package id as before (or keeps the
     server string; the server has no locale for the warning - mirror the
     old shell by returning warnings and having the JS template format
     `apps.unreadable_manifest`, or return both `{kind, packageId, message}`;
     choose the simple `warnings: []string` matching the Go `refreshApps`
     behaviour and document it).

   - `POST /shell/api/packages/install` (session-gated, user role, CSRF):
     query/body `global` and `force` booleans may be passed as query
     parameters (`?global=true&force=true`) or JSON; accept JSON body
     `{"global":bool,"force":bool}` only with the raw `.spk` body? Use query
     parameters for the flags and the request body as the raw `.spk` bytes
     (`Content-Type: application/octet-stream`), so the upload streams
     directly. Limit the body with `http.MaxBytesReader` (use the same 200
     MiB cap as `fetchInstallPackage`; verify the constant in `market.go` and
     reuse it), require `global` only for admins and `force` optional.
     Extract the install logic currently inside `installStream.install` into a
     shared helper taking `(ctx, sess session.UserSession, r io.Reader, global,
     force bool)` that returns `(pkgID, unchanged bool, err error)` and is
     used by both `startInstallStream` and this handler (keep the capnp
     stream/`GetPackage` contract intact). Return 200
     `{"packageId":"...","appId":"...","appVersion":0,"unchanged":false}` (read
     `appId`/manifest from the installed row; `appVersion` from the manifest).
     Map role failure to 403, signature/API-version/unpack errors to 400,
     internal errors to 500 with a safe message.

   - `POST /shell/api/packages/{id}/uninstall` (session-gated, CSRF): run the
     same transaction/role/account resolution as `userSessionImpl.UninstallPackage`,
     call `s.uninstallPackage(tx, role, accountID, pkgID)`, commit, then
     `s.removePackageDir(pkg.ID)` on success. Return 200
     `{"ok":true,"reason":""}` or `{"ok":false,"reason":"..."}` for the
     refusal cases (role, inaccessible, global-not-admin, grains-in-use,
     no-such-package). Do not use a non-2xx status for a refusal the UI shows
     inline; only internal/transaction errors are 500.

R2. Do not change the existing `/app-icon/...` route; the JS Apps page uses
   `/app-icon/<key>/<context>` for icons. Do not change the existing
   `/account/apps/index*` and `/account/apps/install-url` routes (the Market
   page reuses them in M12-18).

R3. Tests in `internal/server/main/shell_bridge_apps_test.go`:
   - `TestShellAppsList`: seeds a private package, a global package, a legacy
     package with no appId and a package with a corrupt manifest; asserts
     grouping, warning, versions, actions and that a visitor gets 403.
   - `TestShellInstallPackageUpload`: uploads a valid test `.spk` fixture (use
     the existing package test helpers/`pkg/exp/spk` fixture; if a fixture
     needs an installed `spk`, use the repo's existing test package bytes
     helper) with `global=false` and asserts the row/files exist and the
     response; tests `global=true` refused for a non-admin and accepted for an
     admin; tests `force`/duplicate `unchanged`; tests an invalid upload gets
     400 and leaves no package row.
   - `TestShellUninstallPackage`: private package uninstalls and removes its
     dir; a package with grains returns 200 `ok=false` with the grain-count
     reason; a global package refused for a non-admin; a visitor refused.

R4. Add the new endpoints and DTO shape to `doc/develop/shell-bridge.md` (the
   file created in M12-04).

## Design

The bridge should not duplicate the install pipeline. `install-app.go`'s
`installStream.install` already handles `spk.Unpack`, API-version check,
authorization, the duplicate guard, filesystem move and `ReadyPackage`; extract
that body (minus the `installStream` fields) into a helper that both callers
invoke. The capnp stream wraps the returned error/result in its `ready` channel
and `GetPackage`, so the existing shell contract is unchanged. The HTTP handler
passes `req.Body` as the reader and waits synchronously for the install to
finish, returning the final package id. Streaming progress is not part of the
old shell UI (it installs in one card and reloads the package list), so a
single request is sufficient.

## Steps

1. Add `shell_bridge_apps.go` with the list, install and uninstall handlers;
   extract the shared install helper in `install-app.go`.
2. Add the Go tests and the doc section.
3. Run the Definition of done, commit on `step/M12-07-bridge-apps`, flip the
   index row, merge to `main`.

## Tests

Named in R3: `TestShellAppsList`, `TestShellInstallPackageUpload`,
`TestShellUninstallPackage`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(AppsList|InstallPackageUpload|UninstallPackage)' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Commit `M12-07: add shell bridge apps list, upload install and uninstall` on
  branch `step/M12-07-bridge-apps`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- `ListPackages` returns packages visible to the credential, including global
  rows; do not use `AccountKeyring` or a grain query here. Use
  `CredentialPackages` so the visibility rule stays identical.
- The install pipeline's `AddPackage` is idempotent; keep the `force` flag
  semantics exactly as in `install-app.go` (a same-package row in scope returns
  `unchanged` unless `force`). Do not add a second duplicate check in the
  handler.
- `removePackageDir` must run only after a successful commit (as in
  `UninstallPackage`); a failed removal is logged and the row still stays
  deleted.
- Do not expose a package directory path in any error. `spk.Unpack` errors can
  include temp paths; map them to a short `invalid or unreadable package`
  message for the client (log the detailed error server-side).
- `appinfo.Group` returns warnings as strings; do not lose them. The JS view
  must show them as `.error-notice.app-warning` list items like the old shell.

## Implementation notes

Implemented on branch `step/M12-07-bridge-apps` as commit
`M12-07: add shell bridge apps list, upload install and uninstall`.
No schema change, so no legacy-import parity mapping.

- R1 list: `GET /shell/api/apps` (in
  `internal/server/main/shell_bridge_apps.go`) requires the user role (visitors
  403), reads `CredentialPackages` the same way `ListPackages` does, and groups
  with `appinfo.Group`. The DTO matches the step's shape field-for-field;
  `Version` is `Manifest.AppVersion()` when the stored manifest is a valid
  struct and 0 for an invalid one (which `Group` reports as a warning and
  skips, so one corrupt row cannot break the list). `warnings` is a plain
  `[]string` (the simple option the step allowed): the `Group` warning strings
  are returned verbatim, and the JS view formats them.
- R1 install: `POST /shell/api/packages/install` takes `global`/`force` as
  query booleans and the raw `.spk` as the body (200 MiB `MaxBytesReader`
  cap, 413 on oversize). `install-app.go` now has
  `installPackageFromReader(ctx, sess, r, global, force)` shared with
  `startInstallStream`; it returns a small `installPackageResult`
  (`pkgID`, `dbPkg`, `unchanged`) rather than the step's 3-tuple so the capnp
  stream can build `external.Package` without a second query. Failure
  sentinels: `errInvalidPackage` (wraps the detailed `spk.Unpack` error; the
  handler logs it and returns only `invalid or unreadable package`) and
  `errUnsupportedAPIVersion` (from `checkApiVersion`, whose message now starts
  with `unsupported app API version: `). Both are 400; role is 403; internal
  errors are 500. Response is `{packageId, appId, appVersion, unchanged}`.
- R1 uninstall: `POST /shell/api/packages/{id}/uninstall` resolves the account
  and role in one transaction, runs `uninstallPackage`, commits and then
  calls `removePackageDir`. Intentional refusals (visitor, inaccessible,
  global-not-admin, grains in use, unknown id) are 200 `{ok:false,reason}`;
  only database/transaction errors are 500. No capnp method was changed.
- R2: no change to `/app-icon/...`, `/account/apps/index*` or
  `/account/apps/install-url`.
- R4: `doc/develop/shell-bridge.md` gains the "Apps and packages" section with
  the three endpoints and DTO shapes.
- Tests: `internal/server/main/shell_bridge_apps_test.go` has
  `TestShellAppsList`, `TestShellInstallPackageUpload` (valid fixture built
  in-process with `spk.GenerateKey`/`spk.PackInto`, so it needs no `spk`
  binary or `_build/test-app.spk`) and `TestShellUninstallPackage`. RED was
  proven by compiling mutations: disabling the list user-role check,
  disabling the global admin check at both enforcement sites (handler and
  shared helper), disabling the grain-count refusal, skipping
  `removePackageDir`, and mapping invalid-package errors to 500; each failed
  the expected test and was restored. `make build` and
  `./scripts/doc-check.sh` pass. `./scripts/run-tests.sh -count=1` passes all
  packages except the since-fixed `TestConnectProxiesBytes` `TempDir
  RemoveAll cleanup: directory not empty` flake in `internal/server/main`
  (it passes standalone, reproduced three times, unrelated to this change).
  The manual browser check was not run; the bridge endpoints are covered by
  the tests. `M12-08`, `M12-09`, `M12-10` and `M12-11` have since been
  implemented, and `M12-12` followed them; `M12-13` has since been implemented,
  and `M12-14` followed; `M12-15` has since been implemented, `M12-16` has
  since been implemented, `M12-17` has since been implemented, `M12-18` has
  since been implemented, `M12-19a` has since been implemented, and `M12-19b`
  has since been implemented; `M12-21` and `M12-22` followed and closed the M12 plan.
