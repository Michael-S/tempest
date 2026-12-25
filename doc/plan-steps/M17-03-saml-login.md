# M17-03 - SAML 2.0 login provider

Milestone: M17 - Sandstorm parity completion
Plan item: M17.3
Depends on: M17-01 (provider conventions), M3-04, M3-07a
Blocks: nothing
Size: 3-4 days
Status: implemented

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

## Implementation notes

Implemented 2026-12-25. `internal/server/auth/saml.go` implements
`SAMLProvider` (`Provider`, `CallbackMethodProvider`, `CallbackStateProvider`,
`MetadataProvider`) with `github.com/crewjam/saml` v0.6.5 (pinned in `go.mod`);
`github.com/beevik/etree` and `github.com/russellhaering/goxmldsig` are now
direct dependencies too. Files:

- `capnp/settings.capnp`: appended 11 settings — `SAML_ENABLED` (false),
  `SAML_IDP_METADATA_URL`, `SAML_IDP_METADATA_FILE`, `SAML_IDP_ENTITY_ID`,
  `SAML_IDP_SSO_URL`, `SAML_IDP_CERT`, `SAML_SP_ENTITY_ID`,
  `SAML_NAMEID_ATTR`, `SAML_EMAIL_ATTR` (`email`), `SAML_DISPLAY_NAME_ATTR`
  (`displayName`) and `SAML_GROUPS_ATTR` (`groups`). `SAML_ALLOW_UNSIGNED`
  does not exist: signatures are mandatory. All 11 are in
  `restartRequiredSettings` (`internal/server/settings/store.go`).
- `internal/common/types/types.go`: `SAMLCredential = "saml"`.
- `internal/server/auth/auth.go`: optional `CallbackMethodProvider`,
  `CallbackStateProvider` and `MetadataProvider` interfaces (optional so
  existing provider fakes do not widen).
- `internal/server/main/auth.go`: `installAuthRoutes` registers the callback
  method the provider asks for (POST for SAML) and a provider's metadata path
  on the root host only; `finishAuth` takes the callback state from
  `CallbackStateProvider` after wrapping a POST body in a 4 MiB
  `MaxBytesReader`.
- `internal/server/main/saml.go`: `loadLoginProviders` (the single
  registration point, called from `Main`), `samlSPKeyFile` (package var
  defaulting to `config.SAMLSPKeyFile`), and `auditSAMLConfigFailure`
  (`saml.config` audit row with stage + folded/truncated error; never a
  certificate or key).
- `internal/config/derived.go`: `SAMLSPKeyFile =
  <localstatedir>/sandstorm/saml-sp.key` (also set by `SetLocalstatedir`).
- `internal/server/main/ldap.go` + `auth.go`: the LDAP-only role helpers were
  generalised (`creationRole`, `applyMappedRole`, group-mapped credential
  types) so SAML groups use the same `groupRoleMap` table, admin confirmation
  and last-admin guard as LDAP; audit action is `saml.role` for SAML,
  `ldap.role` for LDAP. `samlLegacyScopedID` gives the legacy import fallback.
- `internal/server/main/invites.go`: `providerLabels` gains `SAML`; the
  signup page and shell bootstrap already render every registered provider, so
  no template or shell change was needed.
- `internal/server/database/legacy/import.go` + `verify.go`: map
  `services.saml.id` to `credentials(type='saml', scopedId=<bare NameID>)`;
  the summary/verification count it. Unknown-service tests now use a
  `password` service.
- Operator docs in the code commit: `doc/configure.md` (11 rows),
  `doc/users.md` (SAML method, metadata/ACS URLs, clock skew 2 min, issue
  delay 5 min, request-id TTL 10 min, shared mappings), `env.sh.example`,
  `doc/develop/api-compat.md`, `doc/index.md`, `doc/roadmap.md`. The parity
  row (`M7-05a`) and `doc/migrate-from-sandstorm.md` row were updated in the
  separate plan-docs commit.

Choices and deviations (numbered):

1. **SP signing key persistence.** R1 names no SP key setting, and an
   ephemeral key would change the SP metadata certificate on every restart
   (breaking IdP imports). The provider loads or creates a self-signed RSA
   2048 key + 10-year certificate in `<localstatedir>/sandstorm/saml-sp.key`
   (mode 0600) and advertises it in metadata; expiry regenerates the certificate
   with the same key. If the file is absent/unreadable in a test harness the
   provider falls back to an ephemeral key only when no `KeyFile` is given.
2. **Bindings and routes.** AuthnRequests are sent with the HTTP-Redirect
   binding (signed with `dsig.RSASHA256SignatureMethod`, which puts `SigAlg`/
   `Signature` on the redirect URL); the IdP metadata must have an HTTP-Redirect
   SingleSignOnService endpoint. The response is accepted only by POST to
   `/login/saml/callback`; SP metadata is `GET /saml/metadata` on the root host.
   Encrypted assertions are refused (the SP does not advertise an encryption
   key).
3. **Exactly one signed assertion.** `prevalidateSAMLResponse` requires a
   `Response` root with `Destination` equal to the ACS URL, exactly one plain
   `Assertion` child and no `EncryptedAssertion`, and that assertion must carry
   its own `Signature`. `HandleCallback` additionally requires
   `assertion.Signature != nil`. This rejects an unsigned assertion even when
   the Response is signed (crewjam/saml would otherwise accept it) and rejects
   multiple assertions. An unsigned Response with a signed assertion is accepted
   (the assertion's `Recipient` is pinned to the ACS URL); a present Response
   signature is still verified by the library. `RejectSHA1Signatures` is on.
   Clock skew (`MaxClockSkew`) is 2 minutes, `MaxIssueDelay` 5 minutes; the
   library validates `InResponseTo`, `Audience`, Issuer, and `NotBefore`/
   `NotOnOrAfter` for both Response and assertion.
4. **Request-id store.** Pending AuthnRequests are kept in a bounded in-memory
   map keyed by the sealed state value (`RelayState`), 10-minute TTL, cap 4096
   with oldest eviction, and a synchronous sweep on every store/consume (no
   background goroutine). `HandleCallback` consumes the entry first, before
   parsing/validating, on success and failure paths, so replay fails. The
   framework compares `RelayState` with the sealed state value via `CheckState`;
   the invite token comes only from the sealed state cookie (`st.InviteToken`),
   never from a form field or IdP-supplied RelayState.
5. **Subject id and attributes.** `SAML_NAMEID_ATTR` when set reads that
   attribute; when empty the assertion's Subject NameID is used and a transient
   NameID is refused. The stored scoped id is `<IdP entityID>|<subject id>`.
   Email comes from `SAML_EMAIL_ATTR` (falling back to an emailAddress-format
   NameID), display name from `SAML_DISPLAY_NAME_ATTR`, groups from
   `SAML_GROUPS_ATTR`; a signed assertion's email is authoritative for account
   linking, like a TLS LDAP bind.
6. **Role mapping and audit.** SAML uses the shared `groupRoleMap` table and
   the same refresh/confirmation/last-admin rules as LDAP; SAML role changes
   audit as `saml.role`, configuration failures as `saml.config`. The
   `saml.config` hook is passed into `SAMLFactory` and called for factory
   config errors and lazy metadata fetch/read/parse errors; only a fixed stage
   and folded/truncated error text are stored, never a certificate, private key
   or SAML XML. `SAMLFactory(auth.SAMLOptions{...})` replaced a plain factory
   signature so the server can pass the audit hook and key path.
7. **Lazy IdP metadata.** Explicit mode builds the `EntityDescriptor` at
   startup (requires entityID + SSO URL + cert). Metadata URL/file mode reads
   lazily on the first login and caches for one hour; URLs must be `http(s)`
   with a host and no URL credentials; metadata must have an entityID matching
   `SAML_IDP_ENTITY_ID` when set, a SingleSignOnService and a signing
   certificate. A metadata fetch/parse failure on login is audited and fails
   the login with a generic page.
8. **Legacy import fallback.** The importer stores Sandstorm's bare
   `services.saml.id` (no issuer is present in snapshots). `completeLogin`
   first looks up the issuer-scoped credential and, on a miss for `saml`, tries
   the bare part after `|`, so migrated SAML accounts still log in. No
   credential is rewritten.
9. **Docs/button.** The generic shell/signup provider button machinery already
   existed from M17-01; only the `SAML` label was added. No new `en.json` keys
   were needed; `go generate ./internal/browser/intl/...` produced no diff.

Tests (all named tests present; RED proven by mutations of `SignatureMethod`
(redirect unsigned), the unsigned-assertion checks (accepted), and the pending
`delete` in `consumeRequest` (replay accepted)):

- `internal/server/auth/saml_test.go`: `TestSAMLAuthnRequestSignsAndStoresIdOnce`,
  `TestSAMLRejectsUnsignedAssertionEvenWithSignedResponse`,
  `TestSAMLRejectsWrongDestinationAudienceIssuerAndTimes` (wrong Destination,
  Audience, Issuer, expired and not-yet-valid times),
  `TestSAMLRejectsReplayOfRequestId`, `TestSAMLInviteFromStateOnly`,
  `TestSAMLFactoryDisabledAndWarning` (disabled/complete/incomplete settings
  and the audit hook).
- `internal/server/main/saml_test.go`: `TestSAMLMetadataRouteRootHostOnly`
  (root-host-only metadata, ACS/entity id, signed redirect, signup button),
  `TestSAMLConfigFailureAudited`, `TestSAMLRoleMappingAndNoAutoAdmin`,
  `TestSAMLLegacyBareCredentialLogin`.
- `internal/server/database/legacy/import_test.go`: `TestImportSAMLCredential`;
  unknown-service and secret-redaction fixtures switched to `password`.
- Updated: `internal/server/settings/store_test.go` (SAML restart-required
  names).

Definition of done: `make build`, `./scripts/run-tests.sh -count=1 -timeout
30m`, `./scripts/run-js-tests.sh`, `go generate ./internal/browser/intl/...`,
`./scripts/doc-check.sh` all pass. The manual login against a real SAML IdP
was not run (no IdP available; no network tests); the signature, replay,
timing, audience/issuer/destination, invite and role paths are covered by the
in-memory IdP fixture tests above. No secret/private key enters logs or audit
rows.
