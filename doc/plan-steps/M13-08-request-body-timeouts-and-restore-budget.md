# M13-08 - Bound request body reads and restore temp usage

Milestone: M13 - Security audit hardening
Plan item: M13.8 (audit finding 6)
Depends on: nothing
Blocks: nothing
Size: one day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). Listener timeouts
(`internal/server/main/listeners.go:170-176`) deliberately set
`ReadHeaderTimeout: 10s`, `IdleTimeout: 120s` and leave `ReadTimeout: 0`,
`WriteTimeout: 0` for streaming uploads/downloads. Handlers that read a
request body have per-body size limits (`MaxBytesReader` or
`io.LimitReader`), but no read deadline: a client can hold a connection open
indefinitely by trickling bytes. Any endpoint that parses a body is affected,
including guest-session-readable ones (a guest identity is cheap and the
`POST /shell/api/*` endpoints read small JSON bodies). There is also no bound
on concurrent `/grain/restore` uploads: each authenticated user-role request
can create a temp file up to `maxRestoreArchiveBytes` (2 GiB,
`restore.go:31-38`) and the body is copied to disk by
`receiveRestoreUpload` (`restore.go:181-212`) with no global slot limit.

Existing relevant code:

- `handleGrainRestore` (`internal/server/main/restore.go:81-150`) reads the
  session, requires the user role, then calls `receiveRestoreUpload`.
- `receiveRestoreUpload` checks `Content-Length` and streams with
  `io.LimitReader` but sets no deadline.
- `httptest.ResponseRecorder` does not implement `SetReadDeadline`; real
  servers do through `http.ResponseController` (wrappers in this package
  implement `Unwrap()`, see `interfacemetrics.go:347` and
  `apitoken.go:373`).
- `listeners_test.go:184-188` pins the server timeouts at 0 deliberately;
  do not change the `http.Server` fields.

Line numbers are as of commit `1efc46f`.

## Goal

Every request that carries a body is subject to a read deadline so a stalled
client cannot pin a handler goroutine indefinitely; large restore uploads get
a longer, explicit budget. Concurrent restore uploads are capped so a small
number of requests cannot fill the temp filesystem with 2 GiB files. Normal
uploads, streaming responses and all existing tests continue to work.

## Requirements

R1. Add a middleware `bodyReadDeadline(next http.Handler) http.Handler` in a
   new file `internal/server/main/bodytimeout.go` (package `servermain`) and
   wire it into the chain in `server.go:986` (inside `checkExternalHost`,
   next to `rootOriginGate`/`languageOverride`). Apply only when the request
   can carry a body (not `GET`/`HEAD`/`OPTIONS`, and not
   `req.Body == nil || req.Body == http.NoBody || req.ContentLength == 0`):

   ```go
   rc := http.NewResponseController(w)
   if err := rc.SetReadDeadline(time.Now().Add(requestBodyReadTimeout)); err == nil {
       defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
   }
   next.ServeHTTP(w, req)
   ```

   `requestBodyReadTimeout` is a package `var` defaulting to `60 * time.Second`
   so tests can shorten it; ignore the error from `SetReadDeadline` on
   `httptest.ResponseRecorder` (no deadline support) and log at debug only for
   unexpected types. Clearing the deadline after the handler returns is
   required for keep-alive connections.

R2. For restore, set/override a longer deadline before reading the body in
   `receiveRestoreUpload` (or at the top of `handleGrainRestore` after auth):
   `restoreBodyReadTimeout` as a package `var`, default `15 * time.Minute`;
   use `http.NewResponseController(w).SetReadDeadline(time.Now().Add(...))`
   and clear it with `defer` after the copy. This keeps slow-but-real 2 GiB
   restores viable while bounding a stuck upload. Ensure the deadline is
   restored to the middleware default/cleared so the connection's next
   request is not affected.

R3. Bound concurrent restore uploads on the server: add
   `restoreSlots chan struct{}` to `server` and initialise it in `newServer`
   (`server.go:272-360`) with `make(chan struct{}, restoreMaxConcurrent)` and
   a package constant/var `restoreMaxConcurrent = 2`. In `handleGrainRestore`,
   after the session/role check and before `receiveRestoreUpload`:

   ```go
   select {
   case s.restoreSlots <- struct{}{}:
       defer func() { <-s.restoreSlots }()
   default:
       s.respondRestoreError(w, restoreErr(http.StatusTooManyRequests,
           "too many restores in progress; try again later"))
       return
   }
   ```

   A request refused for capacity must not read the body, create a temp file
   or create a grain. `newTestServer` builds the server through `newServer`,
   so the slot exists; if any test builds a bare `&server{}` and calls restore,
   guard nil or (preferred) keep the constructor invariant and add a test that
   `newTestServer` initialises it.

R4. Do not change `maxRestoreArchiveBytes`, `maxRestoreFileBytes`,
   `maxRestoreMetadataBytes`, `io.LimitReader` use, zip-slip checks, or
   `http.Server.ReadTimeout`/`WriteTimeout` (those stay 0 per
   `listeners_test.go`). Keep the temp file cleanup (`defer os.Remove`).

R5. Apply the body deadline to all mutating root-host handlers through the
   middleware, not by editing every handler. If a handler needs a longer
   deadline than 60s (restore is the known one), it overrides via
   `ResponseController` and clears it; document any other override.

## Design

Why `ResponseController` and not `http.Server.ReadTimeout`: `ReadTimeout`
applies from connection accept to body end and cannot be overridden per
handler; restore legitimately needs minutes while JSON POSTs need seconds.
`SetReadDeadline` sets an absolute deadline on the underlying connection and
returns `ErrNotSupported` for recorders; ignoring that error keeps `serveHTTP`
unit tests working. The middleware only sets a deadline when a body exists,
so normal GET page loads and SSE streams are unaffected.

A connection whose handler never reads the body is still affected only if it
eventually reads; net/http discards unread bodies on keep-alive, which also
respects the deadline. The clear-deadline defer matters for pipelined/keepalive
requests on the same connection: never leave a past deadline set after the
response completes.

For restore capacity, a channel semaphore is O(1) and non-blocking: the
second concurrent upload gets 429 immediately rather than tying up another
goroutine waiting for a slot. Two slots bound temp usage at roughly
`2 * maxRestoreArchiveBytes`; the constant can be tuned later without changing
the handler contract. Because the slot is acquired after role auth, a visitor
cannot occupy a slot.

## Steps

1. Add `bodytimeout.go` with the middleware, timeout vars and the restore
   override helper (or implement the override in `restore.go`).
2. Wire the middleware in `server.go:986` (order relative to `rootOriginGate`
   is not security-critical; put it inside `checkExternalHost` so rejected
   Hosts do not allocate a deadline).
3. Add `restoreSlots` to `server` and initialise in `newServer`; acquire in
   `handleGrainRestore`; implement the deadline override in
   `receiveRestoreUpload`.
4. Add tests below; update `restore_test.go` helpers if the response status
   expectations need a 429 case.

## Tests

- `TestBodyReadDeadlineAbortsSlowBody`: start an `httptest.NewServer` over a
  small handler wrapped in `srv.bodyReadDeadline` (or the full `Handler()`),
  temporarily set `requestBodyReadTimeout = 50 * time.Millisecond` (restore in
  `t.Cleanup`), send a request with a body reader that writes one byte and
  blocks; assert the handler's read returns an error/connection closes within
  a couple of seconds, not the test timeout. Do not mutate this var in a
  t.Parallel test.
- `TestBodyReadDeadlineAllowsNormalBody`: the same server with a normal short
  body reaches the handler and returns 200; `httptest.NewRecorder` tests in
  the package (no deadline support) still pass.
- `TestRestoreConcurrencyLimit`: with `srv.restoreSlots = make(chan struct{},
  1)` and the slot manually filled, a valid restore request returns 429 and
  creates no grain/temp file; after releasing the slot the same request
  returns 201 (using `seedRestoreApp`/`validBackupZip` fixtures in
  `restore_test.go`).
- `TestRestoreSlotReleasedOnError`: a request that acquires the slot and then
  fails validation (e.g. bad zip) releases the slot so the next valid request
  succeeds; assert `len(srv.restoreSlots) == 0`.
- `TestRestoreOverridesBodyDeadline`: unit-test the helper that computes the
  longer deadline (or assert the configured var is greater than
  `requestBodyReadTimeout` and used by the restore path). If a real slow
  upload test is flaky, test the deadline setter seam rather than sleeping.
- Run `go test ./internal/server/main/ -run 'TestRestore|TestBodyReadDeadline' -count=1`.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l` clean on touched files.
- `go test ./internal/server/main/ -run 'TestRestore|TestBodyReadDeadline' -count=1`
  passes, including `-race` where cheap.
- `go test ./internal/server/main/ -count=1` and `./scripts/run-tests.sh`
  pass.
- `make check` passes.

## Pitfalls

- `httptest.ResponseRecorder` returns `http.ErrNotSupported` from
  `SetReadDeadline`; returning an error from that call would break every
  handler test. Ignore it (optionally debug-log) and go on.
- Do not set a read deadline on SSE/websocket upgrades or long-lived GETs:
  filter by method and body presence. The restore handler overrides only while
  reading its body and clears it afterwards.
- A `defer rc.SetReadDeadline(time.Time{})` in the middleware runs after the
  handler; if the handler hijacks or the connection is already closed, ignore
  the error.
- `ContentLength == -1` (chunked/unknown) must still get a deadline; only
  skip when it is exactly 0 with no body. Some `httptest.NewRequest` bodies
  set ContentLength; keep the body-nil checks as well.
- Channel acquisition must be non-blocking (`select` with `default`) so an
  exhausted server fails fast with 429; a blocking acquire would let many
  requests park goroutines and defeat the DoS bound.
- `newServer` is the only initializer used by `newTestServer`; if you add a
  field, grep for `&server{` in tests before assuming no direct construction
  reaches restore.
- Do not lower/raise the listener timeouts to "fix" this; the streaming
  rationale in `listeners.go` and the assertions in `listeners_test.go` are
  intentional.
- Keep the 429 body shape consistent with `restoreErr` / `respondRestoreError`
  so the shell shows a useful message instead of a raw HTML error.

## Implementation notes

Implemented as written. `internal/server/main/bodytimeout.go` holds
`requestBodyReadTimeout` (60 s), `restoreBodyReadTimeout` (15 min),
`restoreMaxConcurrent` (2), the `bodyReadDeadline` middleware and the
`setRestoreBodyDeadline` helper; `server.restoreSlots` is added to `server`
and initialised in `newServer`. The middleware is wired in `server.go`'s
`Handler()` inside `checkExternalHost`, between `checkExternalHost` and
`rootOriginGate`. `handleGrainRestore` acquires the slot non-blockingly after
the session/role check (429 via `respondRestoreError`; no body read, temp
file or grain) and `receiveRestoreUpload(w, req)` sets and clears the longer
deadline around the copy. `http.Server.ReadTimeout`/`WriteTimeout` remain 0 and
the restore size limits and zip checks are unchanged.

Tests added: `TestBodyReadDeadlineAbortsSlowBody`,
`TestBodyReadDeadlineAllowsNormalBody`,
`TestBodyReadDeadlineClearsAfterHandler`, `TestHandlerAppliesBodyReadDeadline`,
`TestRestoreOverridesBodyDeadline`, `TestRestoreConcurrencyLimit` and
`TestRestoreSlotReleasedOnError` (plus the `countAccountGrains` helper in
`restore_test.go`, which closes its transaction so an in-memory test DB does
not hand the next request an empty connection). RED was proven by six
compiling mutations: a far-future deadline value (slow-body test fails),
removing the middleware's clear `defer` (clear test fails), removing the
restore override (slow restore fails), removing the slot acquire (429 test
fails), removing the slot release (released-on-error test fails) and unwiring
the middleware from `Handler()` (wiring test fails).

Notes on two extra tests beyond the step's list: a keep-alive timing test could
not prove the clear-after-handler requirement because Go's HTTP server resets
the read deadline before reading the next request header, so
`TestBodyReadDeadlineClearsAfterHandler` uses a recording `ResponseWriter`
that captures the `SetReadDeadline` calls; and `TestHandlerAppliesBodyReadDeadline`
drives a real root-host JSON POST (stalled mid-body through
`/shell/api/login/email`) to prove the middleware is actually wired. The
manual DoD is covered by these in-process tests. `doc/hardening.md` gained a
bullet under "What the sandbox protects against". No database schema change,
so the legacy importer and `M7-05a` parity table are untouched. `make check`
passes.

Follow-up (M14): this step's 60 s body deadline also capped the 200 MiB
`POST /shell/api/packages/install` upload, and its global 2-slot restore
semaphore let one account occupy both restore slots for up to 15 minutes.
`M14-03` (implemented) added a longer package-upload budget via
`packageUploadBodyReadTimeout` and the generalised `setBodyReadDeadline`
helper, and `M14-05` (implemented) added a per-account restore cap while
keeping the global cap.
