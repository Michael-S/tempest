# M3-01 - Logout and session revocation

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.1
Depends on: M0-07 (cookie/HTTPS fixes)
Blocks: M3-02, M3-07b
Size: 2-3 days

## Context

Sessions are stateless sealed cookies (`internal/server/session/store.go`): the
`UserSession` payload is AEAD-sealed with a server key and there is no server
record. Consequences:

- No logout: nothing clears the cookie (grep for `logout` returns nothing).
- No revocation: a stolen cookie is valid until the server's key changes.
- No "log out everywhere", no session list.

`session.GetKeys` reads two 32-byte keys from
`<localstatedir>/sandstorm/session-key`; `NewStore` uses only `keys[0]` with a
`TODO: use other keys for decryption, to allow rotation`.

## Goal

Logout works. Every logged-in session is a row the user can see and revoke, and
revoking takes effect within seconds. A session created before a revocation is
rejected even if its cookie is still valid.

## Requirements

R1. New table:

```sql
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,            -- == UserSession.SessionID, base64url
  accountId TEXT NOT NULL REFERENCES accounts(id),
  createdAt INTEGER NOT NULL,
  lastSeenAt INTEGER NOT NULL,
  userAgent TEXT NOT NULL DEFAULT '',
  remoteAddr TEXT NOT NULL DEFAULT '',
  revokedAt INTEGER
);
CREATE INDEX IF NOT EXISTS sessions_account ON sessions(accountId);
```

R2. On login (every place that writes a `UserSession` cookie: `/login/dev`,
   `/login/email/{token}`, and any provider in `M3-04`), insert a `sessions` row.
R3. On each authenticated request, check the session id is present and not
   revoked. To avoid a DB hit per asset request, keep an in-memory
   `map[string]sessionState` cache with a 30-second TTL and a
   `revoked` set that is authoritative immediately (writes go to the cache and
   the DB). Invalidate on logout/revoke.
R4. Routes on the root host:
   - `POST /logout` - revoke the current session, clear the cookie
     (`MaxAge: -1`), redirect to `/`.
   - `GET /account/sessions` - JSON list (id prefix, createdAt, lastSeenAt,
     userAgent, current flag).
   - `POST /account/sessions/{id}/revoke`
   - `POST /account/sessions/revoke-all` (keeps the current session)
   All require a user session; `revoke` must verify the target belongs to the
   caller.
R5. Shell: a logout button, and an "Active sessions" page listing sessions with
   revoke buttons.
R6. Key rotation: `NewStore` uses `keys[0]` for sealing and accepts `keys[0]` or
   `keys[1]` for unsealing; add `--rotate-session-key` to
   `cmd/tempest`/`internal/make` that shifts the file. Out of scope for this
   step if it grows; if you skip it, leave the TODO in place and say so.
R7. Cleanup: delete `sessions` rows revoked more than 30 days ago (piggyback on
   the M1-02 purge goroutine).
R8. An anonymous session (`M2-05`) also gets a row, with `accountId` of the
   anonymous account; logout discards it permanently.

## Design

Middleware order in `Handler()`: host validation (`M0-07`) -> session check ->
route. Implement as a small helper called by the handlers that need auth rather
than global middleware, so static assets stay cheap:

```go
func (s *server) requireSession(w http.ResponseWriter, req *http.Request) (session.UserSession, bool)
```

## Steps

1. `schema.go`: table + index.
2. `queries.go`: `CreateSession`, `TouchSession`, `RevokeSession`,
   `RevokeAllSessions`, `ListSessions`, `SessionValid`.
3. `internal/server/session/validate.go` (new): cache + `SessionValid`.
4. `server.go`: insert rows at login sites; `/logout`; account session routes.
5. Shell: logout button + sessions page.
6. `make build`.

## Tests

- `TestLoginCreatesSessionRow`.
- `TestLogoutRevokesAndClearsCookie`: subsequent request with the old cookie is
  unauthenticated.
- `TestRevokedSessionRejectedImmediately` (cache path, no sleep).
- `TestRevokeOtherUsersSessionForbidden`.
- `TestRevokeAllKeepsCurrent`.
- `TestSessionListShowsMetadata`.
- `TestExpiredSessionsPurged`.

## Legacy import parity

Sandstorm sessions are browser cookies tied to its own auth; they cannot and
should not be imported. Do not create `sessions` rows in the importer. Add a
line to `M7-05`'s parity table: "sessions are not imported; users re-login
after migration" - and make sure `M5-08`'s migration guide says so, because it
is the one user-visible interruption in the whole import.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: log in on two browsers, see both sessions, revoke one, the revoked
  browser is logged out on its next request; logout clears the cookie.

## Pitfalls

- `session.UserSession.SessionID` is `[]byte` in capnp and `GenSessionID()`
  returns `[]byte`; the table stores the base64url string. Be consistent or the
  lookup silently misses.
- The dev login handler (`server.go:214-227` as of M0-02; `:199-212` before
  it) has a TODO about checking whether
  the credential is linked; it writes a cookie for any name. That is a
  development-only shortcut - keep it, but make sure it also creates a session
  row so logout works in dev.
- Do not put the session check inside `ReadCookie`; that would make every
  static asset hit the DB.
- `Payload.ToCookie` sets `SameSite=Strict`; a logout POST from another origin
  will not carry the cookie. That is correct (CSRF protection) but means the
  logout button must be a same-origin form/JS call.
