# M17-02 - LDAP login and group-to-role mapping

Milestone: M17 - Sandstorm parity completion
Plan item: M17.2
Depends on: M3-04, M3-07a
Blocks: nothing
Size: 2-3 days
Status: implemented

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

## Implementation notes

Implemented 2026-12-25. Files:

- `capnp/settings.capnp`: appended the twelve LDAP settings with schema
  defaults: `LDAP_ENABLED` (false), `LDAP_URL`, `LDAP_STARTTLS` (false),
  `LDAP_ALLOW_INSECURE` (false), `LDAP_BIND_DN`, `LDAP_BIND_PASSWORD`,
  `LDAP_BASE_DN`, `LDAP_USER_FILTER`, `LDAP_UID_ATTR` (`uid`),
  `LDAP_EMAIL_ATTR` (`mail`), `LDAP_DISPLAY_NAME_ATTR` (`cn`),
  `LDAP_GROUPS_ATTR` (`memberOf`). All are restart-required
  (`internal/server/settings/store.go` + `store_test.go`).
- `internal/common/types/types.go`: `LDAPCredential = "ldap"`.
- `internal/server/auth/auth.go`: optional `FormProvider` (`FormAction` +
  `HandleForm`) and `StartupWarner` (`LogStartupWarning`) interfaces;
  `Result.Groups []string`; `Registry.Load` calls `LogStartupWarning` once
  after registering. Existing redirect providers are unchanged.
- `internal/server/auth/ldap.go`: `LDAPConfig`, `LDAPDirectory` (test seam),
  `NewLDAPProvider`, `LDAPFactory`, `LDAPProvider` (Provider + FormProvider +
  DisplayNamer "LDAP" + StartupWarner). Uses
  `github.com/go-ldap/ldap/v3 v3.4.15` (promoted to a direct dependency in
  `go.mod`; added to `make update-deps`). `NewLDAPProvider` refuses non-ldap(s)
  URLs, a missing base DN, `LDAP_BIND_DN` without `LDAP_BIND_PASSWORD`, a plain
  `ldap://` URL without StartTLS or `LDAP_ALLOW_INSECURE=true`, and a
  `LDAP_USER_FILTER` without `{{username}}` or that does not compile. TLS
  config defaults to system roots, `ServerName` from the URL, min TLS 1.2;
  ldaps uses it on dial, StartTLS on the plain connection. The search filter
  comes from configuration with the username passed through
  `ldap.EscapeFilter`; direct binds use `ldap.EscapeDN`. Service-bind path
  (`LDAP_BIND_DN` set): service bind, one search (0 or >1 entries is a
  credential refusal), user bind. Direct path: bind as
  `<uidAttr>=<escaped username>,<baseDN>`, then search as the user. Only the
  DN, display name, email and group values leave `HandleForm`; passwords are
  discarded and never logged. Empty, blank and NUL-bearing passwords are
  refused before any directory call. Directory errors map to
  `"invalid username or password"` or `"the login directory is unavailable;
  try again later"`; the underlying error is only on the Go `Cause` (debug
  log), never in the user-facing message.
- `internal/server/main/auth.go`: `installAuthRoutes` installs `GET
  /login/<type>` (form) and `POST <FormAction>` for `FormProvider`s;
  `beginFormAuth` renders `login-ldap.html` and seals state (with any
  `?invite=` token) in the existing state cookie; `finishFormAuth` bounds the
  body (16 KiB), checks the sealed state cookie/hidden state before directory
  I/O, rate limits (20/min per source IP + 10/min per submitted name, the
  existing `rateLimiter`), calls `HandleForm`, then the existing
  `completeLogin`/cookie tail. `completeLogin` refreshes an existing LDAP
  account's role (and after verified-email linking) in the same transaction
  and picks a creation role via `ldapCreationRole`.
- `internal/server/main/ldap.go`: `ldapCreationRole` (invite/visitor base, a
  matching mapping may raise it, never lower it on creation) and
  `applyLDAPRole` (desired role = highest effective mapping, else visitor;
  demoting the last enabled admin is refused: role kept, warning logged and
  audit row `ldap.role kept=admin ... reason=last-admin`; every actual change
  writes an `ldap.role` audit row with no acting account).
- `internal/server/database/migrations.go`: migration **20**, `groupRoleMap`
  (`"group"` TEXT, `role` TEXT, `confirmedAt` INTEGER, `confirmedBy` TEXT
  REFERENCES accounts(id), PRIMARY KEY (`"group"`, role)). Next free migration
  is **21**. `internal/server/database/ldap.go`: `GroupRoleMapping`,
  `GroupRoleMappings`, `AddGroupRoleMapping`, `DeleteGroupRoleMapping`,
  `ConfirmGroupRoleMapping`, `EffectiveLDAPRole`, `OtherEnabledAdmins`.
  `database.DeleteAccount` NULLs `groupRoleMap.confirmedBy` like other
  attribution columns.
- `internal/server/main/admin_ldap.go` + `templates/admin-ldap.html`:
  `/admin/ldap` (admin-only, CSRF-protected) lists mappings with effective vs
  "pending confirmation" status, adds/removes mappings, confirms admin
  mappings, and shows the transport mode (never the bind password). Routes:
  `POST /admin/ldap/mappings`, `/admin/ldap/mappings/delete`,
  `/admin/ldap/mappings/confirm`. Audit actions: `ldap.mapping.add`,
  `ldap.mapping.remove`, `ldap.mapping.confirm`, `ldap.role`. Admin home links
  the page. Confirmation is stored on the mapping row; deleting and re-adding
  resets it.
- `internal/server/main/templates/login-ldap.html`: server-rendered
  username/password form (labels, autocomplete, state hidden field).
- `internal/server/main/main.go`: registers `auth.LDAPFactory()` after the
  other providers. The shell/signup provider button is the existing generic
  `providers` list (`signupProviders` + shell bootstrap): `LDAPProvider`
  implements `DisplayNamer` ("LDAP"), so `/login/ldap` appears as
  "Continue with LDAP" with `?invite=` carried; no shell JS change was needed.
- Legacy import: `import.go` decodes `services.ldap.id` and imports it as
  `credentials(type='ldap', scopedId=<the DN>)` (no email/password);
  `verify.go`'s independent expectation counts it. `M7-05a` gained rows for
  LDAP credentials (done, `TestImportLDAPCredential`) and `groupRoleMap` (no
  source data); `doc/migrate-from-sandstorm.md` carries the matching rows for
  `TestMigrateDocMatchesParityTable`. Existing unknown-service tests used SAML
  as the unsupported service until M17-03 implemented SAML; they now use
  `password`.
- Operator docs: `doc/configure.md` (twelve settings), `doc/users.md` (LDAP
  login + mapping precedence/TLS/outage), `doc/develop/api-compat.md` (LDAP
  implemented; SAML later implemented in M17-03), `doc/index.md`,
  `doc/roadmap.md`, `doc/migrate-from-sandstorm.md`, `env.sh.example`.

Choices and deviations (numbered):

1. **`groupRoleMap` shape.** Multi-row `("group", role)` primary key (a group
   may map to several roles; highest effective role wins) plus `confirmedAt`/
   `confirmedBy` on the row for the one-time admin confirmation. The column is
   named `"group"` (quoted; SQL keyword) as the Requirement names it.
2. **Form-provider contract.** The optional `FormProvider` interface in
   `internal/server/auth` installs `GET /login/<type>` and `POST
   FormAction()`; a form provider has no redirect callback route and
   `HandleCallback` refuses. `StartupWarner` is a second optional interface so
   `Registry.Load` can log the one insecure-bind warning with its logger
   without changing the `Factory.Build` signature.
3. **Admin confirmation means the mapping row.** Confirming a `group ->
   admin` mapping makes every later member of that group admin on their next
   login; it records `confirmedAt`/`confirmedBy` and an audit row. Removing or
   re-adding the mapping requires a new confirmation. Non-admin mappings are
   effective immediately.
4. **Role refresh semantics (defaults chosen in design_choices.md).** On an
   existing LDAP login, no effective mapping sets the account to `visitor`
   (directory authority), except the last enabled admin, who keeps `admin`
   with a warning and an audit row (`kept=admin ... reason=last-admin`). On
   creation the invite role (or visitor) is the base and a mapped role may
   raise it but never lower it; unmapped new accounts keep the invite role.
5. **Admin UI path** is `/admin/ldap` (single page for the mapping table and
   LDAP status). The design_choices.md defaults answer for the shell surface
   was the server-rendered `/login/ldap` form plus the generic provider button
   link, not a password form inside the shell.
6. **Rate limits** are 20 attempts/minute per source IP and 10/minute per
   submitted name (case-insensitive), using the existing in-memory limiter;
   they return 429 with a generic message. This is a speed bump, not
   accounting, like the other limiters.
7. **Test seam.** `LDAPConfig.Directory` (an `LDAPDirectory`) and
   `LDAPConfig.TLSConfig` let tests assert a rejected password never reaches a
   bind, inject directory errors, and check TLS config without a live
   directory. No real LDAP server bind was run here; the default go-ldap dial/
   search/TLS path is compile-checked and its pure policy helpers are tested,
   while the bind/search orchestration is exercised through the fake directory
   (`TestLDAPStoresCredentialNotPassword` etc. in `servermain`).
8. **Directory email authority.** Because a bind is TLS-protected unless
   `LDAP_ALLOW_INSECURE=true` is set explicitly, the directory's email value is
   treated as verified for account linking (R4), the same as a verified
   provider email.

Tests (all named tests present; RED proven by seven mutations: removing the
empty-password guard, dropping the TLS-build refusal, leaking `err.Error()` as
the user message, dropping the admin-confirmation filter in
`EffectiveLDAPRole`, disabling the last-admin guard, replacing the invite
creation role with visitor, and storing the password as the credential scoped
id — each made its named test fail):

- `internal/server/auth/ldap_test.go`: `TestLDAPRejectsEmptyPassword`,
  `TestLDAPRequiresTLSByDefault`, `TestLDAPFactoryDisabledAndWarning`,
  `TestLDAPHandleFormReturnsCredential`, `TestLDAPDirectoryFilterAndTLS`,
  `TestLDAPProviderIdentity`.
- `internal/server/main/ldap_test.go`: `TestLDAPStoresCredentialNotPassword`,
  `TestLDAPGroupRolePrecedence`, `TestLDAPLastAdminGuard`,
  `TestLDAPInviteRoleOnCreation`,
  `TestLDAPLoginRespNotLeakingDirectoryErrors`,
  `TestLDAPProviderListedOnLoginAndSignup`, `TestLDAPAdminMappingUI`.
- `internal/server/database/legacy/import_test.go`: `TestImportLDAPCredential`;
  `TestImportReportsUnknownCredentialService` and `verify_test.go`'s
  secret-redaction fixture switched to the still-unsupported `saml` service.
- Updated: `templates_test.go` (19 templates incl. `admin-ldap`, `login-ldap`),
  `settings/store_test.go` (LDAP settings restart-required), i18n catalog
  (`go generate ./internal/browser/intl/...` added the new keys), and the
  parity/doc test tables.

Definition of done: `make build`, `./scripts/run-tests.sh -count=1 -timeout
30m`, `./scripts/run-js-tests.sh`, `go generate ./internal/browser/intl/...`,
`./scripts/doc-check.sh` all pass. The manual login against a real LDAP
directory was not run (no directory available); the bind policy, filter
escaping, credential storage, role mapping and error paths are covered by the
tests above. No password appears in logs, errors, audit rows or fixtures.
