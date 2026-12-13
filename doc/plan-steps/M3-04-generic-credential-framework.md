# M3-04 - Generic credential/login provider framework

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.4
Depends on: M3-01, M3-03
Blocks: M3-05, M3-06
Size: 3-4 days

## Context

`credentials` (`schema.go:56-71`) is already generic:
`(accountId, login, type, scopedId)` with `PRIMARY KEY (type, scopedId)`. Only
`dev` and `email` are used; `types.Credential` is `{Type, ScopedID}`.

Login is hardcoded: `/login/dev` (GET form, POST cookie) and
`/login/email/{token}` in `server.go:196-289` as of M0-02; `:181-274` before
it). Adding Google/GitHub means either
copy-pasting that logic per provider or introducing a small interface.

## Goal

A provider is a Go type implementing a narrow interface, registered at startup;
adding one adds routes and nothing else. The existing dev and email flows are
reimplemented on top of it (or explicitly kept as special cases with a reason).

## Requirements

R1. New package `internal/server/auth`:

```go
type Provider interface {
    Type() string                       // credential type, e.g. "google"
    // LoginURL returns the URL to redirect the user to, plus state to store.
    LoginURL(state State) (url string, err error)
    // HandleCallback validates the provider's response and returns the
    // credential plus any profile data to apply on first login.
    HandleCallback(r *http.Request, state State) (Result, error)
}
type Result struct { Credential types.Credential; DisplayName, Email string }
```

R2. Route shape: `GET /login/{type}` -> redirect to provider;
   `GET /login/{type}/callback` -> `HandleCallback`, then:
   - look up `credentials` by `(type, scopedId)`
   - if it exists: log in (create `sessions` row, write cookie)
   - if not: require an invite (`M3-02`) or an existing account with a matching
     **verified** email, then link the credential to it. Never auto-create a
     `user`-role account from an OAuth login (that would bypass invites);
     auto-created accounts are `visitor` (matching today's behaviour).
     `M3-02`'s signup page accepts only a dev name, so this step carries the
     invite token through the provider flow: read it with
     `database.InviteByToken`, create the account with that role, add the
     provider credential, and call `database.RedeemInvite(tokenHash, accountID,
     now)` in the same transaction.
R3. CSRF/state: a random 32-byte `state` stored in a short-lived
   `HttpOnly`, `SameSite=Lax` cookie (5 minutes), compared on callback. PKCE for
   providers that support it (both Google and GitHub do).
R4. Registry: `auth.Registry` with `Register(Provider)`, `Get(type)`, and a
   route installer. `server.go` calls `installAuthRoutes(r, registry)`.
R5. `dev` stays as-is (it is a development backdoor, not a provider). `email`
   becomes a provider with two phases (request token, redeem token) - model it
   as `Provider` plus an optional `EmailSender` interface, or keep the existing
   two routes and note the exception. Prefer keeping email as-is to avoid
   regressing the magic-link flow; document the exception in the package doc.
R6. Settings: providers read config through `settings.Source`; a provider whose
   required settings are missing is not registered and logs one warning at
   startup ("google login disabled: GOOGLE_CLIENT_ID not set").
R7. Error pages: a provider failure renders a plain HTML page with the reason
   (no stack traces), status 400/401, and a link back to `/`.

## Design

```go
func installAuthRoutes(r *mux.Router, root string, reg *auth.Registry, s *server) {
    for _, p := range reg.All() {
        t := p.Type()
        r.Host(root).Path("/login/"+t).HandlerFunc(s.beginAuth(p))
        r.Host(root).Path("/login/"+t+"/callback").HandlerFunc(s.finishAuth(p))
    }
}
```

`beginAuth` writes the state cookie and redirects; `finishAuth` verifies state,
calls `HandleCallback`, then `s.startSession(req, res.Credential)` and
`session.WriteCookie(s.sessionStore, w, sess, s.cfg.HTTP.isHTTPS(req))` -
`startSession` already exists and is the only login path that records the
`sessions` row (`M3-01`), so do not add a second helper that seals a cookie
without a row. Factor the cookie write out of the existing handlers only if
both call sites need it.

## Steps

1. `internal/server/auth/auth.go`: interfaces, registry, state helpers.
2. `internal/server/auth/state.go`: state cookie encode/verify (HMAC with the
   session key).
3. `server.go`: `finishAuth` helper (state check + `startSession` + cookie);
   route installer; refactor the dev login handler to the same shape.
4. Tests with a fake provider.

## Tests

- `TestRegistryRoutesInstalled`: register a fake provider -> both routes exist.
- `TestStateMismatchRejected`.
- `TestStateExpiredRejected`.
- `TestCallbackExistingCredentialLogsIn`.
- `TestCallbackUnknownCredentialCreatesVisitor`.
- `TestCallbackUnknownCredentialWithInviteGetsRole` (with `M3-02`).
- `TestMissingSettingsDisablesProvider`: no routes, one warning.
- `TestEmailLinkStillWorks`: regression test for the existing flow.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: register a fake provider in a test binary; `/login/fake` redirects and
  the callback logs in.

## Pitfalls

- The state cookie must not collide with `sandstorm-user-session`; use a
  distinct name per provider (`tempest-auth-state-<type>`) and `Path=/login/<type>`.
- `SameSite=Strict` on the session cookie will drop the cookie when returning
  from an external provider. The session is written *after* the callback, on the
  root origin, so this is fine - but the state cookie must be `Lax`, or the
  callback arrives without it and every login fails. This is the single most
  common OAuth bug in this codebase's cookie setup.
- `credentials.scopedId` is `NOT NULL`; never write an empty string.
- Do not store provider access tokens in `credentials`; the table is for
  identity mapping only. If you need refresh tokens later, add a separate table.
