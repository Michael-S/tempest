# M17-01 - Generic OIDC login provider

Milestone: M17 - Sandstorm parity completion
Plan item: M17.1
Depends on: M3-04, M3-07a
Blocks: M17-03
Size: 1-2 days
Status: planned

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
