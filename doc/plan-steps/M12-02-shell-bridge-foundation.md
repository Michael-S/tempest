# M12-02 - Add the shell bridge foundation (bootstrap, session, CSRF)

Milestone: M12 - JavaScript web client migration
Plan item: M12.2
Depends on: nothing
Blocks: M12-03, M12-04, M12-07, M12-11, M12-14, M12-16
Size: one day
Status: implemented

## Context

The wasm shell opens `/_capnp-api` (`internal/server/main/server.go`,
`Handler()` around the host route). That handler:

- checks `s.cfg.HTTP.allowedCapnpOrigin(req)`;
- calls `s.readUserSession(req)`;
- if the cookie is rejected (revoked/unknown) clears it;
- if there is no live login, calls `s.mintAnonymousSession(w, req)` (this is the
  only place guest accounts are created; it is rate limited by
  `s.anonLimiter` and writes a 30-day cookie);
- upgrades to Cap'n Proto RPC.

Existing JSON routes on the root host use `s.requireSession(w, req)` (401 on
no live session, clears a rejected cookie), `s.writeJSON(w, status, v)`,
`s.writeJSONError(w, status, msg)`, `s.csrfToken(sess)` and `s.checkCSRF` (the
latter reads a form field). `session.UserSession` carries the sealed cookie
payload and `session.IDKey` is the sessions-row key. `internal/common/types`
defines roles; `hasUser` is `role.Encompasses(types.RoleUser)`.

The JS shell will use a session-authenticated JSON/SSE bridge under
`/shell/api/`. The bridge contract is fixed in `00-index.md` ("M12 bridge
contract"): bootstrap mirrors the `/_capnp-api` guest minting, other endpoints
never mint, and every mutation requires the per-session CSRF token in the
`X-Tempest-CSRF` header.

## Goal

`GET /shell/api/bootstrap` works with a live session, a guest session and a
rejected cookie, returning the session JSON and CSRF token; a reusable
`requireShellSession`/CSRF guard is in place for all later bridge handlers; and
unauthenticated or CSRF-less requests get JSON errors, never HTML.

## Requirements

R1. Add `internal/server/main/shell_bridge.go` with:
   - `type shellSession struct { sess session.UserSession; accountID types.AccountID; ... }`
     or an equivalent small holder that the later endpoints use.
   - `func (s *server) handleShellBootstrap(w http.ResponseWriter, req *http.Request)`
     implementing `GET /shell/api/bootstrap`:
     * mirror the `/_capnp-api` session setup exactly: call
       `s.readUserSession(req)`; on `errSessionRejected` clear the cookie
       (`session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))`);
       on no live session call `s.mintAnonymousSession(w, req)` (429 with JSON
       error on `errAnonymousRateLimited`, 500 JSON error on other failures,
       keeping the cookie it sets); use the live session when present.
     * reject an unexpected `Origin` with 403 JSON using the same
       `s.cfg.HTTP.allowedCapnpOrigin(req)` check as `/_capnp-api` (a same-origin
       browser request passes; a missing Origin passes as the existing check
       does).
     * mint/read the CSRF token with `s.csrfToken(sess)`; return 200 JSON:
       ```json
       {"csrf":"...","hasUser":true,"isAdmin":false,"isAnonymous":false,
        "locale":"en","demoBannerText":"","demoResetInterval":"","offline":false}
       ```
       `hasUser`/`isAdmin` come from `tx.CredentialRole(sess.Credential)`; `locale`
       from `requestLocale(req)`; demo banner text/interval from
       `demoBannerInfo(s.settings)`; `offline` from `s.offlineModeEnabled()`.
       Read settings before opening the role transaction (the layered settings
       source queries the database; see the M5-07 note in `external-api.go`).
   - `func (s *server) requireShellSession(w http.ResponseWriter, req *http.Request) (session.UserSession, types.AccountID, bool)`:
     uses `readUserSession`; on a rejected cookie clears it and writes 401 JSON
     `{"error":"authentication required"}`; on any other error does the same
     (log the internal error); on success returns the session. It must not mint
     a guest.
   - `func (s *server) requireShellCSRF(w http.ResponseWriter, req *http.Request, sess session.UserSession) bool`:
     for non-GET/HEAD/OPTIONS methods compares `req.Header.Get("X-Tempest-CSRF")`
     with `s.csrfToken(sess)` using `subtle.ConstantTimeCompare`; on mismatch or
     empty token writes 403 JSON `{"error":"invalid or missing CSRF token"}` and
     returns false. GET/HEAD/OPTIONS pass without the header.
   - `func (s *server) registerShellBridge(r *mux.Router)` (or direct route
     registrations in `server.go`) that registers `GET /shell/api/bootstrap` on
     `r.Host(s.cfg.HTTP.RootDomain)`.

R2. Register the bootstrap route in `server.go`'s `Handler()` before the
   catch-all static file route, next to the other root-host JSON routes. Do not
   alter `/_capnp-api`; the old shell continues to use it.

R3. Every bridge response uses `s.writeJSON`/`s.writeJSONError` (JSON, no-store).
   Do not use `http.Error` from bridge handlers.

R4. Add `internal/server/main/shell_bridge_test.go` using the existing test
   helpers (`newTestServer`, `serveHTTP`/`httptest`, `sessions_helper_test.go`'s
   cookie helpers where useful):
   - `TestShellBootstrapGuestMintsSession`: a request with no cookie gets 200,
     `isAnonymous=true`, `hasUser=false`, a non-empty `csrf`, and a `Set-Cookie`
     header; a second request with that cookie reuses the same guest session
     (no second mint: count sessions/accounts or check the returned cookie).
   - `TestShellBootstrapLiveSession`: a logged-in user's session returns
     `hasUser=true` and `isAdmin` matching its role; no guest cookie is written.
   - `TestShellBootstrapRejectedCookieCleared`: a cookie whose session row is
     revoked/unknown gets a clearing `Set-Cookie` and falls back to a guest
     session (or returns 200 with guest fields), mirroring `/_capnp-api`.
   - `TestShellBootstrapRateLimited`: with the limiter exhausted for the test
     IP, bootstrap returns 429 JSON without creating an account.
   - `TestShellRequireSessionRejectsAnonymousCount`: a request with no cookie to
     a guarded test endpoint returns 401 JSON `{"error":"authentication required"}`.
   - `TestShellMutationRequiresCSRF`: a POST test handler wrapped with
     `requireShellSession` + `requireShellCSRF` rejects a missing/wrong header
     with 403 JSON and accepts the token returned by bootstrap.
   - `TestShellBridgeErrorShape`: all failure responses are valid JSON with an
     `error` string and no HTML.

R5. Update `doc/develop/testing.md` or `doc/develop/ci.md` with one short note:
   bridge tests are ordinary host Go tests; browser-side JSON usage is covered
   by the JS tests introduced in later steps.

## Design

Extract the guest-minting/session decision from the `/_capnp-api` handler into a
small helper only if that keeps the two handlers identical: for example
`func (s *server) shellSessionForRequest(w http.ResponseWriter, req *http.Request, mintGuest bool) (session.UserSession, bool)`
used by both `/_capnp-api` and bootstrap, with `mintGuest=false` for all other
bridge endpoints. The helper owns cookie clearing and the guest rate-limit
mapping so bootstrap cannot drift from `/_capnp-api`.

CSRF is checked in the header rather than a form field because the shell sends
JSON. The token is the existing per-session `sessions.csrfToken` (created on
first bootstrap for older sessions), so admin pages and the shell share one
server-side secret. A GET/HEAD/OPTIONS request is read-only; all state changes
in later steps use POST/DELETE and pass through the guard.

Keep the bridge in `servermain` (not a new package) so it can call unexported
server helpers and use the existing test server. Later bridge files
(`shell_bridge_grains.go`, `shell_bridge_sharing.go`, etc.) live beside this
one and share these helpers.

## Steps

1. Add the session/CSRF/bootstrap helpers and route registration in
   `shell_bridge.go` and `server.go`.
2. Add `shell_bridge_test.go` with the named tests; run them.
3. Update the developer doc note.
4. Run the Definition of done, commit on `step/M12-02-shell-bridge`,
   update the index row, and merge to `main`.

## Tests

Named in R4: `TestShellBootstrapGuestMintsSession`,
`TestShellBootstrapLiveSession`, `TestShellBootstrapRejectedCookieCleared`,
`TestShellBootstrapRateLimited`, `TestShellRequireSessionRejectsAnonymousCount`
(rename to `TestShellRequireSessionRejectsMissingSession` if the name is
confusing; the behaviour is what matters), `TestShellMutationRequiresCSRF`,
`TestShellBridgeErrorShape`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(Bootstrap|RequireSession|MutationRequiresCSRF|BridgeErrorShape)' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes (the wasm shell still compiles).
- `./scripts/doc-check.sh` passes.
- Commit `M12-02: add shell bridge session, bootstrap and CSRF foundation` on
  branch `step/M12-02-shell-bridge`; flip the Progress row; merge to `main`.
- No schema change, so no legacy-import parity mapping is required.

## Pitfalls

- Do not call `requireSession` for bootstrap: it writes plain-text 401 and does
  not mint a guest. Use the `/_capnp-api` logic and JSON errors.
- `mintAnonymousSession` writes the cookie to `w`; do not overwrite headers
  after calling it and do not call it on non-bootstrap endpoints.
- The layered settings source (`demoBannerInfo(s.settings)`) opens a database
  connection; read it before `tx` from `db.BeginTx` on in-memory test databases
  or the second connection sees no tables (see `external-api.go`'s M5-07 note).
- `session.IDKey` is the sessions-table key; use it for `csrfToken` and never
  compare raw cookie bytes.
- `allowedCapnpOrigin` accepts a missing Origin; keep that behaviour so tests
  and non-browser clients behave like `/_capnp-api`. Do not add a second
  origin rule that breaks same-origin fetch.
- A guest session is a real live session: `requireShellSession` must accept it,
  and feature handlers gate on `hasUser`/role themselves.

## Implementation notes

Implemented on `main` (`21bc767` plus this docs commit).

- `internal/server/main/shell_bridge.go` holds `shellSession` (the later
  endpoints' holder, currently declared for M12-03+),
  `shellSessionForRequest(w, req, mintGuest)`, `handleShellBootstrap`,
  `requireShellSession`, `requireShellCSRF` and `registerShellBridge`.
  `shellSessionForRequest` is the shared session decision: a live session wins,
  a rejected cookie is cleared, and only `mintGuest=true` mints a guest through
  `mintAnonymousSession`. `server.go`'s `/_capnp-api` handler now calls it too
  (behaviour unchanged; the response text and status mapping stay the same), so
  bootstrap cannot drift from the capnp entry point.
- `GET /shell/api/bootstrap` is registered on the root host before the static
  catch-all via `s.registerShellBridge(r)`. It rejects an unexpected `Origin`
  with 403 JSON using `allowedCapnpOrigin`, mirrors the guest mint (429 JSON on
  `errAnonymousRateLimited`, 500 JSON on other failures, preserving the guest
  cookie), then returns `csrf`, `hasUser`, `isAdmin`, `isAnonymous`, `locale`,
  `demoBannerText`, `demoResetInterval` and `offline`. Settings
  (`demoBannerInfo`, `offlineModeEnabled`) are read before any transaction; the
  role comes from `tx.CredentialRole` (`role.Encompasses(types.RoleUser)` /
  `RoleAdmin`).
- `requireShellSession` answers 401 JSON `{"error":"authentication required"}`
  for missing/rejected/dead sessions, clears a rejected cookie, and never mints.
  `requireShellCSRF` passes GET/HEAD/OPTIONS and otherwise compares the
  `X-Tempest-CSRF` header to `csrfToken(sess)` in constant time (403 JSON on
  mismatch/empty; a token-read failure is logged and answered 500 JSON). All
  bridge responses use `writeJSON`/`writeJSONError`; no `http.Error` and no
  HTML.
- `doc/develop/testing.md` gained the R5 note: bridge tests are ordinary host
  Go tests in `internal/server/main/shell_bridge_test.go`; browser-side JSON
  usage is covered by later JS tests.
- Tests (all in `shell_bridge_test.go`): `TestShellBootstrapGuestMintsSession`,
  `TestShellBootstrapLiveSession` (user/admin/visitor subtests),
  `TestShellBootstrapRejectedCookieCleared`, `TestShellBootstrapRateLimited`,
  `TestShellRequireSessionRejectsMissingSession`,
  `TestShellMutationRequiresCSRF` (missing/wrong token, valid token, GET
  without header, guest session accepted) and `TestShellBridgeErrorShape`.
  RED was not separately mutation-proven for this step.
- DoD: the named tests, `./scripts/run-tests.sh -count=1`, `make build` and
  `./scripts/doc-check.sh` pass. One full-suite run hit the pre-existing
  `TestConnectProxiesBytes` `TempDir` cleanup flake; it passed on rerun and the
  full suite then passed green.
- No schema/capnp change, so no legacy-import parity mapping is required.
