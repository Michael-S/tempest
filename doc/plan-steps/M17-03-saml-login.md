# M17-03 - SAML 2.0 login provider

Milestone: M17 - Sandstorm parity completion
Plan item: M17.3
Depends on: M17-01 (provider conventions), M3-04, M3-07a
Blocks: nothing
Size: 3-4 days
Status: planned

## Context

`M3-06-ldap-saml-deferred.md` records the constraints and `crewjam/saml` as the
likely library. Sandstorm `dev` recently hardened SAML token/secret validation
and parsing of signed assertions; the Tempest implementation must explicitly
check signed assertion content and consume the request id once. Line numbers
are as of Tempest commit `9e1fb85`.

## Goal

Operators can configure a SAML IdP (metadata or explicit certificate/SSO URL),
and users sign in with SP-initiated SAML 2.0 through the existing account and
invite flows.

## Requirements

R1. Append settings: `SAML_ENABLED`, `SAML_IDP_METADATA_URL` or
   `SAML_IDP_METADATA_FILE`, `SAML_IDP_ENTITY_ID`, `SAML_IDP_SSO_URL`,
   `SAML_IDP_CERT`, `SAML_SP_ENTITY_ID` (default `<BASE_URL>/saml/metadata`),
   `SAML_NAMEID_ATTR`/`SAML_EMAIL_ATTR`/`SAML_DISPLAY_NAME_ATTR`/
   `SAML_GROUPS_ATTR`, `SAML_ALLOW_UNSIGNED` must not exist; signatures are
   mandatory.
R2. Implement `internal/server/auth/saml.go` with `crewjam/saml` (pinned).
   Provide SP metadata at a documented route (root host only), initiate
   AuthnRequests with signed request ids stored server-side and one-time use,
   and validate on the callback: response and assertion signatures, exactly
   one signed assertion, `InResponseTo`, `Destination`, `Audience`,
   `NotBefore`/`NotOnOrAfter`, and issuer. Reject unsigned assertions even
   when the response is signed.
R3. Consume the request id before account creation side effects and on both
   success and failure paths so replay fails. Use the existing state cookie
   for RelayState/invite only; do not accept an IdP-supplied RelayState that
   changes the invite.
R4. Store credentials as `type='saml'` with a stable issuer+NameID scoped id.
   Map attributes through settings, and map groups through the same
   `groupRoleMap`/role-confirmation mechanism as `M17-02` (if M17-02 is not
   landed, implement the minimal table or depend on it explicitly). Verified
   email linking follows the shared auth rules.
R5. No auto-admin; audit role changes and SAML login configuration failures.
   IdP/SP secrets and private keys never enter logs or `auditLog`.
R6. Document metadata/ACS URLs, clock skew handling (bounded, explicit), and
   request-id TTL.

## Design

Use `samlsp.Middleware` or `crewjam/saml` service-provider primitives; keep the
request-id store small and bounded (TTL 10 minutes) with a sweeper. Put the
callback at `/login/saml/callback` and metadata at `/saml/metadata` only on
the root host. Validate the assertion directly rather than trusting a parsed
attribute helper that ignores signature coverage.

## Steps

1. Add settings and provider skeleton.
2. Implement SP metadata/AuthnRequest and one-time request-id store.
3. Implement callback validation and account/credential mapping.
4. Add the shell/template login button and docs.
5. Add security tests and audit hooks.

## Tests

- `TestSAMLAuthnRequestSignsAndStoresIdOnce`.
- `TestSAMLRejectsUnsignedAssertionEvenWithSignedResponse`.
- `TestSAMLRejectsWrongDestinationAudienceIssuerAndTimes`.
- `TestSAMLRejectsReplayOfRequestId`.
- `TestSAMLInviteFromStateOnly` (IdP RelayState cannot override).
- `TestSAMLRoleMappingAndNoAutoAdmin`.
- `TestSAMLMetadataRouteRootHostOnly`.

## Legacy import parity

Add a parity row for `credentials(type='saml')` scoped ids if present in
Sandstorm snapshots; map the stable id without any tokens. No group config is
imported. No database schema change beyond any shared role-map table from
M17-02; say so explicitly.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.
All security tests pass without network using fixture XML and an in-memory
IdP key.

## Pitfalls

- A signed response can contain an unsigned assertion; check both.
- Do not reuse the OAuth PKCE path for SAML request-id replay protection.
- XML signature wrapping requires checking the signed assertion's exact
  content, not a separately parsed field.
