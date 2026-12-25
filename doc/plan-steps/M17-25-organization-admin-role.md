# M17-25 - Organization-scoped administration

Milestone: M17 - Sandstorm parity completion
Plan item: M17.25
Depends on: M3-08
Blocks: nothing
Size: 2-3 days
Status: planned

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
