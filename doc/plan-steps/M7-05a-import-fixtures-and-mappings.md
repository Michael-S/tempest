# M7-05a - Import fixtures and mappings

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.5 (part a of two; part b is `M7-05b`)
Depends on: M5-03, M1-02a, M1-06, M1-07, M2-04, M3-01, M3-02, M3-04
Blocks: M7-05b
Size: 1-2 weeks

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
| packages (manifest, ready) | `packages` | done | baseline |
| package `appId` | `packages.appId` (Sandstorm base32 text, copied verbatim) | done | M1-06 |
| package `appVersion` | `packages.appVersion` (from the manifest) | done | M1-06 |
| package `minUpgradableAppVersion` | `packages.minUpgradableAppVersion` (from the manifest) | done | M1-06 |
| package install time | `packages.installTime` (from `createdAt`/`updatedAt`; NULL when absent, which is the common case) | done, gap: NULL means unknown | M1-06 |
| package owner | `packages.ownerAccountId` = NULL, so imported apps are global and visible to every account | done | M1-07 |
| app updates for imported grains | `UpdatableGrains` skips grains whose package `appId` is empty, so two unknown packages never match each other | done | M1-08 |
| grains (id, package, title, owner) | `grains` | done | baseline |
| grain trash state | not imported (dropped by export) | accepted | M1-02a |
| grain sharing (`apiTokens` named shares; legacy `grains.users` array when present) | `grants` (grantee = `owner.user.accountId`, grantor = `accountId` or owner, permissions from `roleAssignment` resolved against `cachedViewInfo`) | done; shares whose permissions cannot be resolved are skipped | M2-04 |
| grain sharing tokens | `sturdyRefs` (hash-only, token unrecoverable) | accepted gap | M2-04 |
| API tokens (Sandstorm `apiTokens` documents owned by `webkey` with `forSharing` false) | `apiTokens` (raw sha256 decoded from the base64 `_id`; `accountId` = creator; `petname` → `label` or `"Imported Sandstorm API token"`; permissions from `roleAssignment` resolved against `cachedViewInfo`; `delivery='bearer'` because Sandstorm's `host#token` fragment URL is not a Tempest route; `created`/`expires` copied. Revoked, suspended, trashed, expired, `objectId`, unknown-creator, malformed-`_id` documents and webkey share links (`forSharing` true) are skipped. Covered by `TestImportAPIWebkeyTokens`.) | done; share links remain the accepted gap | M6-03a |
| share token creation time | `sturdyRefs.createdAt` | not imported; new rows get a timestamp, imported/legacy rows stay NULL ("unknown") | M0-04 |
| saved capabilities | not importable | accepted gap | M4-03a |
| invite keys (`signupKeys`) | `invites` (sha256 of `_id`; role defaults to `user` — a Sandstorm key made an account a user; `createdBy` = first imported admin or NULL; `used` keys get `usedAt` with no redeemer; no expiry; unused key URLs still redeem) | done | M3-02 |
| sessions | not imported (re-login); `csrfToken` is minted at each Tempest login | accepted; every pre-migration cookie has no `sessions` row and is rejected, so users log in once after migrating | M3-01 |
| admin audit trail (`auditLog`) | no source: the table records Tempest admin actions only | not imported | M3-07b |
| activity history | not imported; the feed restarts empty (rows are per recipient and are created only by apps posting activity) | accepted | M4-06a |
| scheduled jobs | not imported: a Sandstorm export carries no scheduled jobs, and a callback object id is meaningful only to the app version that produced it, so a migrated grain starts with an empty schedule (`scheduledJobs`) | not imported | M4-05 |
| email-notification preference (`accounts.emailNotifications`) and ongoing notifications (`ongoingNotifications`) | no source: a Sandstorm export records no per-user email-notification preference, so every migrated account keeps the column default (`1`, meaning on) and can opt out afterwards; ongoing notifications are transient app capabilities and are never imported (the table is also cleared at every server start). `activity.actorId`/`activity.mentioned` (appended by M4-06b) have no source either, because the activity history itself is not imported. Covered by `TestImportAccountsWantEmailNotifications`. | not imported; default keeps digests on | M4-06b |
| organizations | `orgs` from the optional `organization` document (`_id` → id, `name`, `domain`/`emailDomain` → lower-case unique domain, `disallowOutsideCollaboration`/`disallowCollaboration`, `tosUrl`, `privacyUrl`; duplicate domains are skipped). `orgMembers` is **not** imported: membership is derived, and the Tempest startup backfill recreates it from imported `email` credentials (a provider-only account joins on its next login). Branding (`logo`/`splash` in Sandstorm's `StaticAssets`/GridFS) is not imported. Self-hosted snapshots have no `organization` file and import unchanged. Covered by `TestImportOrganization` / `TestImportWithoutOrganization`. | done; membership recomputed, branding accepted gap | M3-08 |
| settings | not imported | accepted | M3-07a |
| grain public ids and published sites | `publishedSites` from `grains.publicId` (a grain with a public id gets one row at the same 22-char id, `accountId` = the grain's owner, `path=''`, `published=1`, `allowScripts=1` because Sandstorm applies no CSP, `createdAt` = import time since the grain document has no public-id timestamp; grains without `publicId` get no row). The files themselves are already in the grain's sandbox under `www/`. Covered by `TestImportPublicId`. | done | M6-02 |
| per-grain cgroup overrides (`grains.memoryMax`, `grains.cpuMax`) | not imported: Sandstorm has no per-grain cgroup limit fields, so both columns stay NULL and imported grains run with the server-wide `MEMORY_MAX`/`CPU_MAX` defaults until an admin sets an override. Covered by `TestImportGrainLimitsDefault`. | not imported; NULL uses server defaults | M6-05a |
| per-grain disk quota (`grains.diskQuota`, `diskUsed`, `diskOverQuota`, `projectId`) | not imported: Sandstorm has no per-grain disk quota, so `diskQuota` stays NULL (the server-wide `DISK_QUOTA_BYTES` default applies), `diskUsed`/`diskOverQuota` start at 0 and are filled by the first 5-minute size check, and `projectId` stays NULL until the disk-quota pass assigns one on a filesystem with project quotas. Covered by `TestImportGrainDiskQuotaDefault`. | not imported; NULL uses server default | M6-05b |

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
