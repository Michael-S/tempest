# M3-05 - Google and GitHub OAuth login

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.5
Depends on: M3-04
Blocks: nothing (M3-06 is deferred)
Size: 3-4 days
Status: implemented (2026-12-13); see Implementation notes.

## Context

`M3-04` gives the provider interface and routes. This step implements two
providers and their settings.

The framework lives in `internal/server/auth`: implement `auth.Provider`
(`Type`, `LoginURL(auth.State)`, `HandleCallback`), and register factories in
`Main` with `srv.authRegistry.Load(s.settings, lg, auth.Factory{...})`. A
factory returns `*auth.MissingSettingsError` when its settings are absent; the
registry logs one warning and installs no routes. `auth.State` carries
`Value`, `PKCEVerifier` and `InviteToken`; `auth.WriteStateCookie`,
`auth.ReadStateCookie` and `auth.CheckState` already handle sealing, the
five-minute window, and the callback comparison, so a provider only renders
`state.Value` / `state.PKCEChallenge()` into its URL and returns them in
`HandleCallback`.

`Result.Email` is the **verified** address or empty. The account rules are
already implemented in `completeLogin` (`internal/server/main/auth.go`):
existing `(type, scopedId)` logs in, an invite creates and redeems its account,
a verified email matching one account links the credential, and otherwise a
visitor is created. Do not re-implement those decisions in a provider; this
step supplies the provider-specific parts (stable subject, verified email,
display name).

`M3-02` implemented the invite model: `/signup/{token}` creates an account from
a dev name only, but `database.InviteByToken(token)` plus
`database.RedeemInvite(tokenHash, accountID, now)` are the reusable seam. An
OAuth callback that arrived from an invite can create the account with
`InviteByToken(...).Role`, add the provider credential, and redeem in the same
transaction. Extending the signup page to start a provider flow (and carry the
token into it) belongs to this step: link to `/login/{type}?invite=<token>`;
the framework stores the token in the sealed state cookie and passes it back in
`state.InviteToken`.

Sandstorm supports Google, GitHub, and generic OIDC/SAML. The first release
ships Google and GitHub only (decision 5).

## Goal

A user can log in with Google or GitHub. First login links the provider identity
to an existing account when the email matches and is verified, or creates a
visitor account otherwise. Tokens are never stored.

## Requirements

R1. Settings (append to `capnp/settings.capnp`):
   `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`,
   `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET`,
   and optional `OAUTH_REDIRECT_BASE` (defaults to `BASE_URL`) for deployments
   behind a proxy with a different external URL.
   Secrets must be read from the environment or the settings store, never
   logged. Add a redaction rule to `internal/server/logging` for any setting
   whose name ends in `_SECRET`, `_PASSWORD`, or `_KEY`.
R2. Google: authorization-code flow with PKCE, scopes `openid email profile`,
   `response_type=code`, `access_type=online` (no refresh token),
   `prompt=select_account`. Verify the ID token's `iss`, `aud` (= client id),
   `exp`, and `email_verified` before trusting the email.
R3. GitHub: authorization-code flow with PKCE, scopes `read:user user:email`.
   GitHub's `/user` email may be null; call `/user/emails` and require a
   `primary && verified` address.
R4. `scopedId` = the provider's stable subject: Google `sub`, GitHub numeric
   `id` (as string). Never the email (it can change).
R5. Account linking rules (the first three are already implemented by
   `M3-04`'s `completeLogin`; this step makes the provider return the data they
   need and adds the profile fields):
   - existing `(type, scopedId)` -> log in to that account
   - else, if a verified email matches exactly one account's `email` credential
     -> link a new `credentials` row `(type, scopedId)` to that account, `login
     = true`, and log in
   - else -> create a visitor account (or apply an invite if the login started
     from one, `M3-02`), with display name from the provider and
     `preferredHandle` derived from the email local part, sanitised
   Providers must set `Result.Email` only after verifying it; `M3-04` uses an
   empty `Email` to mean "do not link by email".
R6. Do not overwrite an existing profile on subsequent logins; only fill empty
   fields on first link.
R7. Provider errors (user denied, bad state, network) render a friendly page and
   log at debug with the provider's error code.
R8. No refresh/access tokens stored. Do not request offline access.

## Design

```go
type googleProvider struct{ clientID, clientSecret, redirectBase string }
func (p googleProvider) LoginURL(state auth.State) (string, error) {
    v := url.Values{
        "client_id": {p.clientID}, "redirect_uri": {p.redirectBase + "/login/google/callback"},
        "response_type": {"code"}, "scope": {"openid email profile"},
        "state": {state.Value}, "code_challenge": {state.PKCEChallenge},
        "code_challenge_method": {"S256"}, "prompt": {"select_account"},
    }
    return "https://accounts.google.com/o/oauth2/v2/auth?" + v.Encode(), nil
}
```

Use `golang.org/x/oauth2` (already an indirect dependency via `lego`; add it
directly) with a custom `Endpoint`, or hand-roll two `http.PostForm` calls. Hand
rolling is ~80 lines and avoids a new dependency; either is acceptable, but do
not vendor a full OIDC library for two providers.

## Steps

1. `capnp/settings.capnp`: five settings.
2. `internal/server/auth/google.go`, `github.go`.
3. `internal/server/main/main.go`: register providers whose settings are
   present via `srv.authRegistry.Load(srv.settings, lg, auth.Factory{...})`
   after `newServer`; no route code is added.
4. `internal/server/logging`: secret redaction.
5. `make build`.

## Tests

Use `httptest` servers with the provider endpoints injected (make the token/user
endpoints configurable fields, defaulting to the real URLs):

- `TestGoogleLoginURLContainsPKCEAndState`.
- `TestGoogleCallbackRejectsBadIssuer` / `BadAudience` / `UnverifiedEmail`.
- `TestGoogleCallbackNewUserCreatesVisitor`.
- `TestGoogleCallbackLinksByVerifiedEmail`.
- `TestGoogleCallbackExistingScopedId`.
- `TestGitHubRequiresVerifiedPrimaryEmail`.
- `TestGitHubUsesNumericIDAsScopedID`.
- `TestSecretsNotLogged`: set a secret, trigger an error, assert the log output
  does not contain it.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual (requires real credentials): log in with GitHub on a dev instance;
  account appears with the right handle; second login goes straight in.

## Pitfalls

- Redirect URI must match exactly what is registered with the provider,
  including scheme and port. `BASE_URL` includes the port; build the redirect
  from it, not from `req.Host` (which is the proxy's).
- Google's `sub` is stable per client id; if the client id changes, all links
  break. Document that changing `GOOGLE_CLIENT_ID` requires re-linking.
- GitHub returns `email: null` for users with private email; the `/user/emails`
  call is mandatory, not an optimisation.
- Do not trust `email_verified` from GitHub's `/user` - it has no such field;
  only `/user/emails` entries carry `verified`.
- If two accounts have the same email (possible: email credential + imported
  account), refuse to auto-link and show "an account with this email already
  exists; log in with email and link from account settings" - do not pick one.
- Do not repeat `M3-04`'s account rules in a provider. Return the stable
  `scopedId`, the verified `Email` (or empty), and the display name; let
  `completeLogin` decide between login, invite, email link and visitor.

## Implementation notes

Status: implemented 2026-12-13 (commit `297890c`). The Context above describes
the tree before the step.

### Where things are (post-step)

- `capnp/settings.capnp`: `GOOGLE_CLIENT_ID`/`GOOGLE_CLIENT_SECRET`,
  `GITHUB_CLIENT_ID`/`GITHUB_CLIENT_SECRET`, `OAUTH_REDIRECT_BASE` appended to
  `adminSettings` after `SMTP_PASSWORD`; still schema-driven, so
  `settings.Names()` and the layered source pick them up with no table edit.
  The Google comment records that changing the client id breaks existing
  links (`sub` is per-client).
- `internal/common/types/types.go`: `GoogleCredential` and
  `GitHubCredential` (`"google"`, `"github"`).
- `internal/server/logging/redact.go` (new): `IsSecret` 20-31,
  `RedactAttr` 34-41, `Secret` 44-57 (`Reveal` 48, `String`/`LogValue`/
  `GoString` 51-57). `logging.go`: `NewLoggerTo(io.Writer)` 17-28, which
  installs `ReplaceAttr: RedactAttr` (the old commented-out line is gone).
- `internal/server/auth/oauth.go` (new): `ProviderError` 31-44,
  `callbackError` 47-59, `postForm` 62-81, `getJSON` 83-108, `doRequest`
  111-131, `displayNameOr` 144-156.
- `internal/server/auth/google.go` (new): `GoogleConfig` 37-49,
  `NewGoogleProvider` 57, `LoginURL` 69-89, `HandleCallback` 91-162,
  `parseGoogleIDToken` 190-231 (no signature check, documented),
  `GoogleFactory` 267.
- `internal/server/auth/github.go` (new): `GitHubConfig` 33-45,
  `NewGitHubProvider` 53, `LoginURL` 68-82, `HandleCallback` 84-161,
  `verifiedPrimaryEmail` 163-183, `GitHubFactory` 185,
  `oauthClientConfig` 212-241 (shared client-pair + redirect-base logic).
- `internal/server/main/main.go:50` (`:44` when this step landed, `:52` before
  `M5-01` moved the listener block): `srv.authRegistry.Load(srv.settings, lg,
  auth.GoogleFactory(), auth.GitHubFactory())` after `newServer`; no route
  code was added.
- `internal/server/main/auth.go`: `completeLogin` 148-238 (visitor path now
  creates the account, 215-238); `finishAuth` logs `ProviderError.Cause` at
  debug 90-97.
- `internal/server/main/loginprofile.go` (new): `createAccount` 23-54,
  `profileForLogin` 56-67, `sanitizeDisplayName` 69-83, `handleFromEmail`
  86-111, `fillEmptyProfile` 114-149.
- `internal/server/main/invites.go`: `signupProvider` 137-141,
  `providerLabels` 143-146, `signupProviders` 150-163, `signupPageData`
  335-341, provider buttons in `signupTmpl` 627-632.
- `internal/server/database/legacy/import.go`: `bsonIDString` 223-239,
  google/github service parsing 194-215, credential mapping 291-307.

### Design details and deviations

1. **Hand-rolled OAuth, no new dependency.** The step allowed either
   `golang.org/x/oauth2` or two form posts; the hand-rolled version is ~150
   lines of shared helpers and keeps the dependency list unchanged.
   `AuthURL`/`TokenURL`/`APIBase`/`HTTPClient` on the config structs are the
   test seam: production leaves them empty and gets Google's and GitHub's real
   endpoints. `OAUTH_REDIRECT_BASE` defaults to `BASE_URL`; the redirect URI
   is built from settings, never from `req.Host` (Pitfalls).
2. **Google ID token: claims checked, signature not.** The token is the direct
   response of Google's token endpoint to our code+PKCE exchange over TLS, not
   browser-supplied data, which is exactly the case Google's guidance exempts
   from signature validation. `parseGoogleIDToken` checks `iss` (both
   spellings), `aud` (string or array), `exp`, `sub` and `email_verified`, and
   the comment names this as the place to add JWKS verification if the token
   ever arrives through an untrusted path. An unverified or missing email is
   rejected outright rather than logged in without linking.
3. **`completeLogin` creates the visitor account itself (refactor).** M3-04
   let `CredentialAccount` invent the visitor, which cannot carry a profile.
   R5 needs a display name and a derived handle, so the visitor path now calls
   `createAccount` and commits before `startSession` (the same ordering rule as
   M3-04). `createAccount` is shared with the invite path, and
   `errCredentialTaken` replaces the duplicated unique-constraint branch.
   The invite path also gets the derived handle now. Dev/email logins still go
   through `loginWithCredential` → `CredentialAccount` and are unchanged.
4. **Handle derivation is best-effort.** `handleFromEmail` lowercases the local
   part, maps anything outside `[a-z0-9_]` to `_`, strips leading digits and
   underscores, truncates to 32, and returns `""` unless
   `validateHandle` accepts it. An empty handle is stored as empty (the user is
   asked for one on the profile page) rather than inventing a value that
   `validateHandle` would reject later.
5. **R6 is implemented as "fill only empty fields".** On the verified-email
   link path, `fillEmptyProfile` sets a display name or handle only where the
   stored profile has none; an existing name/handle/pronouns are untouched.
   The provider name is trimmed and truncated to `displayNameMaxLen` so a long
   legal name cannot create a profile the editor refuses to save.
6. **Email matching is still exact and case-sensitive.** `AccountIDsForEmail`
   compares `scopedId` verbatim (M3-04's query, no schema change here).
   Providers return canonical addresses (lowercased by the providers), so a
   magic-link credential stored with capitals would not match. That is a
   pre-existing property of the email lookup, not introduced here; if it
   matters, the fix is `COLLATE NOCASE` on `AccountIDsForEmail` (no table
   change, no parity impact).
7. **Secret names are classified in one place.** `settings.IsSecret` now
   delegates to `logging.IsSecret` (both were `*_SECRET`/`*_PASSWORD`/`*_KEY`
   suffix tests), so display masking and log redaction cannot drift apart.
   The OAuth settings are also in `restartRequiredSettings`
   (`settings/store.go`), because the providers are built once at startup: the
   M3-07c settings UI must treat a new `GITHUB_CLIENT_ID` as restart-required
   instead of silently doing nothing until the next start. These two
   follow-ups are commit `90bd7aa`.
8. **Secret redaction is name-based plus a type.** `RedactAttr` hides the value
   of any attribute whose key ends in `_SECRET`, `_PASSWORD` or `_KEY`
   (case-insensitive) while keeping the key visible; `logging.Secret` hides
   itself under `%v`, `%s`, `%+v`, `%#v` and `slog`, and `Reveal()` is the only
   way out. Provider configs hold the secret as `logging.Secret`, so a `%+v`
   of the config cannot leak it. SMTP config keeps a plain string (out of this
   step's scope) but `SMTP_PASSWORD` is covered by the name rule if it is ever
   logged by schema name.
9. **Signup page carries providers.** `GET /signup/{token}` lists only
   registered providers (a button that 404s is worse than none) with
   `href="/login/{type}?invite={token}"`; `beginAuth` already stores the token
   in the sealed state cookie and `completeLogin` applies it. The shell has no
   login screen yet; the plain `/login/*` pages remain the entry points, so no
   shell change was made here.
10. **Legacy parity closed here, not deferred.** The M7-05a parity table listed
   "OAuth credentials (google/github) | todo | M3-05", and the importer
   previously printed a TODO and skipped them. `import.go` now reads
   `services.google.id` (string) and `services.github.id` (Meteor stores a
   number, so `bsonIDString` formats it) into google/github credential rows
   with the same scoped ids the providers use, so a migrated user's next OAuth
   login lands on the existing account. No database schema changed.

### Tests added

`internal/server/auth/google_test.go`: `TestGoogleLoginURLContainsPKCEAndState`,
`TestGoogleCallbackRejectsBadIssuer`, `TestGoogleCallbackRejectsBadAudience`,
`TestGoogleCallbackRejectsUnverifiedEmail`, `TestGoogleCallbackRejectsExpiredToken`,
`TestGoogleCallbackReturnsStableSubjectAndVerifiedEmail`,
`TestGoogleCallbackAccessDenied`, `TestGoogleFactoryRequiresBothSettings`.

`internal/server/auth/github_test.go`: `TestGitHubLoginURLContainsPKCEAndState`,
`TestGitHubUsesNumericIDAsScopedID`, `TestGitHubRequiresVerifiedPrimaryEmail`
(no emails / unverified primary / verified non-primary),
`TestGitHubDisplayNameFallsBackToEmail`, `TestGitHubFactoryRequiresBothSettings`,
`TestGitHubCallbackAccessDenied`.

`internal/server/logging/redact_test.go`: `TestIsSecret`,
`TestSecretsNotLogged` (R1's named test), `TestSecretValueTypeRedacts`.

`internal/server/settings/store_test.go`: `TestRestartRequiredSetting` extended
with the five OAuth settings.

`internal/server/main/oauth_test.go`: `TestGoogleCallbackNewUserCreatesVisitor`
(role, display name, derived handle), `TestGoogleCallbackLinksByVerifiedEmail`,
`TestGoogleCallbackExistingScopedId`, `TestSignupPageOffersConfiguredProviders`.

`internal/server/database/legacy/import_test.go`: `TestImportOAuthCredentials`
(Google string id, GitHub numeric id).

`internal/server/main/auth_test.go`'s `beginFakeAuth` now takes an
`auth.Provider`, so the same helper starts the real Google provider in the
tests above.

### Definition of done

- `./scripts/run-tests.sh` passes (exit 0) and `make build` passes.
- The manual part (log in with GitHub on a dev instance) needs a real OAuth
  app and was **not** run here: it requires `GITHUB_CLIENT_ID`/`_SECRET`,
  a registered callback `http://local.sandstorm.io:8000/login/github/callback`
  (note the port comes from `BASE_URL`, which `make dev` sets) and a public
  URL for GitHub to redirect back to. The automated tests cover the same
  callbacks through the real provider code against `httptest` endpoints; the
  manual run only adds provider-side consent.
