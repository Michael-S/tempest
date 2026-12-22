# M14-02 - Stream grain backups through a form POST download

Milestone: M14 - Security audit follow-ups
Plan item: M14.2 (follow-up audit finding 2)
Depends on: M13-02, M14-01
Blocks: nothing
Size: half a day
Status: implemented

## Context

Follow-up security audit of the M13 hardening fixes at commit `53d983d`
(2026-12-22). `M13-02` made `POST /grain/{id}/backup` the only way to download
a grain backup and implemented the shell's **Download backup** button with
`fetch` + `response.blob()` (`downloadBackup` in
`internal/server/embed/shell/state.js:1835-1894`). The response is read
entirely into a JavaScript Blob before being saved, so a large grain backup
(hundreds of MB or more) is buffered in the browser tab and can OOM or fail;
the pre-M13-02 GET link streamed the response straight to disk via the
browser's download machinery. `M14-01` defers the object-URL revocation but
does not address the memory buffering.

The server side:

- `handleGrainBackup` (`internal/server/main/backup.go:34-88`) authenticates
  the session, calls `s.requireShellCSRF(w, req, sess)` (`backup.go:53`), then
  authorizes, stops the grain and streams the zip (`writeGrainBackup`).
- `requireShellCSRF` (`internal/server/main/shell_bridge.go:154-177`) accepts
  only the `X-Tempest-CSRF` header (constant-time compare against
  `s.csrfToken(sess)`); GET/HEAD/OPTIONS pass without a token. It never reads
  the request body, which is why other shell bridge endpoints can parse JSON
  afterwards.
- Admin HTML forms validate their CSRF token from a form field with
  `checkCSRF` (`internal/server/main/sessions.go:412-427`: `req.FormValue("csrf")`
  compared constant-time) — the established pattern for a browser navigation
  POST that cannot set a header.
- Routes: `POST /grain/{id}/backup` at `internal/server/main/server.go:803`
  and an explicit `GET` route returning 405 at `server.go:809-813`.
- The JS shell wires the menu button at
  `internal/server/embed/shell/views/open_grains.js:154-156`
  (`void downloadBackup(row.id)`); the JS test is in
  `internal/server/embed/jstest/open_grains.test.js:565-595` and the fake
  server's backup route is at `:133-142`.
- The e2e journey downloads via POST + `X-Tempest-CSRF` in
  `internal/e2e/journeys_test.go:212-233`.
- `doc/backup.md:95-110` documents `POST /grain/{id}/backup` with the
  `X-Tempest-CSRF` header.

Line numbers are as of commit `53d983d`.

## Goal

The shell's **Download backup** button downloads a grain backup by letting the
browser stream the `application/zip` response to disk, without buffering it in
a JS Blob or relying on a blob object URL. The endpoint still requires a
CSRF token (header or URL-encoded form field), still stops the grain only for
valid requests, and scripts/e2e keep working with the header form.

## Requirements

R1. Server: add a backup-specific CSRF verifier (for example
   `requireBackupCSRF(w, req, sess)` in `backup.go` or beside
   `requireShellCSRF`) and call it from `handleGrainBackup` at the same point
   as the current `requireShellCSRF` call (after the live-session check and
   before `authorizeGrainBackup` and `dropGrainRuntime`). It accepts:

   - the existing `X-Tempest-CSRF` header, checked first without touching the
     body, exactly like `requireShellCSRF`; or
   - when the header is absent, a `csrf` field in an
     `application/x-www-form-urlencoded` POST body: require the media type to
     be `application/x-www-form-urlencoded` (parse with
     `mime.ParseMediaType` so `; charset=utf-8` is accepted), wrap the body in
     `http.MaxBytesReader(w, req.Body, 4096)`, parse the form, and compare
     `req.PostForm.Get("csrf")` with `s.csrfToken(sess)` using
     `subtle.ConstantTimeCompare`.

   A missing, wrong, oversize or unparseable token must return the same 403
   JSON error (via `writeJSONError`, same message as `requireShellCSRF`) and
   must not stop the grain or write zip headers; do not log the token.
   Leave `requireShellCSRF` unchanged and strict for every other endpoint.

R2. JS shell: replace the `fetch` + `response.blob()` implementation of
   `downloadBackup` with a hidden-form navigation download:

   - require `document`, `document.body`, `document.createElement` and a
     non-empty `getCSRFToken()`; if any is missing, dispatch
     `AddError` with `errors.backup_failed` and return `false`;
   - create a hidden `<iframe>` with a unique name (for example
     `tempest-backup-download-<counter>`), `aria-hidden="true"`, no visible
     size (`style.display = "none"`), and append it to `document.body`;
   - create a `<form method="post">` whose `action` is
     `"/grain/" + encodeURIComponent(id) + "/backup"` and `target` is the
     iframe name; append a hidden `<input type="hidden" name="csrf">` with
     the value from `getCSRFToken()`, append the form to `document.body`, and
     call `form.submit()`;
   - remove the form immediately after submit, and schedule removal of the
     iframe after a delay (use a module constant such as 60 s, with the same
     timer guard style as `M14-01`); guard against missing DOM methods so the
     Node test stub works;
   - do not use `rawFetch`/`fetch`, `response.blob()`,
     `URL.createObjectURL`, `innerHTML` or `window.open` for this download;
   - keep `downloadBackup(id)` exported and the call site in
     `open_grains.js:154-156` unchanged.

   Do not add iframe `onload` error guessing (an initially blank iframe can
   fire `load` and produce false errors); a rejected response is not visible
   in the hidden iframe, which is accepted for this navigation download.

R3. Tests:

   - Go (`internal/server/main/backup_test.go`): add a form-POST helper and
     tests that a valid session with `Content-Type:
     application/x-www-form-urlencoded` and body `csrf=<token>` returns 200 +
     a zip and stops the grain once; missing field, wrong field, wrong
     content type and an oversize body return 403 with no zip and no grain
     stop. Keep all existing header-based `backupRequest`/`TestBackupAcceptsCSRF`
     tests unchanged and passing, and keep GET returning 405.
   - JS (`open_grains.test.js`): update the download test so clicking the
     button does not call fetch for `/grain/<ID>/backup`, but creates and
     submits a form with method `POST`, the right `action`, a hidden `csrf`
     input equal to `csrf-token`, and a hidden iframe target; missing CSRF
     token records `backup download failed`. Extend
     `internal/server/embed/jstest/dom_stub.js` with the minimal element
     behavior needed to observe submit (e.g. a `submit()` method that records
     that it was called and/or dispatches a submit event); remove or ignore
     the now-unused fake-server backup route (an assertion that no backup
     fetch occurred is enough).
   - e2e (`internal/e2e`): the existing journey keeps using the header path
     and must still pass; no e2e rewrite is required.

R4. Documentation: update `doc/backup.md:95-110` to state that
   `POST /grain/{id}/backup` accepts either the `X-Tempest-CSRF` header (for
   scripts/API calls) or a `csrf` field in an
   `application/x-www-form-urlencoded` body, and that the shell's **Download
   backup** button uses the form field so the browser can stream the zip
   directly to disk. Check `doc/develop/shell-bridge.md` for a backup
   download description and update it if it describes the JS fetch/blob path.

## Design

Server helper (name illustrative; keep `requireShellCSRF` untouched):

```go
func (s *server) requireBackupCSRF(w http.ResponseWriter, req *http.Request, sess session.UserSession) bool {
    want, err := s.csrfToken(sess)
    if err != nil {
        s.log.Error("backup: reading CSRF token", "error", err)
        s.writeJSONError(w, http.StatusInternalServerError, "could not verify CSRF token")
        return false
    }
    got := req.Header.Get("X-Tempest-CSRF")
    if got == "" {
        mediaType, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
        if err == nil && strings.EqualFold(mediaType, "application/x-www-form-urlencoded") {
            req.Body = http.MaxBytesReader(w, req.Body, 4096)
            if err := req.ParseForm(); err == nil {
                got = req.PostForm.Get("csrf")
            }
        }
    }
    if got == "" || want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
        s.log.Debug("backup: rejected a request with a bad CSRF token", "url", req.URL)
        s.writeJSONError(w, http.StatusForbidden, "invalid or missing CSRF token")
        return false
    }
    return true
}
```

JS form submission sketch:

```js
const form = document.createElement("form");
form.setAttribute("method", "post");
form.setAttribute("action", "/grain/" + encodeURIComponent(id) + "/backup");
form.setAttribute("target", frameName);
const input = document.createElement("input");
input.setAttribute("type", "hidden");
input.setAttribute("name", "csrf");
input.setAttribute("value", token);
form.appendChild(input);
document.body.appendChild(form);
form.submit();
form.remove?.();
setTimeout(() => frame.remove?.(), BACKUP_DOWNLOAD_CLEANUP_DELAY_MS);
```

The root-host `rootOriginGate` (`M13-01`) already rejects cross-site form
POSTs; the CSRF field proves the submitting page obtained the session token
from `/shell/api/bootstrap`, and the hidden iframe is same-origin.

## Steps

1. Add the backup CSRF helper accepting header or URL-encoded `csrf` field,
   and wire it into `handleGrainBackup` in place of `requireShellCSRF`.
2. Add Go tests for the form-field path and its refusal cases in
   `backup_test.go`.
3. Replace `downloadBackup`'s fetch/blob implementation in `state.js` with the
   hidden form/iframe submission.
4. Update `open_grains.test.js` and add minimal `submit` support to
   `dom_stub.js`.
5. Update `doc/backup.md` (and `doc/develop/shell-bridge.md` if applicable).
6. Run the focused Go tests, JS tests, e2e backup journey and `make check`.

## Tests

- `TestBackupAcceptsFormCSRF` (new): form-encoded `csrf` field with a live
  session returns 200 `application/zip` and stops the grain once.
- `TestBackupRejectsFormCSRF` (new): missing/wrong `csrf` field, wrong
  content type and oversize body return 403, write no zip and do not stop the
  grain.
- Existing `TestBackupRequiresPost`, `TestBackupRequiresCSRF`,
  `TestBackupAcceptsCSRF` and all header-based backup tests keep passing.
- `open_grains.test.js` download test (updated): asserts form method/action/
  `csrf` input/iframe target and that no fetch is issued for the backup;
  missing CSRF token records `backup download failed`.
- `TestJourneyBackupRestoreDataIntact` in `internal/e2e` keeps passing with
  the header POST path.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l internal/server/main/backup.go internal/server/main/backup_test.go`
  reports nothing.
- `go test ./internal/server/main -run 'TestBackup' -count=1` passes.
- `./scripts/run-js-tests.sh` passes.
- `go test ./internal/e2e -run TestJourneyBackupRestoreDataIntact -count=1`
  passes.
- `make check` passes.
- Manual browser check if available: **Download backup** streams a zip to disk
  in Chromium and Firefox; record in Implementation notes if not run.

## Pitfalls

- Do not relax `requireShellCSRF` for all callers: reading/parsing a body in
  it would break JSON handlers that parse their own body, and would widen the
  accepted token transport everywhere. Keep the form-field acceptance local
  to the backup handler.
- `req.ParseForm()` calls `ParseMultipartForm` only for multipart; for
  URL-encoded it reads the body. Set `MaxBytesReader` **before** parsing, and
  do not read the body at all on the header path (existing tests and the
  streaming `writeGrainBackup` write-after-check order depend on it).
- Check the CSRF token before `authorizeGrainBackup` and `dropGrainRuntime`
  (same position as today); a wrong token must not stop the grain.
- The form must be appended to the document body before `submit()` in some
  browsers, and the hidden iframe must exist with the matching `name` before
  submission. Remove the form after submitting; delay iframe removal so the
  download can start.
- `open_grains.test.js`'s DOM stub has no form submission implementation until
  this step adds one; do not weaken the production guard to make the stub
  pass — implement the minimal `submit` behavior in `dom_stub.js`.
- Do not switch to `window.open` (popup blockers) or keep `response.blob()`
  (the memory regression this step fixes).
- A hidden iframe receiving a 403/500 JSON body cannot show the error to the
  user; do not add flaky `onload` heuristics, and note the limitation in the
  Implementation notes.
- `doc-check.sh` does not check `doc/plan-steps/`, but it does validate
  documented routes/commands elsewhere; update operator docs in the same
  commit as the code change.

## Implementation notes

- Server: `requireBackupCSRF` was added in `internal/server/main/backup.go`
  just above `handleGrainBackup` and replaces the `requireShellCSRF` call at
  the same point (after the live-session check, before `authorizeGrainBackup`
  and `dropGrainRuntime`). It checks `X-Tempest-CSRF` first without touching
  the body; when the header is empty it accepts only
  `application/x-www-form-urlencoded` (via `mime.ParseMediaType`, so a
  `; charset=utf-8` parameter passes), wraps the body in
  `http.MaxBytesReader(w, req.Body, 4096)`, parses it and compares
  `req.PostForm.Get("csrf")` in constant time. Wrong/missing/oversize token
  returns the same 403 JSON `{"error":"invalid or missing CSRF token"}` as
  `requireShellCSRF`; `requireShellCSRF` itself is unchanged.
- Tests `TestBackupAcceptsFormCSRF` and `TestBackupRejectsFormCSRF` live in
  `internal/server/main/backup_test.go`, built on the new
  `backupFormRequest` helper. The reject test covers five cases: missing
  field, wrong field, wrong content type (`text/plain`), missing content type
  and an oversize body (> 4096 bytes with a valid token in it); each asserts
  403, the JSON error message, no zip content type and that the grain
  container is still present (not stopped). RED proven by two mutations:
  restoring `requireShellCSRF` makes `TestBackupAcceptsFormCSRF` fail (403),
  and `got = want` makes `TestBackupRejectsFormCSRF` fail.
- JS shell: `downloadBackup` in `internal/server/embed/shell/state.js` is now
  a hidden form/iframe navigation POST. It requires `document`,
  `document.createElement`, `document.body.appendChild` and a non-empty
  `getCSRFToken()`, else dispatches `errors.backup_failed` and returns
  `false` (never touching fetch). It creates a hidden iframe named
  `tempest-backup-download-<counter>` (`aria-hidden="true"`, `display:none`),
  a hidden form (`method=post`, `action=/grain/<encoded id>/backup`,
  `target=<iframe name>`) with a hidden `csrf` input, appends both to
  `document.body`, submits the form, removes the form immediately and removes
  the iframe after `BACKUP_DOWNLOAD_CLEANUP_DELAY_MS` (60000) via `setTimeout`
  when available. No `fetch`/`rawFetch`, `response.blob`,
  `URL.createObjectURL`, `innerHTML` or `window.open`. The function stays
  `async` and exported so `open_grains.js`'s `void downloadBackup(row.id)`
  call site is unchanged. No `onload` error heuristic (accepted limitation:
  a rejected response is invisible in the hidden iframe; the missing-token
  path is the only user-visible error).
- `internal/server/embed/jstest/dom_stub.js`: `Node.submit()` sets
  `submitted = true` and dispatches a `submit` event.
- `internal/server/embed/jstest/open_grains.test.js`: the focused-tab test's
  backup assertions were replaced with DOM-level ones (wraps
  `document.createElement` to capture the form and iframe, asserts method,
  action, target/name match, hidden `csrf` input value `csrf-token`,
  `submitted === true`, form detached, iframe hidden and attached until the
  captured 60000 ms timer fires, and that no fetch hits `/backup`). A
  missing-CSRF check uses `configureAPI({csrf: ""})` and asserts
  `backup download failed`, then restores the token. The fake server's
  now-unused `/grain/<id>/backup` route and its `backupResponse`/`backupThrow`
  options were removed (as R3 permits).
- RED proven for the JS test by commenting out `form.submit()`: the test
  fails on `form.submitted`. The header-path Go tests, `TestBackupRequiresPost`
  and the e2e `TestJourneyBackupRestoreDataIntact` (which still sends
  `X-Tempest-CSRF`) pass unchanged.
- Operator docs updated in the code commit: `doc/backup.md` describes the
  header-or-form CSRF contract and the streaming form button; the
  `doc/develop/shell-bridge.md` backup sentence now mentions the `csrf` form
  field path.
- `internal/server/embed/jstest/string-allowlist.txt` gained the non-UI
  literals the new form code needs (`action`, `csrf`, `method`, `target`,
  `type`, `tempest-backup-download-`) in the existing DOM-attribute and
  name-prefix groups, so `TestJSNoHardcodedStrings` passes.
- `make check` passes (doc-check, Go suites, JS 158/158, e2e). No database
  schema change; importer and the `M7-05a` parity table untouched. The manual
  browser check was not run; the form/iframe contract is covered by the JS
  test and the server form-CSRF path by the Go tests.
