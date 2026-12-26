# M3-01 - Logout and session revocation

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.1
Depends on: M0-07 (cookie/HTTPS fixes)
Blocks: M3-02, M3-07b
Size: 2-3 days
Status: implemented (2026-12-12); see Implementation notes.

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

## Implementation notes

Status: implemented on 2026-12-12; merged to `main` (`85225c1`).

Post-step line map:

- `internal/server/database/schema.go:238` - the `sessions` table; the two
  indexes (`sessions_account`, `sessions_revokedAt`) are created immediately
  after it. Every row is keyed by the base64url text of
  `UserSession.SessionID` (`session.IDKey`), not by the raw bytes.
- `internal/server/database/queries.go:1570` - `ErrNoSuchSession` and `Session`;
  `CreateSession` (`:1624`), `SessionByID` (`:1640`), `TouchSession` (`:1660`),
  `RevokeSession` (`:1672`), `RevokeAllSessions` (`:1693`), `ListSessions`
  (`:1701`), `DeleteSessionsRevokedBefore` (`:1715`). `RevokeSession` carries
  the `accountId` filter, so a foreign id changes no rows.
- `internal/server/session/validate.go` (new) - `Validator`: 30 s positive
  cache, authoritative in-process revoked set, `Forget`, `SetClock`, and
  `maxCacheEntries` bounding the map.
- `internal/server/session/user.go:19` `IDKey`; `store.go` gains
  `Store.sealing`/`Store.unsealing` (seal with `keys[0]`, unseal with any),
  `Store.unsealCapnp`, and `ClearCookie`; `GetKeys` carries the rotation TODO.
- `internal/server/main/sessions.go` (new) - `lookupSession` (`:41`),
  `readUserSession` (`:74`), `requireSession` (`:88`), `startSession` (`:105`),
  `revokeCurrentSession`, `handleLogout` (`:170`), `handleListSessions`
  (`:210`), `handleRevokeSession` (`:258`), `handleRevokeAllSessions` (`:300`),
  and the JSON writer.
- `internal/server/main/server.go:454-466` - the four routes. The login
  handlers call `startSession` (`:313` dev, `:386` email); `/_capnp-api`
  validates the row and clears a dead cookie (`:414`); backup, restore and
  app-icon use `readUserSession` (`backup.go:34`, `restore.go:81`,
  `icons.go:45`).
- `internal/server/main/purge.go:35` calls `purgeSessionsBefore` (`:71`) every
  tick, alongside the trash purge.
- Shell: `internal/browser/main/model.go` (`FocusAccountSessions`,
  `AccountSession`); `message.go:1500` `fetchSessionJSON` and the session
  messages (`:1551` onwards), `Navigate` branch at `:1642`; `view.go:52` title,
  `:160` nav link, `:165` logout form, `:654` `viewAccountSessions`, `:699`
  `viewAccountSessionRow`; `internal/server/embed/style.css` (appended block).

Tests added:

- `internal/server/database/session_test.go`: `TestSessionLifecycle`,
  `TestListSessionsHidesRevoked`, `TestRevokeAllSessionsKeepsOne`,
  `TestDeleteSessionsRevokedBefore`.
- `internal/server/session/validate_test.go`:
  `TestValidatorCachesLiveSession`, `TestRevokedSessionRejectedImmediately`
  (cache path, no sleep), `TestValidatorCachesUnknownSession`,
  `TestValidatorLookupErrorsAreNotCached`, `TestValidatorForgotEntryAsksAgain`,
  `TestEmptySessionIDIsNeverValid`, `TestValidatorBoundsJunkCache`,
  `TestIDKeyRoundTrips`.
- `internal/server/main/sessions_test.go`: `TestLoginCreatesSessionRow`,
  `TestLoginRecordsAccount`, `TestLogoutRevokesAndClearsCookie`,
  `TestRevokedSessionRejectedImmediately`, `TestRevokeOtherUsersSessionForbidden`,
  `TestRevokeAllKeepsCurrent`, `TestSessionListShowsMetadata`,
  `TestAccountSessionsRequireSession`, `TestLogoutWithoutCookieSucceeds`,
  `TestExpiredSessionsPurged`.
- The auth fixtures in `backup_test.go`, `restore_test.go` and `icons_test.go`
  now call `addLiveSession` (`sessions_helper_test.go`) instead of sealing a
  bare cookie: those routes check the row, so a cookie alone no longer
  authenticates.

What changed, and why:

1. **Identity (R1, Pitfalls).** A cookie carries 32 raw random bytes as
   `SessionID`; the table wants text. `session.IDKey` is the single encoding
   point, used by `startSession`, `readUserSession`, `handleLogout` and the
   account routes. Every pre-step cookie encodes to an id with no row, which is
   exactly the upgrade story: everyone logs in once after migrating.
2. **Validation (R3).** `session.Validator` caches positive answers for 30 s so
   assets and shell polling do not query SQLite per request; the revoke path
   calls `MarkRevoked` before responding and that entry never expires, so no
   stale positive can outlive a revoke, in any goroutine. A cache miss also
   writes `lastSeenAt`, which is why the sessions page's "last seen" is at most
   one TTL stale. Unknown ids are cached too (bounded by `maxCacheEntries`) so
   junk cookies cannot turn into a query per request or unbounded memory.
3. **Login (R2).** `startSession` is now the only login path: resolve the
   credential's account (creating a visitor on first dev login - the old TODO
   in the dev handler is closed, and it is required anyway because
   `sessions.accountId` references `accounts(id)`), insert the row, then seal
   the cookie. `M3-04`'s providers must call it rather than building a
   `UserSession` by hand.
4. **HTTP surface (R4).** `requireSession` writes 401 and deletes a cookie whose
   session is gone; `/login/dev` GET is unchanged. `/logout` is POST-only and
   idempotent (a broken cookie still clears and redirects). Revoke of a foreign
   or unknown id is 404, identical to a nonexistent one. Revoking the current
   session clears the cookie in the same response and the shell reloads.
5. **Purge (R7).** Piggybacks on `purgeLoop`: revoked rows older than 30 days
   are deleted; live rows are never touched, however old.
6. **Rotation (R6, partial).** `Store` now seals with `keys[0]` and unseals with
   any configured key, so rotating the key file (once the CLI exists) keeps
   pre-rotation cookies valid. The `--rotate-session-key` command is not
   implemented; the TODO moved to `GetKeys`. It was noted as `M5-05b`'s at
   this commit, but that step's Requirements do not include key rotation and
   it did not implement it, so it remains an open gap.

Deviations and deferred work:

- **R4 "id prefix".** `GET /account/sessions` returns both `id` (full, needed by
  the revoke route) and `idPrefix` (first 8 chars, all the shell displays). The
  full id is the caller's own session; showing a prefix still keeps a screenshot
  from being a credential.
- **R3 scope.** Enforcement is at the HTTP boundary and the websocket handshake.
  A capnp connection opened before a revoke keeps the capabilities it was given
  (grain controllers included) until the page reloads. Dropping *stored*
  saved-capability references is `M4-03b`; dropping capabilities an already-open
  shell connection holds was neither step's work and remains an open gap
  (`M4-03b`'s Implementation notes say so). `M17-16` now revokes capabilities
  the platform hands to *app* connections (grain session contexts, tied/claimed
  capabilities, restored saved views, `shareCap` and session `Identity`), not
  the shell bridge's `ExternalApi` capabilities. The `/_capnp-api` handler
  treats a dead cookie as anonymous: it clears it (`M2-05` then mints a fresh
  guest identity), so a revoked shell reloads as a guest rather than replaying
  the revoked cookie.
- **R8 (anonymous sessions).** No anonymous sessions existed until `M2-05`,
  which creates its row through `startSession` with the anonymous account;
  logout and revocation therefore apply to guests unchanged.
- **Current session first.** `ListSessions` orders by `lastSeenAt DESC`; the
  handler hoists the current session to the top so the page always identifies
  "this device" before the rest.
- **Dev accounts.** The dev login path now creates a visitor account for an
  unknown credential. Existing dev cookies (minted without a row) are rejected;
  a developer must log in again once after upgrading.
