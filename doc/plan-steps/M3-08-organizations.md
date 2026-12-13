# M3-08 - Organizations and domain-based membership

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.8
Depends on: M3-07b, M2-04, M2-05
Blocks: M6-01b (org-scoped app market), M3-09
Size: 4-5 days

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
