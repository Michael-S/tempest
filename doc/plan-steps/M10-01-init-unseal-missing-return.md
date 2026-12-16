# M10-01 - Add the missing return in the `/_sandstorm-init` error path

Milestone: M10 - Best-practices review
Plan item: M10.1 (review finding 1, high)
Depends on: nothing
Blocks: nothing
Size: 1-2 hours
Status: implemented

## Context

`internal/server/main/server.go:413` builds the router in `(*server).Handler()`.
The grain-UI route (`ui-{subdomain}.example.com`) handles the shell's
`sandstorm-sid` query token at `server.go:450-478` (as of commit `a39ffae`,
2026-12-16):

```go
case querySid && req.URL.Path == "/_sandstorm-init":
    // Only a local redirect path is acceptable.
    if !isLocalRedirectPath(query.Get("path")) {
        http.Error(w, "invalid redirect path", http.StatusBadRequest)
        return
    }
    // Transfer the token from query params to cookie:
    err := sess.Unseal(s.sessionStore, session.Payload{
        CookieName: sess.CookieName(),
        Data:       query.Get("sandstorm-sid"),
    })
    if err != nil {
        w.WriteHeader(http.StatusUnauthorized)
        s.log.Debug("Access to grain UI denied.",
            "error", err,
            "reason", "unsealing sandstorm-sid failed",
        )
    }
    // The shell puts the browser tab's id in the query...
    sess.TabID = tabIDFromQuery(query.Get("sandstorm-tab"))
    session.WriteCookie(s.sessionStore, w, sess, s.cfg.HTTP.isHTTPS(req))
    http.Redirect(w, req, query.Get("path"), http.StatusSeeOther)
```

The `if err != nil` branch is missing a `return`. After writing 401 the handler
still seals the zero/invalid `GrainSession` into a response cookie and calls
`http.Redirect` (which sets `Location` and writes a redirect body; the status
stays 401 because the header was already written, so the result depends on
`http.ResponseWriter` write-order semantics). This is a control-flow defect in
a security-sensitive path.

Existing tests that touch this route:

- `internal/server/main/tabid_test.go` — `sandstormInit` helper seals a valid
  token; tests cover tab-id round trip, generated tab id, and garbage tab id.
- `internal/server/main/server_test.go:516` — `TestInitRejectsExternalRedirect`
  covers the `path` check with a **valid** token.

There is no test for an invalid/unsealable `sandstorm-sid`.

`session.GrainSession.Unseal` is in `internal/server/session/grain.go:15`;
`session.WriteCookie` is in `internal/server/session/store.go:191-215`
(`Seal` then `http.SetCookie`, returns error).

## Goal

An unsealable `sandstorm-sid` on `/_sandstorm-init` produces a clean 401 with
no `Set-Cookie` for the grain session, no `Location` header, and no redirect
body. A regression test proves it.

## Requirements

R1. In `internal/server/main/server.go`, the `if err != nil` branch at
   `server.go:464-470` must terminate the handler: add `return` after logging.
   Replace the bare `w.WriteHeader(http.StatusUnauthorized)` with
   `http.Error(w, "invalid session token", http.StatusUnauthorized)` (or keep
   `WriteHeader` + a short body; `http.Error` is consistent with the rest of
   this handler) so the response is a normal 401 with a plain-text body.
   Do not call `session.WriteCookie` or `http.Redirect` on this path.

R2. Keep the success path unchanged: a valid token still sets the grain session
   cookie, stores `TabID` from `sandstorm-tab` (generated when absent), and
   responds 303 to `path`.

R3. Add a regression test `TestInitRejectsInvalidSID` in
   `internal/server/main/tabid_test.go` (or `server_test.go`) that sends
   `GET http://ui-abc.example.com/_sandstorm-init?sandstorm-sid=not-a-valid-token&path=%2F`
   through `srv.Handler()` and asserts:
   - status is `http.StatusUnauthorized`;
   - the response has no cookie named `session.GrainSession{}.CookieName()`
     (`"sandstorm-grain-session"`);
   - `Location` is empty;
   - the body does not contain the redirect target in an HTML redirect (or
     simply assert the body is the 401 message, not a redirect page).

   Use the existing `newTestServer`/`openTestDB` helpers and `httptest`.
   Do not reuse `sandstormInit` for the invalid case; it always seals a valid
   token.

## Design

The minimal fix is one `return`. The only subtlety is response ordering: once
`WriteHeader` has been called, `Set-Cookie` and `Location` can still be added
to the header map but the status cannot change; a test that only asserts
`rec.Code == 401` would pass even with the bug. Therefore the test **must**
also assert no grain-session cookie and no `Location`.

## Steps

1. Edit `internal/server/main/server.go:464-470`: add the `return` and switch
   to `http.Error` (keeps the debug log).
2. Add `TestInitRejectsInvalidSID` to `internal/server/main/tabid_test.go`.
3. Run `gofmt` on the touched files and the tests below.
4. Commit on `step/M10-01-init-unseal-return` as
   `M10-01: return after rejecting an invalid sandstorm-sid`.

## Tests

- `TestInitRejectsInvalidSID` — asserts 401, no grain-session cookie, no
  `Location`, and that the body is not a redirect page.
- Existing `TestTabIDFromQueryIsStored`, `TestTabIDGeneratedWhenAbsent`,
  `TestTabIDRejectsGarbage`, and `TestInitRejectsExternalRedirect` must still
  pass.

## Legacy import parity

No database schema or column change. `internal/server/database/legacy/import.go`
and the `M7-05a` parity table are untouched.

## Definition of done

- `go test ./internal/server/main -run 'TestInit|TestTabID' -count=1` passes
  and, with the fix reverted temporarily, `TestInitRejectsInvalidSID` fails
  (prove RED before keeping the fix).
- `make build` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass.
- Branch `step/M10-01-init-unseal-return` merged to `main`; set this file's
  `Status:` to `implemented` and add the `M10-01` row to the Progress table in
  `00-index.md`.

## Pitfalls

- `http.Error` sets `Content-Type` and writes the body; if you want only a
  header, keep `WriteHeader`. Either way, the `return` is the actual fix.
- A test that checks only `rec.Code` will pass on the buggy tree because the
  401 header is written first. Always assert the cookie and `Location` too.
- Do not call `session.WriteCookie` before deciding the response is valid;
  its error is currently ignored, which is handled separately in `M10-13`.
- Preserve the existing debug log fields (`error`, `reason`) so operators keep
  the same diagnostics.

## Implementation notes

- `internal/server/main/server.go:464-471`: the unseal failure branch now calls
  `http.Error(w, "invalid session token", http.StatusUnauthorized)` and returns
  after the existing debug log (fields `error`, `reason` unchanged). The
  success path (cookie seal, TabID, 303) is untouched.
- Line-number shift: everything after line 468 in `server.go` moved down by one
  line; `session.WriteCookie` is now `server.go:476` (was 475 at `a39ffae`).
  `M10-13`'s references were updated to match.
- `TestInitRejectsInvalidSID` added in `internal/server/main/tabid_test.go`; it
  asserts 401, empty `Location`, no `sandstorm-grain-session` cookie, and a
  body that is not a redirect page.
- RED proof: reverting only this branch to `w.WriteHeader(401)` without
  `return` made `TestInitRejectsInvalidSID` fail (Location `/` and an
  `<a href="/">See Other</a>` body), while the code still compiled; restoring
  the fix made `go test ./internal/server/main -run 'TestInit|TestTabID'
  -count=1` pass.
- No schema change, so the legacy importer and the `M7-05a` parity table are
  untouched.
- Verification: `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass (shellcheck not
  installed here).
