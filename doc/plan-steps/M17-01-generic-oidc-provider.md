# M17-01 - Generic OIDC login provider

Milestone: M17 - Sandstorm parity completion
Plan item: M17.1
Depends on: M3-04, M3-07a
Blocks: M17-03
Size: 1-2 days
Status: implemented

## Context

Tempest's login framework is `internal/server/auth/auth.go` (`Provider`,
`Registry`, `Factory`, sealed state cookie) with Google and GitHub providers in
`internal/server/auth/{google,github}.go` and startup registration in
`internal/server/main/auth.go`. The schema has a generic `credentials` table
and `M3-04` stores provider subject ids; `M3-05` deliberately implemented only
Google/GitHub. Sandstorm supports a generic OIDC provider. Line numbers are as
of Tempest commit `9e1fb85`.

## Goal

An operator can configure one generic OpenID Connect provider by issuer URL
(discovery) or explicit endpoints, and users can sign in with it through the
existing login/signup/invite flows.

## Requirements

R1. Add settings in `capnp/settings.capnp` (append to `adminSettings`, no
   ordinals): `OIDC_ENABLED`, `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`,
   `OIDC_CLIENT_SECRET` (secret), `OIDC_SCOPES` (default
   `openid profile email`), optional explicit authorization/token/userinfo/
   jwks endpoints and `OIDC_DISPLAY_NAME`.
R2. Implement `internal/server/auth/oidc.go` using `auth.Provider`. Discover
   `.well-known/openid-configuration` when the explicit endpoints are absent;
   cache discovery with bounded refresh; every HTTP call has a timeout.
R3. Use an issuer-scoped credential id (`<issuer>|<sub>`) in
   `credentials(type='oidc')`; never store provider tokens or passwords.
   Accepted email must be from a verified claim (`email_verified` true or
   provider-specific equivalent); carry it via `auth.Result.Email` only for
   account linking per the existing rules.
R4. Show a login/signup button when configured, with the display name. Carry
   invite tokens through `auth.State.InviteToken`; apply the account creation
   and linking rules already used by Google/GitHub (do not create an account
   bypassing invites/registration policy).
R5. Verify ID-token signatures against the discovered JWKS, check `iss`,
   `aud`, `exp`, `nbf`, and `nonce`; reject an unsigned or mismatched token.
   Use PKCE (`S256`) and the existing state cookie.
R6. Invalid/missing settings disable the provider with one startup warning,
   matching `auth.Registry.Load`. Never log client secrets or tokens.
R7. Add an admin-settings note for restart-required OIDC settings and document
   the callback URL `<BASE_URL>/login/oidc/callback`; update
   `doc/configure.md`, `doc/users.md`, and `doc/develop/api-compat.md`.

## Design

Register a `Factory{Type:"oidc"}` alongside the existing providers. The
callback exchanges the code with PKCE, validates the id token through a
`github.com/coreos/go-oidc/v3`-style verifier or a small JWKS verifier (choose
and pin one dependency), then returns `auth.Result`. Keep the provider
stateless per request except for discovery/JWKS caches.

## Steps

1. Append OIDC settings and document secret handling.
2. Add the provider and its settings factory; register it in `main/auth.go`.
3. Add the conditional button in `internal/server/embed/shell/views/shell.js`
   and the server template login page if it renders providers.
4. Add tests and docs.

## Tests

- `TestOIDCProviderLoginURL`: state/nonce/PKCE/redirect parameters.
- `TestOIDCCallbackVerifiesToken`: valid, wrong issuer, wrong audience,
  expired, bad signature, missing verified email.
- `TestOIDCConfigMissingDisablesProvider`: no registration and one warning.
- `TestOIDCInviteCarryThrough`: invite token survives the redirect state.
- `TestLoginButtonsOIDC`: shell/template shows the button only when configured.

## Legacy import parity

Add a mapping row for `credentials(type='oidc')` scoped ids if imported
Sandstorm snapshots contain OIDC credentials; otherwise state explicitly that
no Sandstorm OIDC widget data maps and leave the row out. No database schema
change is required.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `go generate ./internal/browser/intl/...`
if shell strings changed; `./scripts/run-js-tests.sh` for shell changes;
`./scripts/doc-check.sh`. No secrets in logs or fixtures.

## Pitfalls

- Do not treat an unverified email as an account-linking key.
- A provider that silently skips required settings must not leave a dead
  `/login/oidc` route returning 500.
- OIDC discovery URLs can redirect or be slow; bound the client timeout and
  block non-http(s) issuers.

## Implementation notes

Implemented 2026-12-25. Files:

- `capnp/settings.capnp`: appended `OIDC_ENABLED` (bool, default false),
  `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`,
  `OIDC_SCOPES` (default `openid profile email`),
  `OIDC_AUTHORIZATION_ENDPOINT`, `OIDC_TOKEN_ENDPOINT`,
  `OIDC_USERINFO_ENDPOINT`, `OIDC_JWKS_ENDPOINT` and `OIDC_DISPLAY_NAME`.
- `internal/common/types/types.go`: `OIDCCredential = "oidc"`.
- `internal/capnp/cookie.capnp` + `internal/server/session/authstate.go`:
  `AuthState.nonce @5` (append-only) carries the OIDC nonce through the
  sealed state cookie; `auth.State.Nonce` is filled by `auth.NewState` and
  preserved by `WriteStateCookie`/`ReadStateCookie`.
- `internal/server/auth/oidc.go`: `OIDCConfig`, `NewOIDCProvider`,
  `OIDCFactory`. Uses `github.com/go-jose/go-jose/v4` (already in the module
  graph via lego, promoted to a direct dependency); the `go.mod` change is
  that promotion (`go.sum` unchanged).
- `internal/server/auth/auth.go`: optional `DisplayNamer` interface.
- `internal/server/main/main.go`: registers `auth.OIDCFactory()`.
- `internal/server/settings/store.go`: all ten OIDC settings are
  restart-required; restart-setting tests updated.
- `internal/server/main/invites.go`: `signupProviders` uses
  `DisplayNamer.DisplayName()` when present (so the button label is
  `OIDC_DISPLAY_NAME`) and gives `signupProvider` JSON tags.
- `internal/server/main/shell_bridge.go`: bootstrap response gains
  `providers` (`[{type,label}]`) so the shell login form can show configured
  provider buttons.
- `internal/server/embed/shell/views/shell.js`: login form renders a
  `login-providers` section with `<a href="/login/{type}">Continue with
  {label}</a>` links only when the bootstrap lists providers; new catalog keys
  `login.continue_with` and `login.or_providers` in
  `internal/browser/intl/locales/en.json`; new class/path literals added to
  `jstest/string-allowlist.txt`.
- Operator docs updated: `doc/configure.md` (all ten settings),
  `doc/users.md` (login method + invite provider wording),
  `doc/develop/api-compat.md` (LDAP/SAML gap row), `env.sh.example`.

Behaviour and deviations (numbered):

1. **Verifier dependency.** The Design offered `go-oidc` or a small JWKS
   verifier; chose `github.com/go-jose/go-jose/v4`, which was already in the
   module graph (indirect via lego) and needs no new download. Only asymmetric
   algorithms (`RS*`, `PS*`, `ES*`) are accepted at parse time, so an unsigned
   (`alg: none`) or HMAC token is rejected.
2. **Discovery is lazy.** Discovery is fetched on the first login that needs a
   missing endpoint (not at startup), so an unreachable or slow provider cannot
   block server startup. Metadata and JWKS are cached for one hour under a
   mutex; a missing `kid` refetches the JWKS once (key rotation); discovery
   must name the same issuer as `OIDC_ISSUER_URL`, and all endpoints and
   redirect targets must be `http`/`https`. The HTTP client copies the given
   client with a 10 s timeout and at most 3 redirects.
3. **Explicit endpoints override discovery.** Discovery is only requested when
   the authorization, token or JWKS endpoint is missing; `userinfo` is optional
   and is only fetched when the ID token has no verified email (its
   `email_verified` must be true and its `sub` must agree with the ID token).
4. **Issuer-scoped credential id.** `ScopedID` is
   `<canonical issuer>|<sub>`, with trailing slashes trimmed from the issuer.
   No provider tokens or secrets are stored or logged.
5. **Nonce transport needed a cookie field.** `M3-04`'s sealed `AuthState`
   had no nonce; this step appends `nonce @5` to `internal/capnp/cookie.capnp`
   and adds `auth.State.Nonce`, generated by `NewState`. Existing Google/GitHub
   cookies keep working (empty nonce is ignored by those providers). No
   database schema change.
6. **Button surface.** `signup.html` already renders every registered provider;
   `login-dev.html` does not render providers (only the dev form), so the login
   button was added to the shell's login form via the bootstrap `providers`
   list. The shell shows all configured providers (Google, GitHub, OIDC), not
   only OIDC.
7. **Requirement wording "invalid/missing settings disable the provider with
   one startup warning"** is satisfied by `auth.Registry.Load`: disabled,
   missing client pair/redirect base, non-http issuer and non-http explicit
   endpoints all return an error from the factory, logging
   `oidc login disabled: ...` once and installing no `/login/oidc` route.
8. **Verified email policy.** Login requires a verified email claim (from the
   ID token or the userinfo fallback), matching Google/GitHub; an unverified
   address never links accounts. `email_verified` accepts boolean or
   `"true"`/`"false"` strings via the shared token parser.

Legacy import parity: no database schema change. Sandstorm `dev` has no
generic OIDC credential service in its user documents (the importer maps dev,
email, Google and GitHub services and warns/skips unknown service names), so
there is no OIDC mapping to add and no `M7-05a` parity row; OIDC credentials
from an imported user would be skipped with the existing unknown-service
warning.

Tests (all RED-proven by mutation of `oidc.go` for signature verification,
audience, nonce, verified-email guard and discovery caching):

- `internal/server/auth/oidc_test.go`: `TestOIDCProviderLoginURL`,
  `TestOIDCCallbackVerifiesToken` (valid, wrong issuer, wrong audience,
  expired, not-yet-valid `nbf`, bad signature, unsigned token, wrong nonce,
  userinfo fallback, missing verified email, missing email),
  `TestOIDCConfigMissingDisablesProvider` (disabled, missing client pair,
  non-http issuer, complete settings), `TestOIDCInviteCarryThrough`,
  `TestOIDCProviderUsesDiscoveryDocument` (lazy discovery, cache hit).
- `internal/server/main/oidc_test.go`: `TestLoginButtonsOIDC` (signup page
  label/href, bootstrap `providers`, `/login/oidc` route).
- `internal/server/embed/jstest/shell_view.test.js`: "login form shows
  configured provider buttons".
- Updated `internal/server/main/auth_test.go` (`beginFakeAuth` carries the
  state cookie's nonce) and `internal/server/settings/store_test.go`
  (restart-required OIDC names); added `OIDC_CLIENT_SECRET`/new settings to
  `doc/configure.md` for `doc-check`.

Definition of done: `make build`, `./scripts/run-tests.sh -count=1 -timeout
30m`, `./scripts/run-js-tests.sh`, `./scripts/doc-check.sh` all pass. The manual
provider login against an external IdP was not run; the discovery, token,
JWKS, signature, claim and userinfo paths are covered by the httptest tests
above. No secrets appear in logs or fixtures.
