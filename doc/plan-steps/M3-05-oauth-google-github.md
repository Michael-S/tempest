# M3-05 - Google and GitHub OAuth login

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.5
Depends on: M3-04
Blocks: nothing (M3-06 is deferred)
Size: 3-4 days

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
