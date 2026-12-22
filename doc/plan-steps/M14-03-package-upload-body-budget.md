# M14-03 - Give package uploads a longer body read budget

Milestone: M14 - Security audit follow-ups
Plan item: M14.3 (follow-up audit finding 3)
Depends on: M13-08
Blocks: M14-05
Size: half a day
Status: implemented

## Context

Follow-up security audit of the M13 hardening fixes at commit `53d983d`
(2026-12-22). `M13-08` added `bodyReadDeadline` in
`internal/server/main/bodytimeout.go:52-70`, which sets a read deadline of
`requestBodyReadTimeout = 60 * time.Second` (`bodytimeout.go:24`) at request
start for every non-GET request that can carry a body, and clears it after
the handler returns. `POST /grain/restore` overrides it with
`restoreBodyReadTimeout = 15 * time.Minute` (`bodytimeout.go:29`) through
`setRestoreBodyDeadline` (`bodytimeout.go:90-98`), called from
`receiveRestoreUpload` (`internal/server/main/restore.go:195-198`).

`POST /shell/api/packages/install` (`handleShellInstallPackage` in
`internal/server/main/shell_bridge_apps.go:158-233`) uploads the raw `.spk`
body with a cap of `installURLMaxSize = 200 MiB` (`internal/server/main/market.go:233`).
It bounds the body with `http.MaxBytesReader(w, req.Body, installURLMaxSize)`
at `shell_bridge_apps.go:202` and reads it through
`installPackageFromReader(req.Context(), sess, req.Body, global, force)` at
`:203`. The JS shell uploads the `File` as the raw request body in
`installPackageFile` (`internal/server/embed/shell/state.js:2122-2145`).

Because the package upload has no longer override, the middleware's 60 s
total body-read budget applies: any upload slower than about 28 Mbit/s, or
any upload with a >60 s pause, now fails with a read timeout (surfacing as
"invalid package"). Before M13-08 it had no deadline. This is an
availability regression for installing app packages on slow or self-hosted
links; restore already has the override.

Relevant test infrastructure:

- `internal/server/main/bodytimeout_test.go` has
  `TestRestoreOverridesBodyDeadline` (lines 216-279), which uses a real
  `httptest.NewServer(srv.Handler())`, shrinks the two package vars, writes
  the body through an `io.Pipe` with an explicit `ContentLength` and pauses
  between halves to prove the override is effective.
- `internal/server/main/shell_bridge_apps_test.go` has
  `shellTestSPKBytes(t, title, version)` (`:26`) to build a valid signed
  `.spk` in-process and `shellAppsUpload` (`:90`) for requests.
- `seedRestoreApp`, `newTestServer`, `addLiveSession`, `csrfFor` are the
  existing session/CSRF fixture helpers.

Line numbers are as of commit `53d983d`.

## Goal

A valid `POST /shell/api/packages/install` upload up to the existing 200 MiB
cap has an explicit longer read budget (15 minutes, matching restore) instead
of the ordinary 60 s deadline, while every other request keeps the 60 s
budget and the upload size cap is unchanged. Rejected requests (unauthorized,
visitor role, admin-only `global=true` by non-admin) still fail before the
longer deadline is granted.

## Requirements

R1. In `internal/server/main/bodytimeout.go`:

   - add a package variable
     `packageUploadBodyReadTimeout = 15 * time.Minute` with a comment
     explaining it matches the 200 MiB package upload cap like restore;
   - generalize the deadline override: add
     `setBodyReadDeadline(w http.ResponseWriter, d time.Duration) func()`
     (using `http.NewResponseController(w).SetReadDeadline(time.Now().Add(d))`,
     logging at debug for errors other than `http.ErrNotSupported`, and
     returning a no-op clear when unsupported). Make `setRestoreBodyDeadline`
     delegate to it with `restoreBodyReadTimeout` (or replace its callers
     with the general helper), keeping the existing restore behavior and
     tests intact.

R2. In `handleShellInstallPackage`
   (`internal/server/main/shell_bridge_apps.go`), after the session, CSRF,
   query-flag and role/global checks and immediately before
   `req.Body = http.MaxBytesReader(...)` / `installPackageFromReader(...)`,
   install the longer deadline:

   ```go
   clearDeadline := s.setBodyReadDeadline(w, packageUploadBodyReadTimeout)
   defer clearDeadline()
   ```

   Requests refused earlier (401/403/400) must not get the longer deadline.
   Keep the 200 MiB cap, the response shapes and all other endpoints
   unchanged.

R3. Tests:

   - Add `TestPackageUploadOverridesBodyDeadline` (in
     `bodytimeout_test.go`, alongside `TestRestoreOverridesBodyDeadline`):
     assert `packageUploadBodyReadTimeout > requestBodyReadTimeout`; create a
     new test server with an installed/user fixture via existing helpers,
     build a valid `.spk` with `shellTestSPKBytes`, start a real
     `httptest.NewServer(srv.Handler())`, shrink `requestBodyReadTimeout` to
     100 ms and `packageUploadBodyReadTimeout` to 5 s (restore both in
     `t.Cleanup`), send `POST /shell/api/packages/install` with a live cookie
     and CSRF header, an explicit `ContentLength`, and write the body through
     an `io.Pipe` in two halves with a 400-500 ms pause; assert 200 and that
     the package installed. Mirror the restore test's transaction/cleanup
     discipline so the in-memory test DB is not left with an open
     transaction.
   - Add a test that an ordinary request still uses the 60 s variable (the
     existing `TestHandlerAppliesBodyReadDeadline` already covers the
     middleware; keep it passing).
   - Confirm `TestRestoreOverridesBodyDeadline` still passes after the helper
     is generalized.

R4. Update the read-deadline bullet in `doc/hardening.md` (currently around
   lines 88-98) to say that package uploads (`POST /shell/api/packages/install`,
   up to 200 MiB) also get 15 minutes via `packageUploadBodyReadTimeout`,
   like restores, while ordinary request bodies keep 60 s.

## Design

```go
var (
    requestBodyReadTimeout       = 60 * time.Second
    restoreBodyReadTimeout       = 15 * time.Minute
    packageUploadBodyReadTimeout = 15 * time.Minute
)

// setBodyReadDeadline overrides the middleware's ordinary body deadline for
// the rest of the handler and returns a function that clears it.
func (s *server) setBodyReadDeadline(w http.ResponseWriter, d time.Duration) (clear func()) {
    rc := http.NewResponseController(w)
    if err := rc.SetReadDeadline(time.Now().Add(d)); err == nil {
        return func() { _ = rc.SetReadDeadline(time.Time{}) }
    } else if !errors.Is(err, http.ErrNotSupported) {
        s.log.Debug("body read deadline not supported", "error", err)
    }
    return func() {}
}
```

`handleShellInstallPackage` calls the helper once its authorization checks
pass. The middleware still sets the ordinary deadline at request start; the
handler's later `SetReadDeadline` resets it to the longer value, and both
defers clear it to zero on return.

## Steps

1. Add the new timeout variable and general deadline helper in
   `bodytimeout.go`; have restore use it.
2. Wire `clearDeadline` into `handleShellInstallPackage` before the body read.
3. Add the slow-upload test for package install; adjust restore if the helper
   rename requires it.
4. Update `doc/hardening.md`.
5. Run focused tests, the package suite and `make check`.

## Tests

- `TestPackageUploadOverridesBodyDeadline` (new): slow two-part upload with
  the ordinary deadline far shorter than the pause succeeds under
  `packageUploadBodyReadTimeout` and installs the package.
- `TestRestoreOverridesBodyDeadline` (existing) still passes.
- `TestHandlerAppliesBodyReadDeadline` (existing) still passes, proving
  ordinary JSON POSTs stay on `requestBodyReadTimeout`.
- Existing shell package install tests (`shell_bridge_apps_test.go`) still
  pass.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l internal/server/main/bodytimeout.go internal/server/main/bodytimeout_test.go internal/server/main/shell_bridge_apps.go internal/server/main/restore.go`
  reports nothing.
- `go test ./internal/server/main -run 'TestPackageUploadOverridesBodyDeadline|TestRestoreOverridesBodyDeadline|TestHandlerAppliesBodyReadDeadline|TestShellInstall' -count=1`
  passes.
- `go test ./internal/server/main -count=1` (use a longer `-timeout` if the
  slow install tests exceed Go's default 10 minute timeout; `-skip 'Install'`
  is not acceptable for the final check of this step because the upload
  handler is under test) and `make check` pass.
- `./scripts/doc-check.sh` passes.

## Pitfalls

- The override must be installed **after** the session/CSRF/role checks and
  **before** the first read of `req.Body` (`MaxBytesReader` itself only wraps;
  `installPackageFromReader` reads). Putting it earlier lets a rejected
  request pin a connection for 15 minutes.
- `httptest.ResponseRecorder` returns `http.ErrNotSupported` from
  `SetReadDeadline`; a slow-upload test must use `httptest.NewServer` over
  `srv.Handler()` and a real socket, like `TestRestoreOverridesBodyDeadline`.
- The deadline is a total read budget, not an inactivity timer; repeating the
  pattern from restore matches the existing design. Do not raise
  `requestBodyReadTimeout` (that would weaken the DoS control on small JSON
  endpoints).
- `shellTestSPKBytes` builds a valid `.spk` in process; do not depend on
  `_build/test-app.spk` or `spk` on PATH.
- Keep the helper's `ErrNotSupported` handling (handler unit tests with a
  recorder depend on it) and clear the deadline with `defer`.
- Do not leave a transaction open in the test fixture: the test DB is
  in-memory SQLite and a second pooled connection sees an empty database.
- This step and `M14-05` both edit `server.go`/`restore.go` area; `M14-05`
  depends on this step to avoid a conflicting parallel change.

## Implementation notes

- `internal/server/main/bodytimeout.go`: package var
  `packageUploadBodyReadTimeout = 15 * time.Minute` (line 35, comment names
  the 200 MiB `installURLMaxSize` cap), and the generalised
  `setBodyReadDeadline(w, d) (clear func())` (line 96) that logs non-
  `ErrNotSupported` errors at debug and returns a no-op clear when the writer
  cannot set a read deadline. `setRestoreBodyDeadline` (line 108) is kept as a
  thin wrapper delegating to it with `restoreBodyReadTimeout`, so the restore
  caller in `receiveRestoreUpload` and `TestRestoreOverridesBodyDeadline` are
  unchanged. No deviation from R1.
- `internal/server/main/shell_bridge_apps.go`: `handleShellInstallPackage`
  installs the longer deadline at line 203, after the session, CSRF, query
  flag parsing, transaction/role and `global` admin checks and immediately
  before `http.MaxBytesReader` / `installPackageFromReader`, with
  `defer clearDeadline()`. Refused requests never reach it. The 200 MiB cap
  and response shapes are unchanged.
- `internal/server/main/bodytimeout_test.go`: `TestPackageUploadOverridesBodyDeadline`
  (line 290) uses `overrideDataDirs`, `openTestDB`, `addNamedAccount` (user
  `alice`), `newTestServer` + `t.Cleanup(srv.Release)`, `shellTestSPKBytes`,
  a real `httptest.NewServer(srv.Handler())`, shrunk `requestBodyReadTimeout`
  (100 ms) and `packageUploadBodyReadTimeout` (5 s) restored in `t.Cleanup`,
  a live session cookie + CSRF header, explicit `ContentLength` and an
  `io.Pipe` body written in two halves with a 500 ms pause. It asserts 200,
  the response package/app ids and a ready owner row via a short transaction
  closed before the request completes. RED proven by replacing the deadline
  call with a no-op: the upload failed 400 `invalid or unreadable package`.
  `TestRestoreOverridesBodyDeadline`, `TestHandlerAppliesBodyReadDeadline`
  and `TestShellInstallPackageUpload` pass unchanged.
- `doc/hardening.md`: the stalled-body bullet now says package uploads to
  `POST /shell/api/packages/install` (up to 200 MiB) get 15 minutes via
  `packageUploadBodyReadTimeout`, like restores; ordinary bodies keep 60 s.
  Updated in the code commit.
- Post-step line map (as of the M14-03 commit): `bodytimeout.go` var block
  lines 21-36, `setBodyReadDeadline` 96-104, `setRestoreBodyDeadline` 108-110;
  `shell_bridge_apps.go` deadline call at 203; `bodytimeout_test.go`
  `TestPackageUploadOverridesBodyDeadline` starts at 290. Later step
  `M14-05` should call `s.setBodyReadDeadline` for any new long-upload path
  and keep `packageUploadBodyReadTimeout`.
- DoD: `gofmt -l` clean on the four files; focused tests pass; full
  `internal/server/main` package passes (292 s) and `make check` passes
  (doc-check, Go suites, JS 158/158, e2e). No schema change, so importer and
  `M7-05a` parity table untouched. Next in plan order is `M14-04`.
