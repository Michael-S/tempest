# M13-02 - Make grain backup a CSRF-protected POST

Milestone: M13 - Security audit hardening
Plan item: M13.2 (audit finding 1, side-effect GET)
Depends on: M13-01
Blocks: nothing
Size: half a day
Status: implemented

## Context

`GET /grain/{id}/backup` streams a zip but also **stops the grain's container**
before reading the sandbox (`internal/server/main/backup.go:33-79`; the route
is registered at `internal/server/main/server.go:848-849`). Because it is a
GET on the root host, a same-site sibling subdomain can trigger it (top-level
navigation or a form GET sends the Strict cookie), and even without `M13-01`'s
Origin gate a GET has no CSRF header requirement. A malicious app or published
script can therefore keep a victim's grain stopped (denial of service) by
loading `/grain/<id>/backup`.

The JS shell renders it as a plain link in the open-grain menu:
`internal/server/embed/shell/views/open_grains.js:54-56` (node creation) and
`:197-199` (`href = "/grain/" + id + "/backup"`). The reference assertion is
`internal/server/embed/jstest/open_grains.test.js:557`. The e2e journey uses
`GET` too (`internal/e2e/journeys_test.go:211-218`), and
`internal/server/main/backup_test.go:53-63` is the in-package helper.
`doc/backup.md:99` documents `GET /grain/{id}/backup`.

`apiFetch` in `internal/server/embed/shell/api.js:76-90` already attaches
`X-Tempest-CSRF` to every non-GET request; `rawFetch` is for raw bodies.
`restoreBackup` in `internal/server/embed/shell/state.js:1781-1800` shows the
raw-upload pattern. `requireShellCSRF` is at
`internal/server/main/shell_bridge.go:154-177` and accepts a live user
session plus a matching header.

Line numbers are as of commit `1efc46f`.

## Goal

The backup download and its grain-stopping side effect happen only on a
same-origin, CSRF-token-bearing `POST /grain/{id}/backup`. A `GET` returns
405. The JS shell download menu item is a button that performs the POST and
saves the returned zip; the e2e and backup tests exercise the new method.

## Requirements

R1. Change the route in `server.go:848-849` to `.Methods(http.MethodPost)`.
   Keep the handler name and URL. `GET` must no longer reach the handler
   (gorilla/mux returns 405).

R2. In `handleGrainBackup` (backup.go:33) after the live-session check and
   before `authorizeGrainBackup` (or immediately after it, but before
   `dropGrainRuntime`), call:

   ```go
   if !s.requireShellCSRF(w, req, sess) {
       return
   }
   ```

   This reuses the per-session CSRF token (the shell obtains it from
   `/shell/api/bootstrap`) and returns a JSON 403 for a missing or wrong
   header. A request with no session keeps returning 401 before that check.

R3. Do not change `authorizeGrainBackup`'s ownership/role rules, the
   `Content-Disposition` filename sanitiser, the stop-before-read ordering,
   or the streaming body. The only method/side-effect contract changes.

R4. JS shell: replace the `<a>` download link with a `<button type="button">`
   that keeps the class `open-grain-menu-item open-grain-menu-download-item`
   (so CSS and selectors keep working). Export `downloadBackup(id)` from
   `internal/server/embed/shell/state.js`:

   - uses `rawFetch("/grain/" + id + "/backup", { method: "POST",
     credentials: "same-origin", headers: { "X-Tempest-CSRF":
     getCSRFToken() } })` (import `getCSRFToken` from `./api.js`);
   - on a non-2xx response or transport error dispatches `AddError` with a
     new localized key (add `"errors.backup_failed": "backup download
     failed"` to `internal/browser/intl/locales/en.json`, and run
     `go generate ./internal/browser/intl/...` so the catalog gate passes);
   - on success turns the response into a Blob and, when
     `typeof document !== "undefined"` and `URL.createObjectURL` exists,
     creates a temporary `<a download="<grain-title-or-id>.zip">`, clicks it
     and revokes the object URL. Guard the DOM/URL part so the Node test stub
     does not need Blob URL support.

   Wire the button's click handler in `makeOpenGrainRow` in
   `open_grains.js` next to the restart/debug/trash listeners
   (`:134-160`). Do not keep the old `href` on a button.

R5. Update `internal/e2e/journeys_test.go:211-218`: fetch the shell CSRF token
   over the same cookie-jar client (`GET /shell/api/bootstrap`, decode the
   `csrf` field), then send `POST /grain/{id}/backup` with
   `X-Tempest-CSRF`. Do not use a GET fallback.

R6. Update `doc/backup.md:99` from `GET /grain/{id}/backup` to
   `POST /grain/{id}/backup with X-Tempest-CSRF` and note the method change
   for operators/scripts.

## Design

Handler order matters for the side effect: the session is read, the CSRF
header is verified, then authorization/ownership runs, then the runtime is
stopped, then headers/body are streamed. A rejected request must not stop a
container or write any bytes of the zip.

For the JS download, `rawFetch` returns the browser `Response`; calling
`response.blob()` and an ephemeral anchor keeps the same download UX as the
old navigation. In the jsdom-free test stub, `downloadBackup` still returns
false/true and dispatches errors; the test can assert the request URL,
method, credentials and `X-Tempest-CSRF` header. If a header is absent because
the shell bootstrapped a guest, the server's 403 path is still exercised by
the Go tests.

## Steps

1. Edit `internal/server/main/server.go` route method and
   `internal/server/main/backup.go` to require `requireShellCSRF`.
2. Update `internal/server/main/backup_test.go` helper to create a POST
   request with the CSRF header; add method and CSRF failure tests.
3. Add `downloadBackup` to `state.js` (imports from `api.js`), change the
   menu node in `open_grains.js`, and add the error string to `en.json` via
   the generator.
4. Update `internal/server/embed/jstest/open_grains.test.js:557` and add a
   click/request assertion in the same test file.
5. Update `internal/e2e/journeys_test.go` backup request.
6. Update `doc/backup.md` and run the doc gate.

## Tests

- `TestBackupRequiresPost`: `GET /grain/<id>/backup` returns 405 and leaves a
  runtime/container untouched (use the existing backup fixture and assert the
  response status).
- `TestBackupRequiresCSRF`: `POST` with a live session but no header, and with
  a wrong header, both return 403 and do not call `dropGrainRuntime` (compare
  the existing runtime or assert no side effect using the test seam).
- `TestBackupAcceptsCSRF`: the updated `backupRequest` helper with
  `csrfFor(t, srv, cookie)` returns 200, a valid zip, and stops the grain once.
- Re-run all existing `backup_test.go` tests through the updated helper.
- JS: `open_grains.test.js` asserts the download control is a button, has the
  localized label, and clicking it calls the injected fetch with
  `POST /grain/<ID_A>/backup`, `credentials: "same-origin"` and the CSRF
  header; a failed fetch records an error. Use `configureAPI` as the other
  shell tests do.
- `internal/e2e` journey downloads the backup with the POST + bootstrap CSRF
  flow and still restores it.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched. The backup zip format itself is unchanged.

## Definition of done

- `gofmt -l` clean on touched Go files; `go test
  ./internal/server/main/ -run 'TestBackup|TestRestore' -count=1` passes.
- `./scripts/run-js-tests.sh` passes (requires Node >= 20; see `00-index.md`
  Environment).
- `go test ./internal/e2e/... -count=1` passes where the e2e harness is
  available (no sandbox required for the in-process harness).
- `make check` passes.
- `doc/backup.md` states POST and the `X-Tempest-CSRF` header.

## Pitfalls

- `requireShellCSRF` calls `s.csrfToken(sess)` which may write a session row
  for a legacy session; run it before starting the zip response, and do not
  write any response header (`Content-Type`, `Content-Disposition`) before it
  returns true, or a 403 becomes a corrupted zip.
- `backupRequest` in `backup_test.go` currently uses `http.MethodGet` and
  calls `srv.Handler()`. Add `csrfFor`/cookie setup carefully: `addLiveSession`
  already writes a session row; calling it twice for one request leaks test
  rows and changes expectations.
- `downloadBackup` must not rely on an anchor `href`; the shell's menu item
  tests in `open_grains.test.js` previously asserted `getAttribute("href")`.
  Rename the row field/selector only if every reference is updated; keeping
  the class name minimizes CSS churn.
- The e2e client may not have a helper for JSON bootstrap; parse with
  `encoding/json` into `struct{ CSRF string `json:"csrf"` }` and reuse the
  same `*http.Client` that holds the session cookie jar.
- The `en.json` catalog is gated by `scripts/ci-lint.sh` (`go generate` must
  be a no-op). Run the generator after adding the key; do not hand-edit the
  generated normalized file without it.
- Do not make the GET route a 404 accidentally by deleting it without
  registering the POST method; mux's method matcher must see POST to return
  405 for GET.

## Implementation notes

Implemented. `server.go:848-857` registers `POST /grain/{id}/backup` (handler
unchanged, still `handleGrainBackup` at `backup.go:34`) plus an explicit `GET`
route on the same path that answers 405 with `Allow: POST`.
`handleGrainBackup` calls `s.requireShellCSRF(w, req, sess)` after the
live-session check and before `authorizeGrainBackup`/`dropGrainRuntime`; a
missing/wrong header returns JSON 403 before any response header or container
stop.

Deviation (1): R1 expected gorilla/mux's method mismatch to yield 405 for a
GET route that only registers POST. In this tree the root-host static
`http.FileServer` catch-all (`server.go:989`) matches every method and its
host/path matcher clears mux's `ErrMethodMismatch` before the router runs, so
GET fell through to the file server's 404. Registering the GET path explicitly
keeps the observable contract (`405`, `Allow: POST`) and the backup handler is
never reached.

JS: `downloadBackup(id)` in `internal/server/embed/shell/state.js` uses
`rawFetch("/grain/"+id+"/backup", { method:"POST", credentials:"same-origin",
headers:{"X-Tempest-CSRF": getCSRFToken()} })`, reports non-2xx/transport/blob
failures via `AddError` with `errors.backup_failed` (added to
`internal/browser/intl/locales/en.json`; `.zip` added to
`internal/server/embed/jstest/string-allowlist.txt`), and on success creates
and clicks an ephemeral anchor with the response Blob when DOM/Blob URL support
exists. `open_grains.js` renders a `<button type="button">` with the same
`open-grain-menu-item open-grain-menu-download-item` classes and wires the
click listener next to restart/debug/trash.

Tests: `TestBackupRequiresPost` (405, `Allow: POST`, runtime untouched),
`TestBackupRequiresCSRF` (missing and wrong headers 403, no zip/stop, then the
valid token returns 200 and stops once), and `TestBackupAcceptsCSRF` (valid zip
and one stop). All existing `backup_test.go` tests run through the updated
POST+CSRF `backupRequest` helper. `open_grains.test.js` asserts the control is a
button and clicking it issues `POST /grain/<ID>/backup` with
`credentials: "same-origin"` and `X-Tempest-CSRF: csrf-token`, plus a 500
response records `backup download failed`. `internal/e2e/journeys_test.go`
fetches `GET /shell/api/bootstrap` for the CSRF token and downloads with POST.
RED was proven by three mutations (removing the CSRF call, removing the
explicit GET 405 route, and omitting the JS CSRF header).

Also added `internal/server/main/main_test.go` (`TestMain` setting
`DEV_LOGIN_ENABLED=true` when unset) so parallel tests such as
`TestShellIndexServesJSDocument` do not panic on `t.Setenv`; this was a
pre-existing failure unrelated to the backup change. `TestShellNotifications`
showed the known pre-existing `TempDir RemoveAll cleanup` flake in one full run
and passes standalone.

No schema change, so the legacy importer and `M7-05a` parity table are
untouched. `make check` passes with the login-shell PATH (doc-check, all Go
suites, JS tests, e2e). The manual browser DoD was not run; the shell path is
covered by `open_grains.test.js` and the e2e journey.

Follow-up (M14): the follow-up audit of the M13 fixes found two regressions in
this step's JS download path: `downloadBackup` revokes the blob object URL
synchronously after `link.click()`, which cancels the download in
Firefox/Safari, and `response.blob()` buffers the whole zip in tab memory.
`M14-01` (implemented) defers the object-URL revocation by 60 s, and `M14-02`
(implemented) then replaced the fetch/blob path with a streaming hidden
form/iframe POST carrying the `csrf` field.
