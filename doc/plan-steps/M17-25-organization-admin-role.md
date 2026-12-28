# M17-25 - Organization-scoped administration

Milestone: M17 - Sandstorm parity completion
Plan item: M17.25
Depends on: M3-08
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

Tempest organizations derive membership from verified email domains
(`internal/server/main/orgs.go`, `database/orgs.go`) and are administered only
by server admins (documented in `doc/users.md`). Sandstorm has organization-
scoped administration for membership/branding/policy. The admin audit log and
role model are in place. Line numbers are as of Tempest commit `9e1fb85`.

## Goal

A server admin can designate an account as an organization admin who can manage
that organization's membership, branding, terms links, and outside-
collaboration policy, without gaining server-admin powers or access to other
organizations.

## Requirements

R1. Add an org-admin relationship (e.g. `orgAdmins(orgId, accountId, createdAt)`
   or an `orgRole` column) with a migration and database queries; an account
   may administer multiple organizations. Server admins retain full access.
R2. Add authorization helpers used by every org route: server admin or org
   admin for the target org; never allow an org admin to edit another org,
   change server roles, install global packages, or view audit entries outside
   their org scope. Audit every mutation with actor/org/action.
R3. Add `/admin/orgs` (or `/org-admin`) UI scoped to the caller's org(s):
   members list/remove/readd, logo/splash, ToS/privacy, outside-collaboration
   toggle, and designation/removal of org admins by a server admin. Server
   admin pages remain available.
R4. Membership derivation from email domains stays intact; an org admin cannot
   manually add an unverified email member. Removing an org admin never deletes
   the account or grains.
R5. Update `doc/users.md`, admin templates, and tests. If the schema changes,
   follow the legacy import parity rule (no Sandstorm source or map existing
   org membership; add a fixture row).

## Design

Keep server-admin and org-admin authorization as a shared predicate
(`canAdminOrg(account, orgID)`) used by both server templates and shell JSON.
Do not duplicate the role check in templates; resolve an org scope in the route
handler and pass it to queries. Extend the existing orgs panel rather than
building a second page if possible.

## Steps

1. Add schema/migration and `canAdminOrg`/DB methods.
2. Wrap org routes with authorization and filter audit/list queries.
3. Add org-admin UI and server-admin designation control.
4. Add tests and docs.

## Tests

- `TestOrgAdminCanEditOnlyOwnOrgBrandingAndPolicy`.
- `TestOrgAdminCannotChangeServerRoleOrOtherOrg`.
- `TestOrgAdminMembershipRemovalAndReaddition`.
- `TestServerAdminRetainsFullOrgAccess`.
- `TestOrgAdminMutationsAuditedWithScope`.
- `TestMigrationExistingOrgsHaveNoOrgAdmins`.

## Legacy import parity

Add migration; map Sandstorm organization admin rows if the export exposes
them, otherwise document "server admins only after import" and add a fixture
asserting imported orgs have no org admins. Update the import parity table.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not expose server-admin pages to an org admin by sharing the `/admin`
  layout without checking each action's scope.
- Organization membership must remain derived from verified email; a manual
  add is a security hole.
- Deleting an org admin designation must not delete the account.

## Implementation notes

- Migration 26 creates `orgAdmins(orgId, accountId, createdAt)` (PK
  `(orgId, accountId)`, index on `accountId`) and appends
  `auditLog.orgId` (`TEXT NOT NULL DEFAULT ''`, index `auditLog_org`). Old
  audit rows default to no org scope. Next free migration version is now
  **27**.
- Database (`internal/server/database/orgs.go`): `AddOrgAdmin`,
  `RemoveOrgAdmin`, `IsOrgAdmin`, `OrgsAdministeredBy`, `OrgAdmins`, plus
  `ReaddOrgMember` and `ErrOrgMemberNotVerified`. `DeleteOrg` deletes the
  org's `orgAdmins` rows first; `DeleteAccount` deletes the account's
  `orgAdmins` rows. `AuditEntry.OrgID` and `ListAuditForOrgs` support the
  org-scoped audit view; `LatestAuditForAction`/`ListAudit` read the new
  column.
- Server (`internal/server/main/orgs.go`): shared `canAdminOrg(tx, account,
  orgID)` (server admin or org admin of that org) and `requireOrgAdmin` guard
  for `/admin/orgs`, `/admin/orgs/{id}` and `/admin/audit`. Every org
  mutation re-checks `canAdminOrg` inside its write transaction through
  `authorizeOrgRoute`. Org mutations audit through `writeOrgAudit`, which
  sets `auditLog.orgId` and includes `org=<id>` in the detail. Server-admin
  designation/removal is `POST /admin/orgs/{id}/admins` and
  `POST /admin/orgs/{id}/admins/{accountId}/remove`; re-add is
  `POST /admin/orgs/{id}/members/{accountId}/readd`.
- Authorization boundaries taken from R2/R3: an org admin may edit ToS/privacy
  links, outside-collaboration policy and branding, list/remove/readd members
  of their org(s), and view only their orgs at `/admin/orgs` and only their
  orgs' audit rows at `/admin/audit`. Name and domain edits stay server-admin
  only (the org-admin page renders them read-only and `handleAdminUpdateOrg`
  ignores those form fields for an org admin). Create/delete org, org-admin
  designation, `/admin` dashboard, users/roles, apps, settings and all other
  admin pages stay `requireAdmin` (403 for an org admin). Removing an org
  admin deletes only the designation.
- Membership stays derived from verified email: readd clears `removedAt` only
  while the account has a `type='email'`, `login=TRUE` credential whose
  domain equals the org domain, else 400 `ErrOrgMemberNotVerified`.
- Legacy import parity: Sandstorm's `organization` export has no org-admin
  rows, so no mapping exists. `Summary`/`ImportCounts` gained `OrgAdmins`
  (verified as 0), the comment on `importOrgs` documents the "server admins
  only after import" outcome, `TestImportOrganization` asserts imported orgs
  have no org admins, `TestMigrationExistingOrgsHaveNoOrgAdmins` covers the
  migration, and the `organizations` row in `M7-05a`/`doc/migrate-from-sandstorm.md`
  records the gap.
- Templates/i18n: `admin-orgs.html` scopes the list and hides create for an
  org admin; `admin-org.html` renders read-only name/domain, remove vs re-add
  member buttons, and server-admin-only org-admin and delete sections;
  `admin-audit.html` returns an org admin to `/admin/orgs`. New `admin.org.*`/
  `admin.orgs.org_admin_scope` keys added to `en.json`.
- Tests: the six named tests are
  `TestOrgAdminCanEditOnlyOwnOrgBrandingAndPolicy`,
  `TestOrgAdminCannotChangeServerRoleOrOtherOrg`,
  `TestOrgAdminMembershipRemovalAndReaddition`,
  `TestServerAdminRetainsFullOrgAccess`,
  `TestOrgAdminMutationsAuditedWithScope` (all in
  `internal/server/main/org_admin_test.go`) and
  `TestMigrationExistingOrgsHaveNoOrgAdmins` (in
  `internal/server/database/orgs_test.go`), plus database CRUD readd coverage
  in `TestOrgAdminsAndReaddition` and the import assertion. RED proven by
  four mutations (allow-any org, skip verified-email check, drop audit orgId,
  allow org admin identity edits).
- No design_choices.md questions arose; no new capnp ordinals. Manual/local
  DoD commands `make build`, `./scripts/run-tests.sh` and
  `./scripts/doc-check.sh` passed. The full run-tests run had one pre-existing
  TempDir-cleanup flake in `TestShellNotifications` (unrelated to this step;
  passes standalone). Operator doc update: `doc/users.md`.
