# M7-05 - Legacy import parity gate (v1.0.0 blocker)

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.5 (added: decision 2, import parity is a hard v1.0.0 gate)
Depends on: M5-03, M1-02, M1-06, M1-07, M2-04, M3-01, M3-02, M3-08
Blocks: v1.0.0 release
Size: 2-3 weeks

## Context

`internal/server/database/legacy/import.go` imports users, credentials
(dev/email only), packages and grains from a Sandstorm MongoDB snapshot. It
ignores:

- sharing and permissions (`importGrains` reads only `_id`, `packageId`,
  `title`, `userId` - lines 300-311)
- identities/credentials beyond dev+email (`// TODO: handle github, google,
  etc.`, line 178)
- invite keys (`signupKeys`)
- app ids on packages (the `packages` document has `appId`; the importer reads
  only `_id` and the manifest, lines 267-287)
- organizations, if present

Because end users migrate once, at feature parity, **the importer is a product
surface**: anything Tempest supports that the importer silently drops is data
loss on the only migration a user will ever do.

## Goal

A Sandstorm snapshot imports into Tempest with every user-visible feature
preserved, and a fixture-based test proves it. The parity table below is the
release checklist.

## Requirements

### Parity table (fill in and keep current)

| Sandstorm data | Tempest target | Status | Step |
|---|---|---|---|
| accounts, roles, profiles | `accounts` | done | baseline |
| dev/email credentials | `credentials` | done | baseline |
| OAuth credentials (google/github) | `credentials` | **todo** | M3-05 |
| packages (manifest, ready) | `packages` | done | baseline |
| package `appId` | `packages.appId` | **todo** | M1-06 |
| package `appVersion` | `packages.appVersion` | **todo** | M1-06 |
| package owner | `packages.ownerAccountId` = NULL | **todo** | M1-07 |
| grains (id, package, title, owner) | `grains` | done | baseline |
| grain trash state | not imported (dropped by export) | accepted | M1-02 |
| grain sharing (users/roles) | `grants` | **todo** | M2-04 |
| grain sharing tokens | `sturdyRefs` (hash-only, token unrecoverable) | accepted gap | M2-04 |
| saved capabilities | not importable | accepted gap | M4-03 |
| invite keys (`signupKeys`) | `invites` | **todo** | M3-02 |
| sessions | not imported (re-login) | accepted | M3-01 |
| activity history | not imported | accepted | M4-06 |
| organizations | `orgs` (if present) | optional | M3-08 |
| settings | not imported | accepted | M3-07 |

R1. Implement every "todo" row in its step, in the same commit as the schema
   change, with an import test (the rule in `00-index.md`).
R2. Build a fixture: a small, anonymised Sandstorm snapshot under
   `internal/server/database/legacy/testdata/` containing at least two users
   (one admin, one user), two packages, three grains, one shared grain with two
   grantees and different permissions, and one unused invite key. Committing a
   real snapshot is a privacy risk - generate it with a script
   (`testdata/make-fixture.sh`) that produces deterministic BSON, and commit the
   script plus the generated files.
R3. `import_test.go` asserts the full matrix: counts, roles, credentials,
   appIds, grants with exact permission sets, invites redeemable, grains
   openable (with the fake container).
R4. Idempotence: importing twice into a fresh DB works; importing into a
   non-empty DB is refused with a clear error (or merges deterministically -
   choose and document; refusal is safer).
R5. Verification pass at the end of import: compare counts against the snapshot
   and print a summary (users, credentials by type, packages, grains, grants,
   invites). Any skipped item prints a warning naming it.
R6. `tempest import --snapshot-dir ... --dry-run` prints the summary without
   writing.
R7. The import tool must run migrations (`M5-03`) and then import, so the
   resulting DB is at the current version.
R8. Release gate: `doc/migrate-from-sandstorm.md` (`M5-08`) must match the
   parity table exactly. A row marked "accepted gap" must have a user-facing
   consequence sentence.

## Design

```go
func Import(sqlitePath, snapshotDir string, opts Options) (Summary, error) {
    // 1. InitDB + Migrate
    // 2. importUsers (accounts, then credentials by type)
    // 3. importPackages (with appId from the mongo doc)
    // 4. importGrains (with grants from the users array)
    // 5. importInvites
    // 6. verify + Summary
}
```

Credential type mapping: Sandstorm's `services` keys are `dev`, `email`,
`google`, `github`, `ldap`, `saml`, `password`(?). Map each to a
`credentials.type` string; unknown services are reported, not silently dropped.

## Steps

1. Fixture generator + fixtures.
2. Extend `import.go` for each todo row.
3. `import_test.go` matrix assertions.
4. Dry-run + summary.
5. Update the parity table and `doc/migrate-from-sandstorm.md`.

## Definition of done

- `./scripts/run-tests.sh ./internal/server/database/legacy/` passes.
- Importing the fixture yields: 2 accounts with correct roles, 2 packages with
  distinct appIds and versions, 3 grains, 2 grants with exact permission sets,
  1 redeemable invite, 0 warnings for supported data.
- A second import into the same DB is refused.
- `doc/migrate-from-sandstorm.md` matches the table row for row.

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
- Import must not start containers. If a test needs an openable grain, use the
  `M0-05` factory fake.
- Never log credentials or invite tokens; the summary counts only.
