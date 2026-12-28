# M7-05a - Import fixtures and mappings

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.5 (part a of two; part b is `M7-05b`)
Depends on: M5-03, M1-02a, M1-06, M1-07, M2-04, M3-01, M3-02, M3-04
Blocks: M7-05b
Size: 1-2 weeks
Status: implemented (2026-12-16); see Implementation notes.

## Context

`internal/server/database/legacy/import.go` imports users, credentials
(dev/email only), packages and grains from a Sandstorm MongoDB snapshot. Earlier
steps add the missing mappings (appIds, owners, grants, invites, OAuth
credentials); this part proves them with a committed fixture and a matrix test.

Because end users migrate once, at feature parity, **the importer is a product
surface**: anything Tempest supports that the importer silently drops is data
loss on the only migration a user will ever do.

## Goal

A deterministic, anonymised snapshot fixture imports into Tempest with every
supported feature preserved, and `import_test.go` asserts the matrix row by row.

## Requirements

### Parity table (fill in and keep current)

| Sandstorm data | Tempest target | Status | Step |
|---|---|---|---|
| accounts, roles, profiles | `accounts` | done | baseline |
| profile name/handle | `accounts.profile` (copied from `profile.name`/`profile.handle`) | done | baseline |
| profile pronouns | `accounts.profile.pronouns` (Sandstorm's `profile.pronoun` string; unknown values fall back to `neutral`) | done | M3-03 |
| profile pictures | not imported: Sandstorm stores an id into `StaticAssets` (plus GridFS), which the importer does not read | accepted gap | M3-03 |
| disabled/suspended accounts | `accounts.disabledAt` stays NULL: Sandstorm deletes users outright (they are absent from the export), and its `suspended` object is not mapped (Tempest has no suspension state) | negative mapping; covered by `TestImportLeavesAccountsEnabled` | M3-07b |
| dev/email credentials | `credentials` | done | baseline |
| OAuth credentials (google/github) | `credentials` (from `services.google.id` (string) and `services.github.id` (numeric, formatted as decimal text); same scoped ids the providers use, so a migrated user re-links) | done | M3-05 |
| LDAP credentials | `credentials` (`type='ldap'`, `scopedId` = `services.ldap.id`, the user's directory DN; no password or email is imported, so the next LDAP bind lands on the same account) | done; covered by `TestImportLDAPCredential` | M17-02 |
| SAML credentials | `credentials` (`type='saml'`, `scopedId` = `services.saml.id`, Sandstorm's bare assertion NameID; no tokens or attributes are imported, and the provider's issuer-scoped login falls back to that bare id, so the next SAML login lands on the same account) | done; covered by `TestImportSAMLCredential` | M17-03 |
| LDAP group-to-role mappings (`groupRoleMap`) | no source data: Sandstorm has no group-role admin mapping table, so the table starts empty and every migrated LDAP user's role is refreshed from the directory on their next login | not imported | M17-02 |
| packages (manifest, ready) | `packages` | done | baseline |
| package `appId` | `packages.appId` (Sandstorm base32 text, copied verbatim) | done | M1-06 |
| package `appVersion` | `packages.appVersion` (from the manifest) | done | M1-06 |
| package `minUpgradableAppVersion` | `packages.minUpgradableAppVersion` (from the manifest) | done | M1-06 |
| package install time | `packages.installTime` (from `createdAt`/`updatedAt`; NULL when absent, which is the common case) | done, gap: NULL means unknown | M1-06 |
| package owner | `packages.ownerAccountId` = NULL, so imported apps are global and visible to every account | done | M1-07 |
| app updates for imported grains | `UpdatableGrains` skips grains whose package `appId` is empty, so two unknown packages never match each other | done | M1-08 |
| Sandstorm app-ID replacement pairs (read-time aliases) | `appids` resolves Sandstorm's replacement pairs at read time; imported package and grain `appId` values are not rewritten, and a grain of an old app ID is offered a visible replacement package as an update | done | M8-01 |
| grains (id, package, title, owner) | `grains` | done | baseline |
| grain trash state | not imported (dropped by export) | accepted | M1-02a |
| grain sharing (`apiTokens` named shares; legacy `grains.users` array when present) | `grants` (grantee = `owner.user.accountId`, grantor = `accountId` or owner, permissions from `roleAssignment` resolved against `cachedViewInfo`) | done; shares whose permissions cannot be resolved are skipped | M2-04 |
| grain sharing tokens | `sturdyRefs` (hash-only, token unrecoverable) | accepted gap | M2-04 |
| API tokens (Sandstorm `apiTokens` documents owned by `webkey` with `forSharing` false) | `apiTokens` (raw sha256 decoded from the base64 `_id`; `accountId` = creator; `petname` → `label` or `"Imported Sandstorm API token"`; permissions from `roleAssignment` resolved against `cachedViewInfo`; `delivery='bearer'` because Sandstorm's `host#token` fragment URL is not a Tempest route; `created`/`expires` copied. Revoked, suspended, trashed, expired, `objectId`, unknown-creator, malformed-`_id` documents and webkey share links (`forSharing` true) are skipped. Covered by `TestImportAPIWebkeyTokens`.) | done; share links remain the accepted gap | M6-03a |
| share token creation time | `sturdyRefs.createdAt` | not imported; new rows get a timestamp, imported/legacy rows stay NULL ("unknown") | M0-04 |
| saved capabilities | not importable; the M8-02 grain settings listing and revoke UI are runtime state, not imported | accepted gap | M4-03a |
| invite keys (`signupKeys`) | `invites` (sha256 of `_id`; role defaults to `user` — a Sandstorm key made an account a user; `createdBy` = first imported admin or NULL; `used` keys get `usedAt` with no redeemer; no expiry; unused key URLs still redeem) | done | M3-02 |
| sessions | not imported (re-login); `csrfToken` is minted at each Tempest login | accepted; every pre-migration cookie has no `sessions` row and is rejected, so users log in once after migrating | M3-01 |
| admin audit trail (`auditLog`) | no source: the table records Tempest admin actions only | not imported | M3-07b |
| activity history | not imported; the feed restarts empty (rows are per recipient and are created only by apps posting activity) | accepted | M4-06a |
| scheduled jobs | not imported: a Sandstorm export carries no scheduled jobs, and a callback object id is meaningful only to the app version that produced it, so a migrated grain starts with an empty schedule (`scheduledJobs`) | not imported | M4-05 |
| email-notification preference (`accounts.emailNotifications`) and ongoing notifications (`ongoingNotifications`) | no source: a Sandstorm export records no per-user email-notification preference, so every migrated account keeps the column default (`1`, meaning on) and can opt out afterwards; ongoing notifications are transient app capabilities and are never imported (the table is also cleared at every server start). `activity.actorId`/`activity.mentioned` (appended by M4-06b) have no source either, because the activity history itself is not imported. Covered by `TestImportAccountsWantEmailNotifications`. | not imported; default keeps digests on | M4-06b |
| organizations | `orgs` from the optional `organization` document (`_id` → id, `name`, `domain`/`emailDomain` → lower-case unique domain, `disallowOutsideCollaboration`/`disallowCollaboration`, `tosUrl`, `privacyUrl`; duplicate domains are skipped). `orgMembers` is **not** imported: membership is derived, and the Tempest startup backfill recreates it from imported `email` credentials (a provider-only account joins on its next login). `orgAdmins` (M17-25) is **not** imported: the Sandstorm `organization` export carries no org-admin rows, so imported organizations stay server-admin-only. Branding (`logo`/`splash` in Sandstorm's `StaticAssets`/GridFS) is not imported. Self-hosted snapshots have no `organization` file and import unchanged. Covered by `TestImportOrganization` / `TestImportWithoutOrganization` (imported orgs have no org admins). | done; membership recomputed, org admins server-only after import, branding accepted gap | M3-08 |
| settings | not imported | accepted | M3-07a |
| grain public ids and published sites | `publishedSites` from `grains.publicId` (a grain with a public id gets one row at the same 22-char id, `accountId` = the grain's owner, `path=''`, `published=1`, `allowScripts=1` because Sandstorm applies no CSP, `createdAt` = import time since the grain document has no public-id timestamp; grains without `publicId` get no row). The files themselves are already in the grain's sandbox under `www/`. Covered by `TestImportPublicId`. | done | M6-02 |
| per-grain cgroup overrides (`grains.memoryMax`, `grains.cpuMax`) | not imported: Sandstorm has no per-grain cgroup limit fields, so both columns stay NULL and imported grains run with the server-wide `MEMORY_MAX`/`CPU_MAX` defaults until an admin sets an override. Covered by `TestImportGrainLimitsDefault`. | not imported; NULL uses server defaults | M6-05a |
| per-grain disk quota (`grains.diskQuota`, `diskUsed`, `diskOverQuota`, `projectId`) | not imported: Sandstorm has no per-grain disk quota, so `diskQuota` stays NULL (the server-wide `DISK_QUOTA_BYTES` default applies), `diskUsed`/`diskOverQuota` start at 0 and are filled by the first 5-minute size check, and `projectId` stays NULL until the disk-quota pass assigns one on a filesystem with project quotas. Covered by `TestImportGrainDiskQuotaDefault`. | not imported; NULL uses server default | M6-05b |
| inbound mailboxes (`mailboxes`) | no source mapping: Sandstorm has no durable mailbox table in the snapshot, so imported grains start with no address and the table starts empty. Covered by `TestImportDoesNotCreateMailboxes`. | not imported; imported grains start with no address | M17-04 |
| inbound mail messages (`mailMessages`) | no source mapping: Sandstorm has no durable mailbox/message table in the snapshot, so imported grains start with no messages and the table starts empty (the table is present in a migrated target). Covered by `TestImportDoesNotCreateMailboxes`. | not imported; imported grains start with no messages | M17-04 |
| grain data directories and Sandstorm-format backup zips | grain data directories from an imported Sandstorm install are already on disk, and a Sandstorm grain backup zip (`data/` plus stream-framed metadata) can be restored with `POST /grain/restore` without a database import; sharing is not restored | done; sharing is not restored from a backup zip | M17-07 |
| grain transfers (`incomingTransfers`/`outgoingTransfers`) | no source mapping: Sandstorm snapshots carry no exportable transfer records and raw transfer tokens are never imported, so the `transfers`/`transferGrains` tables start empty (created by migration 22). Covered by `TestImportDoesNotCreateTransfers`. | not imported; existing transfer tokens stop working | M17-08 |
| per-grain standby overrides (`grains.standbyTimeout`, `standbyDisabled`) | not imported: Sandstorm has no per-grain standby timeout or disable setting, so both columns stay NULL and imported grains use the server-wide `GRAIN_STANDBY_TIMEOUT`/`GRAIN_STANDBY_ENABLED` defaults until an override is set. Covered by `TestImportGrainStandbyDefault`. | not imported; NULL uses server defaults | M17-10 |
| cross-grain powerbox attachments and permission caps (`sturdyRefs.attenuatedPermissions`) | no source mapping: Sandstorm has no cross-grain target attachment or stored permission cap, so the importer creates no target rows and `attenuatedPermissions` stays NULL for every imported row. Covered by `TestImportFixtureCreatesNoCrossGrainAttachments`. | not imported; no cross-grain attachments exist after migration | M17-13 |
| per-view keyring rows (`keyringEntries`) | no source mapping: Sandstorm stores shares as grants and saved capabilities as opaque sturdy refs, not per-view keyring rows, so import creates only each grain owner's root view entry (`isRoot=1`, title falling back to the grain title; `viewTitle`/`createdAt`/`updatedAt` filled by migration 25) and no non-root views. Covered by `TestImportedKeyringRowsMapOrRecordNoMapping`. | not imported; each imported grain gets only its owner's root view | M17-17 |

R1. Every "todo" row lands in its owning step, in the same commit as the schema
   change, with an import test (the rule in `00-index.md`). This step does not
   re-implement them; it verifies them and fixes only gaps the fixture exposes.
R2. Build a fixture: a small, anonymised Sandstorm snapshot under
   `internal/server/database/legacy/testdata/` containing at least two users
   (one admin, one user), two packages, three grains, one shared grain with two
   grantees and different permissions, and one unused invite key. Committing a
   real snapshot is a privacy risk - generate it with a script
   (`testdata/make-fixture.sh`) that produces deterministic BSON, and commit the
   script plus the generated files.
R3. `import_test.go` asserts the full matrix: counts, roles, credentials,
   appIds, grants with exact permission sets, invites redeemable, grains
   openable (with the `M0-05` fake container).
R4. Idempotence: importing twice into a fresh DB works; importing into a
   non-empty DB is refused with a clear error (or merges deterministically -
   choose and document; refusal is safer).
R5. Never log credentials or invite tokens; the summary counts only.
R6. Unknown credential services are reported, not silently dropped.

## Design

```go
func Import(sqlitePath, snapshotDir string, opts Options) (Summary, error) {
    // 1. InitDB (migration is M7-05b)
    // 2. importUsers (accounts, then credentials by type)
    // 3. importPackages (with appId from the mongo doc)
    // 4. importGrains (records cachedViewInfo dimensions; maps a legacy users array)
    //    + importApiTokens (named grants and webkey API tokens from apiTokens)
    // 5. importInvites
    // 6. Summary
}
```

Credential type mapping: Sandstorm's `services` keys are `dev`, `email`,
`google`, `github`, `ldap`, `saml`, `password`(?). Map each to a
`credentials.type` string; unknown services are reported.

## Steps

1. Fixture generator + fixtures.
2. Extend `import.go` for any gap the fixture exposes (owned rows already
   landed earlier; fix only what is missing).
3. `import_test.go` matrix assertions.
4. Idempotence/refusal test.
5. `make build`.

## Tests

- `TestImportFixtureMatrix` (the DoD counts below).
- `TestImportTwiceRefused`.
- `TestImportReportsUnknownCredentialService`.
- `TestImportDoesNotStartContainers`.
- `TestImportFixtureIsDeterministic` (regenerate and compare bytes).

## Definition of done

- `./scripts/run-tests.sh ./internal/server/database/legacy/` passes.
- Importing the fixture yields: 2 accounts with correct roles, 2 packages with
  distinct appIds and versions, 3 grains, 2 grants with exact permission sets,
  1 redeemable invite, 0 warnings for supported data.
- A second import into the same DB is refused.
- Regenerating the fixture produces identical bytes.

## Pitfalls

- Sandstorm's `users` collection mixes accounts and credentials
  (`type: "account" | "credential"`); the importer already does two passes - keep
  that structure and extend it rather than rewriting.
- Permission encodings differ: Sandstorm stores permissions as an array of
  booleans or a role index depending on version. Inspect the fixture and write
  the decoder against real bytes, not against documentation.
- Mongo BSON int64 vs int32: `bson.Raw` gives you the type; do not assume int32
  for `appVersion`.
- Grain ids are 22-char base64url in both systems; do not re-encode.
- The snapshot's `packages` documents may not carry `appId` in old exports.
  Detect and report; do not fabricate one (an app id is a signing key hash).
- Import must not start containers.

## Implementation notes

- **Status/summary.** Implemented. `legacy.Import` now returns
  `(Summary, error)`. `Summary` carries counts only — accounts (total and by
  role), credentials (total plus a `CredentialTypes` map), packages, grains,
  grants, invites, apiTokens, orgs and publishedSites — plus `Warnings
  []string`; no credential, invite token or API token secret is ever placed in
  it (R5). `cmd/sandstorm-import-tool import` prints the counts and warning
  lines.
- **Refusal (R4).** `internal/server/database/importtarget.go` adds
  `database.ErrDatabaseNotEmpty` and `Tx.CheckImportTargetEmpty()`, which
  scans every non-`schemaVersion` table for a row. `Import` checks at the
  start (inside the transaction) and wraps any failure as
  `refusing to import into <path>: database is not empty (...)`. Two imports
  into two fresh databases produce equal summaries; a second import into the
  same database is refused and leaves the rows untouched.
- **Fixture (R2).** `internal/server/database/legacy/testdata/` holds
  `snapshot/{users,packages,grains,apiTokens,signupKeys}` and
  `apps/<pkgID>/sandstorm-manifest`. `testdata/make-fixture.sh` regenerates it
  through `internal/server/database/legacy/fixturegen` (a small package with a
  `make-fixture` command); documents are fixed `bson.D` values with fixed
  timestamps, and `TestImportFixtureIsDeterministic` compares regenerated
  bytes against the committed tree. Contents: 3 accounts (1 admin, 2 users)
  with 5 credentials covering dev/email/Google/GitHub; 2 packages with
  distinct appIds and manifest versions 2 and 5; 3 grains (one with a
  `publicId`); Alpha is shared with Bob (`roleId` 0 → `[true,false,false]`)
  and Carol (`allAccess` → `[true,true,true]`); one unused invite key; one
  valid webkey API token.
- **Reporting (R6, Pitfalls).** `decodeUser` records unknown
  `services.<name>` entries; `importUsers` skips the credential and adds a
  `Summary.Warnings` entry naming the service only (no identifier or secret).
  The two existing `TODO` stdout prints for apiToken permissions that cannot
  be resolved became warnings, and a package with no `appId` in the snapshot
  now produces a warning instead of being imported silently (an app id is a
  signing key hash and is never fabricated). The fixture has only supported
  data, so `TestImportFixtureMatrix` asserts `Warnings` is empty.
- **Tests.** `TestImportFixtureMatrix` (the full matrix: counts, roles,
  profiles, credentials, package appIds/versions, grains, exact grant
  permission sets, keyring visibility, redeemable invite, published site and
  API token), `TestImportTwiceRefused`, `TestImportReportsUnknownCredentialService`,
  `TestImportDoesNotStartContainers`, `TestImportFixtureIsDeterministic`;
  `TestImportPackagesWithoutAppIdNeverUpdate` was extended to assert the two
  missing-appId warnings. RED proven by five compiling mutations: disabling
  the empty-target check, removing the unknown-service warning, altering the
  fixture note, truncating `allAccess` permission resolution, and creating
  the grains directory during import — each failed its named test. Fixture
  regeneration was also run through `make-fixture.sh` and compared by sha256.
- **Deviations.** (1) R2 requires "at least two users" and a shared grain
  with two grantees; an owner plus two non-owner grantees needs three
  accounts, so the fixture and matrix have 3 accounts (1 admin, 2 users) even
  though the Definition of done's summary bullet says "2 accounts". (2)
  "Grains openable (with the M0-05 fake container)" is asserted at the data
  layer in the legacy package (grain row, keyring view, ready package,
  `GrainAppInfo` join); starting a container stays covered by
  `internal/server/main`'s fake-container tests. (3) The Design sketch's
  `Options` parameter was not added in this step: `Import(sqlitePath,
  snapshotDir string) (Summary, error)`; `M7-05b` has since added the
  `Options` parameter (`Options{DryRun}`) and the verification pass. (4) R4's
  "importing twice into a fresh DB works" is read as two separate fresh
  databases (equal summaries); a repeat into the same database is refused,
  the safer choice R4 offered. (5) `TestImportDoesNotStartContainers` puts a
  decoy `tempest-sandbox-launcher` on `PATH` and asserts it never ran and no
  grains directory was created, since the importer has no container seam to
  observe.
- **Verification.** `./scripts/run-tests.sh ./internal/server/database/legacy/`
  (full suite), `make build`, `go vet` on the touched packages and
  `gofmt -l` pass; fixture regeneration is byte-identical. No database schema
  change, so no new migration and no `M7-05a` parity-table row; existing
  import mappings are unchanged. Next free migration version is **20**;
  `M7-05b` followed and closed the plan.
