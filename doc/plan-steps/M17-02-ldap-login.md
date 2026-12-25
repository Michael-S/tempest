# M17-02 - LDAP login and group-to-role mapping

Milestone: M17 - Sandstorm parity completion
Plan item: M17.2
Depends on: M3-04, M3-07a
Blocks: nothing
Size: 2-3 days
Status: planned

## Context

The deferred design constraints are recorded in `M3-06-ldap-saml-deferred.md`:
never store passwords, mapping is configuration, TLS is mandatory by default,
and group-to-role mapping needs an explicit admin-confirmed admin role.
`internal/server/auth` currently exposes redirect providers only; LDAP is a
form-post provider. Line numbers are as of Tempest commit `9e1fb85`.

## Goal

Users can sign in with an LDAP username/password (TLS bind per login), and
configured directory groups map to Tempest roles without auto-promoting an
unreviewed admin.

## Requirements

R1. Extend the auth framework with an optional form-provider contract (or a
   provider-owned `/login/ldap` POST handler) without changing existing
   redirect providers. Add settings: `LDAP_ENABLED`, `LDAP_URL`,
   `LDAP_STARTTLS`, `LDAP_ALLOW_INSECURE`, `LDAP_BIND_DN`,
   `LDAP_BIND_PASSWORD` (secret), `LDAP_BASE_DN`, `LDAP_USER_FILTER`,
   `LDAP_UID_ATTR` (default `uid`), `LDAP_EMAIL_ATTR`,
   `LDAP_DISPLAY_NAME_ATTR`, `LDAP_GROUPS_ATTR`.
R2. Implement `internal/server/auth/ldap.go` with a pinned LDAP client
   dependency. A login does one bind with the submitted username/password (or
   service-account search then user bind), discards the password, and stores
   only `credentials(type='ldap', scopedId=<dn/uid>)`. Never log passwords.
R3. Reject empty passwords before binding (including blank/nul forms). Enforce
   TLS: require `ldaps://` or StartTLS unless `LDAP_ALLOW_INSECURE=true`, and
   log one warning at startup when insecure binding is enabled; check
   certificates against the system roots by default.
R4. Apply the existing invite/linking/role rules: a successful bind creates or
   links an account by the stable directory id; verified email may link to an
   existing account only if the directory result is authoritative for that
   email; an invite's role is used on creation.
R5. Add `groupRoleMap(group TEXT, role TEXT, PRIMARY KEY(group, role))` (or a
   single-role table if a group maps to one role; record the choice) and an
   admin UI at `/admin/ldap` (or `/admin/roles`) to edit mappings. Highest
   matching role wins; unmapped users get visitor/role from invite. A mapping
   to `admin` is not effective until an admin confirms it once in the UI;
   record the confirmation and every role change in `auditLog`.
R6. Group membership is refreshed at every login; removing a directory group
   demotes a user on the next login. Do not demote the last admin.
R7. Documentation (`doc/configure.md`, `doc/users.md`,
   `doc/develop/api-compat.md`) must explain TLS requirements, mapping
   precedence, and that a directory outage prevents LDAP login.

## Design

Use a `FormProvider` interface with a submit URL and a `HandleForm` method, so
the existing registry can install both `GET /login/ldap` (render form) and
`POST /login/ldap` (bind). Return generic "invalid credentials" errors; rate
limit attempts by source/account using the existing limiter.

## Steps

1. Extend the provider framework and settings.
2. Add the LDAP provider, bind/search, and credential creation.
3. Add the schema migration and `groupRoleMap` queries; extend the import
   mapping if Sandstorm LDAP credentials exist (scoped id only; no password).
4. Add the admin mapping page and audit entries.
5. Add shell login form and provider button.
6. Add tests and docs.

## Tests

- `TestLDAPRejectsEmptyPassword` (a RED mutation must show bind not attempted).
- `TestLDAPRequiresTLSByDefault` and explicit insecure override warning.
- `TestLDAPStoresCredentialNotPassword` (database has no password field).
- `TestLDAPGroupRolePrecedence`, no-auto-admin confirmation, last-admin guard.
- `TestLDAPLoginRespNotLeakingDirectoryErrors`.
- `TestLDAPInviteRoleOnCreation`.

## Legacy import parity

Schema change adds `groupRoleMap`; import.go maps no Sandstorm LDAP group
configuration (record "no source data" in the parity table), and existing
Sandstorm LDAP credentials import as type `ldap` by scoped id without
re-authentication. Add a fixture case for an LDAP credential row.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.
No plaintext password appears in logs, errors, or test fixtures.

## Pitfalls

- An LDAP bind with an empty password can be treated as an anonymous bind by
  some servers; reject before connecting.
- Do not auto-create an admin from a directory group; confirm and audit.
- LDAP search filters are built from configuration, never from raw user input.
