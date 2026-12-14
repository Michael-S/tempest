# M3-08 - Organizations and domain-based membership

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.8
Depends on: M3-07b, M2-04, M2-05
Blocks: M6-01b (org-scoped app market), M3-09
Size: 4-5 days
Status: implemented

## Context

There is no org model. Sharing policy is global: anyone with a link can redeem
(`M2-03`), and guests redeem freely (`M2-05`; the hook for the policy below is
the `TODO(M3-08)` in `ExternalApi.Restore`).

Sandstorm's organizations: users with an email at a configured domain join an
org automatically; orgs have settings (name, logo, splash, ToS/privacy URLs) and
a policy "disallow collaboration with users outside the organization".

## Goal

An admin can define an organization with one or more email domains and a set of
policies. Users whose verified email matches a domain are members. When
"disallow outside collaboration" is on, grants and links cannot be created for
or redeemed by non-members.

## Requirements

R1. Tables:

```sql
CREATE TABLE IF NOT EXISTS orgs (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, domain TEXT NOT NULL UNIQUE,
  logoPath TEXT, splashPath TEXT, tosUrl TEXT, privacyUrl TEXT,
  disallowOutsideCollaboration INTEGER NOT NULL DEFAULT 0,
  createdAt INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS orgMembers (
  orgId TEXT NOT NULL REFERENCES orgs(id),
  accountId TEXT NOT NULL REFERENCES accounts(id),
  joinedAt INTEGER NOT NULL,
  PRIMARY KEY (orgId, accountId)
);
```

   Multiple domains per org: use `orgDomains(orgId, domain)` instead of a column
   if you want that; start with one domain per org and document the limit.
R2. Membership: on login and on email verification, if the account's email
   domain matches an org, insert `orgMembers` (idempotent). Also run a one-time
   backfill at startup for existing accounts.
R3. Policy enforcement, all in one place (`internal/server/main/policy.go`):
   - `CanShareWith(grainOwner, grantee)` - false when the owner's org disallows
     outside collaboration and the grantee is not a member
   - `CanRedeemLink(token, redeemer)` - same check for links
   - `CanCreateGrant` - same
   Return a typed `ErrOutsideCollaboration` that the UI renders as
   "Your organization does not allow sharing outside <org name>".
R4. Anonymous visitors (`M2-05`) are never members; if the owner's org disallows
   outside collaboration, anonymous redemption is refused with a login prompt.
R5. Branding: `GET /org/logo`, `GET /org/splash` served from the org row; the
   login page and shell show them when the visitor's email domain (or a
   `?org=` hint) identifies an org. ToS/privacy URLs are shown as links on the
   signup page (`M3-02`).
R6. Admin UI: org CRUD, domain, policy toggle, logo/splash upload, member list
   (auto-members are shown, removable - removal must not be re-added by the next
   login; store a `orgMembersRemoved(orgId, accountId)` marker or a
   `removedAt` column on `orgMembers`).
R7. `M3-09` uses org membership for the "admin of org" concept only if you add
   it; for release 1, org admins are server admins. State this.

## Design

```go
func (s *server) canCollaborate(tx database.Tx, owner, other types.AccountID) (bool, error) {
    org, err := tx.OrgForAccount(owner)
    if err != nil || org.ID == "" { return true, nil }
    if !org.DisallowOutsideCollaboration { return true, nil }
    return tx.IsOrgMember(org.ID, other)
}
```

## Steps

1. `schema.go`: tables.
2. `queries.go`: org CRUD, membership, `OrgForAccount`, `IsOrgMember`.
3. `policy.go`: the three checks; wire into `M2-03`'s redeem and `M2-04`'s grant
   creation, and into `M2-01`'s link creation.
4. `admin.go`: org routes.
5. Branding routes + login page changes.
6. `make build`.

## Tests

- `TestDomainAutoMembershipOnLogin`.
- `TestMembershipBackfill`.
- `TestOutsideCollaborationBlocksGrant`.
- `TestOutsideCollaborationBlocksLinkRedemption`.
- `TestOutsideCollaborationBlocksAnonymous`.
- `TestSameOrgSharingAllowed`.
- `TestRemovedMemberNotReadded`.
- `TestBrandingServed`.

## Legacy import parity

Sandstorm's export may contain an `organization` document (Oasis only) - for
self-hosted, orgs are typically absent. If present, import name/domain and set
`disallowOutsideCollaboration` from the corresponding flag. Membership is
derived from email domains, so do not import `orgMembers` rows; the startup
backfill recreates them. Add a `M7-05` row noting orgs are optional in the
source and that membership is recomputed.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: create an org for `example.com`, log in as two users at that domain
  and one outside; with the policy on, the outside user cannot be granted access
  and cannot redeem a link.

## Pitfalls

- Email domain matching must use the *verified* email (the `email` credential,
  or the OAuth verified address), never a user-supplied field.
- Subdomains are not domains: `a@sub.example.com` should not match
  `example.com` unless you explicitly opt into suffix matching. Choose exact
  match and document it.
- The policy check belongs on the *server* path for redemption, not only in the
  UI; a token is a bearer credential and must be checked at `Restore`.
- Removing a member who owns grains shared into the org must not delete their
  grains; membership affects sharing only.

## Implementation notes

Post-step line map:

- Schema: `orgs` and `orgMembers` in `internal/server/database/schema.go:273`
  and `:291` (after `grants`). `orgs.domain` is UNIQUE; `orgMembers` has a
  `removedAt` column and a `removedAt IS NOT NULL` test distinguishes a
  removed member. `internal/server/database/orgs.go` has the model
  (`Org`, `OrgMember`) and every query: `OrgForAccount` (:45),
  `IsOrgMember`, `SyncOrgMembership` (:85), `BackfillOrgMembership` (:156),
  `Orgs`/`OrgByID`/`OrgByDomain`/`OrgByEmail`, `CreateOrg` (:262),
  `UpdateOrg`, `SetOrgLogo`/`SetOrgSplash`, `DeleteOrg`, `OrgMembers`,
  `RemoveOrgMember`. `database.DeleteAccount` now also deletes the account's
  `orgMembers` rows.
- Policy: `internal/server/main/policy.go` owns
  `OutsideCollaborationError` (:18), `canCollaborate` (:52) and
  `canCreateSharingLink` (:72). Wired into `makeSharingToken`
  (`viewcontroller.go:153`), `uiViewControllerImpl.AddGrant`
  (`viewcontroller.go:619`) and `ExternalApi.Restore`
  (`external-api.go:135`, with the guest "log in to continue" flag).
- Membership hooks: `server.startSession` (`sessions.go:136`) syncs from the
  account's verified `email` credentials on every login;
  `server.finishLogin` (`auth.go:142`) additionally applies a provider's
  verified address, which is not stored as a credential. Startup backfill:
  `backfillOrgMembership` (`orgs.go:819`), called from `main.go:37`
  (`:38` when this step landed; `M5-01` removed two lines above it).
- Admin and branding: `internal/server/main/orgs.go` — `/admin/orgs` CRUD
  (`handleAdminOrgs` :275, `handleAdminOrg` :409), policy/terms form,
  logo/splash upload (`handleAdminOrgBranding` :554), member removal, delete,
  and the public `/org/logo` / `/org/splash` routes (`handleOrgLogo` :213).
  Audit actions `org.create`, `org.update`, `org.delete`, `org.member.remove`,
  `org.branding`; the admin home page links Organizations. Branding files live
  under the new `config.OrgsDir` (`<localstatedir>/sandstorm/orgs`), stored as
  paths relative to it, re-encoded to PNG and bounded like avatars.
  Signup/login branding: `server.signupBranding` (`orgs.go:842`) feeds
  `signupTmpl` (invite email domain, then an `org` query hint), and the dev
  login page takes `?org=` (`loginDevTmpl`). Terms/privacy links are on the
  signup page.
- Routes are registered in `server.go:589`.

New tests: `internal/server/database/orgs_test.go` (`TestOrgCRUD`,
`TestMembershipSyncExactDomain`, `TestRemovedMemberNotReadded`,
`TestMembershipBackfill`, `TestOrgMembersOrderAndRemoved`,
`TestDeleteAccountRemovesOrgMembers`, `TestEmailDomainParsing`), and
`internal/server/main/orgs_test.go` (the eight named tests plus
`TestOutsideCollaborationBlocksLinkCreation`, `TestAdminOrgLifecycle`,
`TestOrgRoutesRequireAdmin`, `TestSignupPageShowsBranding`).
`internal/server/database/legacy/import_test.go` gained
`TestImportOrganization` and `TestImportWithoutOrganization`.

Deviations and decisions (the step allowed alternatives):

- **One domain per org.** `orgs.domain` is UNIQUE; multiple domains per org
  (the `orgDomains` alternative in R1) are a release-1 limit, stated in the
  schema comment. Matching is exact and case-insensitive: `a@sub.example.com`
  does not join an org for `example.com`.
- **Link creation is refused, not just checked at redemption.** `R3`/`Step 3`
  asks for the policy in M2-01's link creation, but a link has no bounded
  recipient, so under the policy `makeSharingToken` returns
  `OutsideCollaborationError` instead of minting a link that would only work
  for members. Links minted before the policy was enabled are still checked
  per redeemer at `Restore` (the authoritative check). This is the
  release-1 reading of "links cannot be created for non-members".
- **R5 shell branding is not implemented.** The wasm shell
  (`internal/browser`) has no login screen, and adding branding there needs a
  new ExternalApi surface; release 1 implements the server-rendered login and
  signup surfaces. `/org/logo` and `/org/splash` are public and stable, so a
  later shell change can use them without schema work.
- **R6 removal uses the sanctioned `removedAt` column**, not a separate
  `orgMembersRemoved` table: the row is kept (so `SyncOrgMembership`'s
  `ON CONFLICT DO NOTHING` cannot resurrect the member) and the admin page
  lists removed members as "removed". Membership affects sharing only; a
  removed member keeps their grains and grants.
- **R7: org admins are server admins.** No org-scoped role was added; M3-09
  does not need to know about organizations.
- **Provider-only accounts join at login, not at startup.** The backfill sees
  `email` credentials only; a Google/GitHub account's verified address is not
  persisted as an email credential, so its membership is recorded by the next
  login (`finishLogin`). A domain change keeps existing members: membership is
  per account, and only new logins are matched against the new domain.
- **Legacy parity:** `importOrgs` (`internal/server/database/legacy/import.go`)
  maps an optional `organization` document (`_id`, `name`,
  `domain`/`emailDomain`, `disallowOutsideCollaboration`/
  `disallowCollaboration`, `tosUrl`, `privacyUrl`) and ignores a duplicate
  domain. Membership is not imported; the startup backfill derives it from
  imported `email` credentials. Branding assets (Sandstorm `StaticAssets` /
  GridFS) remain an accepted gap. The M7-05a parity row is updated in the
  docs commit for this step.
- **Manual DoD not run.** It needs a privileged `make dev` and two logged-in
  sessions; the policy paths are covered end to end at the capnp level
  (`AddGrant`, `Restore`) and at the database level. `./scripts/run-tests.sh`
  and `make build` pass.

Next step in plan order is `M3-09`.

