# M2-05 - Anonymous visitor sessions and re-share policy

Milestone: M2 - Sharing and collaboration
Plan item: M2.5
Depends on: M2-03, M2-04
Blocks: M3-02, M3-08
Size: 2-3 days
Status: implemented

## Context

`GetSessions` (`external-api.go:41-44`) refuses anonymous users outright:

```go
if api.userSession.Credential.Type == "" {
    return ErrNotLoggedIn
}
```

So a share link opened by someone who is not logged in cannot show the grain.
Sandstorm creates an anonymous visitor identity on first visit, lets them open
shared grains, and remembers them via a cookie.

`database.CredentialAccount` (`queries.go:327-354`) already creates an account
with role `visitor` for any unseen credential, so the machinery exists - it just
needs an anonymous credential to hang off.

The plan also calls for a "re-share by visitors" policy, which is only
meaningful once organizations exist (`M3-08`, "disallow outside collaboration").

## Goal

A not-logged-in visitor who opens a share link gets a working grain session and
a persistent anonymous identity. Later, they can convert that identity into a
real account without losing access.

## Requirements

R1. On any request to `/_capnp-api` without a valid user session, mint an
   anonymous credential: `types.Credential{Type: "anonymous", ScopedID: <random 128-bit base64url>}`,
   create the account via `CredentialAccount` (visitor role), and write a
   `UserSession` cookie. Do this only for the capnp endpoint and for
   `/_sandstorm-init`, not for every static asset request.
R2. `GetSessions` accepts an anonymous credential and returns `Visitor` (no
   `User`).
R3. `ExternalApi.Restore` works for anonymous sessions. `M2-03` added an
   explicit `ErrNotLoggedIn` guard (redemption writes a grant, and
   `CredentialAccount` would otherwise create an account for the empty
   credential); remove that guard as part of this step, once R1 mints a real
   anonymous credential before the shell calls `Restore`.
R4. The anonymous account's display name is `"Anonymous"` plus a short suffix
   derived from the account id, and `preferredHandle` is `""`. Set it at
   creation; do not leave an empty `Profile` (apps render it).
R5. Account conversion: `UserSession.convertAnonymous @5 () -> (ok :Bool)`
   marks the anonymous credential as `login = false` and returns a token the
   login flow can attach to a real credential. Simplest correct version: expose
   the account id to the shell so that after a real login, the server can merge
   (move `keyringEntries`/`grants` rows) - implement `mergeAccounts(from, to)`
   in `database` and call it from the login handler when the cookie was
   anonymous.
   Merging is optional for release 1; if you skip it, **do not** ship R5 as a
   no-op - leave it out and note the limitation in `M5-08`.
R6. Re-share policy: a visitor who redeemed a link cannot create links
   (`MakeSharingToken` requires role >= user or ownership). Enforce now; the
   "disallow outside collaboration" org setting is `M3-08`.
R7. Rate limiting: anonymous account creation is an unauthenticated write.
   Limit to 10 new anonymous accounts per remote IP per hour, in memory, and
   return 429. Keep it simple and document that it resets on restart.
R8. Cookie lifetime: anonymous sessions get a 30-day expiry on the cookie
   (`Payload.ToCookie` currently sets none). Add `MaxAge` for anonymous only.

## Design

```go
func (s *server) anonymousSession(w http.ResponseWriter, req *http.Request) (session.UserSession, error) {
    sess := session.UserSession{
        SessionID:  session.GenSessionID(),
        Credential: types.Credential{Type: "anonymous", ScopedID: tokenutil.Gen128Base64()},
    }
    tx, err := s.db.Begin()
    // CredentialAccount creates the visitor account + profile
    ...
    session.WriteCookie(s.sessionStore, req, w, sess)
    return sess, nil
}
```

Note `CredentialAccount` does not set a profile (`NewAccount{ID, Role}` leaves
`Profile` zero, `queries.go:339-342`). R4 needs an explicit `Profile` with
`displayName`.

## Steps

1. `external-api.go`: accept anonymous in `GetSessions`.
2. `server.go`: mint anonymous sessions on `/_capnp-api` and `/_sandstorm-init`;
   rate limiter.
3. `session/store.go`: optional `MaxAge` in `Payload.ToCookie`.
4. `queries.go`: `SetAccountProfile`, and `MergeAccounts` if implementing R5.
5. Shell: a banner "You are browsing as a guest - log in to keep these grains".
6. `make build`.

## Tests

- `TestAnonymousGetsVisitorSession`.
- `TestAnonymousCanRedeemLink`.
- `TestAnonymousCannotCreateShareLink`.
- `TestAnonymousAccountHasProfile`.
- `TestAnonymousRateLimit`: 11th request from the same IP -> 429 (inject a
  clock or reset the limiter in the test).
- `TestMergeAccountsMovesGrants` (if R5 implemented).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: log out (or use a private window), open a share link, grain works, no
  login prompt; the visitor cannot create a link.

## Pitfalls

- Do not create an anonymous account on every request: the cookie is the
  identity. Without a cookie you cannot tell a returning visitor from a new one,
  which is why R7's rate limit is per IP.
- `CredentialAccount` runs inside a write transaction; calling it from a GET
  handler that also writes a cookie is fine, but do not call it on asset
  requests (a page load would create dozens of accounts).
- Route the anonymous login through `server.startSession` (`M3-01`): it records
  the `sessions` row the revocation machinery needs and returns the sealed
  cookie. An anonymous session created any other way has no row and is rejected
  on its very next request. Logging out an anonymous session revokes the row
  and clears the cookie, which is what "discarded permanently" means - do not
  resurrect the account on the next request.
- The `anonymous` credential type must not be usable for login: `credentials.login`
  is `false` for it. `CredentialRole` returns `RoleVisitor` for unknown
  credentials, which is the desired fallback.
- `SameSite=Strict` on the session cookie means a share link clicked from
  another site will arrive without the cookie; the anonymous session will be
  minted fresh on the first same-site request after the redirect. That is
  acceptable but means the visitor's identity is per-session until they
  navigate within the site - verify the flow end-to-end, and if the grain fails
  to load on first click, switch the grain-session cookie to `Lax` (document
  the CSRF trade-off, which `M0-07` mitigates server-side).

## Implementation notes

Implemented 2026-12-13 on `step/M2-05-visitor-sessions`, merged to `main` as
`fb11927`.

Post-step line map (all files under `internal/` unless noted):

- `capnp/external.capnp`: `Sessions.isAnonymous @3 :Bool`, after `isAdmin`.
  Ordinals 0-3 of `Sessions` are now taken, so `M3-09`'s `AdminSession` field
  must be `admin @4` (its step file and the index are updated).
- `common/types/types.go`: `AnonymousCredential = "anonymous"` next to the
  other credential types.
- `server/session/store.go`: `Payload.MaxAge` (0 = browser-session cookie) and
  `WriteCookieMaxAge`; `WriteCookie` delegates with 0. `server/session/user.go`:
  `UserSession.IsAnonymous`.
- `server/database/queries.go`: `AddAnonymousAccount` at 551 (visitor account
  with a supplied profile plus a `login = false` credential) and `AccountRole`
  at 2033 (role lookup from an account id, for R6).
- `server/main/anonymous.go`: the whole flow. Constants at 16 (10 per hour,
  30-day cookie), `newAnonymousCredential` 40, `anonymousDisplayName` 50,
  `remoteIP` 62, `mintAnonymousSession` 79.
- `server/main/ratelimit.go`: reusable `rateLimiter` (sliding window,
  `Allow` 47, `SetClock` 98). M4-07 reuses it rather than adding a second
  limiter (`server.emailMinuteLimiter`/`emailHourlyLimiter`).
- `server/main/server.go`: `anonLimiter` field 83 and construction 151; the
  `/_capnp-api` handler mints in the "no live session" branch at 436-451 and
  answers 429 for a rate-limited address.
- `server/main/external-api.go`: `GetSessions` accepts any non-empty
  credential and sets `isAnonymous` (48-79); `Restore`'s guard at 95 now
  refuses only an empty credential.
- `server/main/viewcontroller.go`: `ErrVisitorCannotShare` 49 and the R6 check
  in `makeSharingToken` at 144-155 (non-owners below the user role).
- `browser/main/model.go`: `Sessions.IsAnonymous` 151 and `Model.IsAnonymous`
  190; `browser/main/main.go` copies the bit; `browser/main/view.go` shows
  `viewGuestBanner` (1339), builds the sidebar through `sidebarNavLinks`
  (1307), and hides the "Share access" menu item for callers without the user
  role (`viewOpenGrainMenu`, 1352). `server/embed/style.css` has
  `.guest-banner`.

Tests added: `database/anonymous_test.go`
(`TestAddAnonymousAccount`, `TestAccountRoleMissing`), and
`main/anonymous_test.go` (`TestAnonymousGetsVisitorSession`,
`TestAnonymousAccountHasProfile`, `TestAuthenticatedRequestDoesNotMintGuest`,
`TestAnonymousCanRedeemLink`, `TestAnonymousCannotCreateShareLink`,
`TestAnonymousRateLimit`, `TestRateLimiterPrunesExpiredKeys`,
`TestAnonymousSessionCookieLifetime`,
`TestAnonymousAccountCredentialCannotLogIn`,
`TestGuestAccountIsDeletedWithItsSessions`). The pre-existing
`TestAnonymousCannotRedeem` still passes: it uses an **empty** credential,
which `Restore` still refuses.

Deviations and choices:

- **R5 (`convertAnonymous` / `mergeAccounts`) was skipped** for release 1, as
  the requirement permits. There is no account conversion: a guest who later
  logs in keeps two separate accounts, and the grains the guest redeemed stay
  attached to the guest identity. `M5-08` now has a requirement to document
  this. `UserSession` ordinal `@5` was never used, but it could not stay free:
  capnp rejects a hole, and `M4-06a` took `@5-@7` for the activity feed. A
  later `convertAnonymous` must append after `@7`.
- **R1 mints only on `/_capnp-api`, not `/_sandstorm-init`.** The latter is
  served on the `ui-*` grain host, where the root-host user-session cookie is
  never sent; the grain session already carries the account id. Minting there
  would create accounts that nothing reads, and would do so on every grain
  iframe load for a cookie-less browser.
- **`SameSite=Strict` was kept.** The share link is a hash route on the root
  host, so the first top-level navigation not carrying the cookie is
  harmless: the shell's assets and its websocket are same-site, and the
  grain iframe authenticates with its own grain-session cookie minted by
  `/_sandstorm-init`. The pitfall's "switch to Lax if the grain fails" does
  not apply to the user-session cookie.
- **R3's guard is narrowed, not deleted.** A credential of type `""` is still
  refused: `CredentialAccount` would create an account for it outside the
  rate limiter. Guests always carry a minted credential.
- **R4's name** is `"Anonymous " + first 6 chars of the account id` and
  `preferredHandle` is `""`. The profile is built with the existing
  `buildProfile`, so apps render a name immediately.
- **R7's limiter fails open at its key cap** (10,000 tracked addresses): when
  the map is full after pruning, a new key is allowed without being recorded.
  That is deliberate — the limit protects account creation, not a privilege
  boundary, and failing closed would turn a flood of addresses into an
  outage. State resets on restart; the step allows that.
- **No schema change**, so `legacy/import.go` and the `M7-05a` parity table
  are untouched. Guest accounts are ordinary `accounts` + `credentials` rows
  and can be disabled/deleted from the admin users page; `database.DeleteAccount`
  deletes the anonymous credential and sessions with the account.
- The manual DoD check (private window, open a share link, grain loads, no
  login prompt, visitor cannot create a link) needs a privileged
  `sudo --preserve-env make dev` with the installed sandbox, so it was **not
  run here**. The automated tests cover the same decisions at the HTTP and
  capnp levels; the websocket upgrade itself is exercised only by a real
  browser.
