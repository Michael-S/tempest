# Migrate from Sandstorm

Tempest can import users, credentials, packages, grains, named grants, invites,
API tokens, published sites and an optional organization from a Sandstorm
installation's MongoDB database. The import is one-way; keep the Sandstorm
instance and its data as a fallback until you have verified the migrated
instance.

## Prerequisites

- The source Sandstorm must already be running **MongoDB 7**, which current
  Sandstorm requires. If it is still on MongoDB 2.6, run `sandstorm migrate-mongo`
  on the Sandstorm host first. The import tool cannot read a pre-migration
  MongoDB 2.6 data directory directly; a connection or data-format error during
  export is usually a version mismatch.
- The package images (`apps/<package-id>/sandstorm-manifest` files) and grain
  data directories must be available under Tempest's data directory if you want
  imported grains to open: Tempest's importer reads package manifests from
  `<localstatedir>/sandstorm/apps/<pkgID>/sandstorm-manifest`. Sharing an
  existing Sandstorm `--localstatedir` at configure time is the usual setup.
- The export helper is built with `make`; `_build/sandstorm-import-tool` is not
  installed by `make install`. The import itself is the installed
  `tempest import` command.
- By default the export tool expects MongoDB on `127.0.0.1:6081` with the
  Sandstorm password file at `/opt/sandstorm/var/mongo/passwd`. Override with
  `--mongo-host`, `--mongo-port`, and `--passwd-file`.

## Export and import

On the Sandstorm host, export MongoDB to a directory of length-prefixed BSON
files (one per collection):

```sh
mkdir -p ../sandstormexport
./_build/sandstorm-import-tool --snapshot-dir ../sandstormexport export
```

If MongoDB is elsewhere (for example IPv6 loopback), add flags:

```sh
./_build/sandstorm-import-tool --mongo-host ::1 --mongo-port 6081 --passwd-file /opt/sandstorm/var/mongo/passwd --snapshot-dir ../sandstormexport export
```

Preview the import first. `--dry-run` reads the snapshot, runs the whole import
and its verification pass against an in-memory database, and prints the
summary; it never opens, creates or writes the target database:

```sh
sudo -u sandstorm tempest import --snapshot-dir ../sandstormexport --dry-run
```

The summary reports counts only, never credentials, invite tokens or API token
secrets, for example:

```text
users: 3 (1 admin, 2 users)
credentials: 5 (dev 1, email 2, github 1, google 1)
packages: 2
grains: 3 (grants: 2)
invites: 1
apiTokens: 1
orgs: 0
publishedSites: 1
warnings: 0
dry-run: no changes written
```

Each skipped item is listed under `warnings:` and names what was skipped (for
example an unsupported credential service or a share that could not be
resolved).

Then import the snapshot into Tempest's SQLite database. Stop the Tempest
service during the import, then start it:

```sh
sudo tempest stop
sudo -u sandstorm tempest import --snapshot-dir ../sandstormexport
sudo tempest start
```

`--sqlite-path PATH` overrides the target database (default: the configured
`<localstatedir>/sandstorm/sandstorm.sqlite3`). The importer runs the schema
migrations first, so the target is created or upgraded to the current version
before any rows are written. It never starts containers. Do not import into a
database that already holds live Tempest data: a non-empty target is refused
and left untouched. After the import, the verification pass compares the rows
inserted in every table against counts computed from the snapshot; a mismatch
fails the import, rolls the whole import transaction back, and leaves no
imported rows.

Exit codes are 0 on success and non-zero with a one-line reason on refusal or
failure: a non-empty database, an unreadable snapshot, a migration failure, or
a verification mismatch. Usage errors exit 2. A dry run never writes.

## What maps and what does not

The table below matches the legacy import parity table in
`doc/plan-steps/M7-05a-import-fixtures-and-mappings.md` row for row. A row that
is not fully imported states its consequence for users. Imported grains of
apps that Sandstorm repackaged under a replacement app ID keep their historical
ID but become updatable once a visible package signed with the replacement key
is installed, because Tempest applies Sandstorm's app-ID replacement table at
read time.

| Sandstorm data | Tempest result | Consequence |
|---|---|---|
| accounts, roles, profiles | `accounts` with the same ids (migrated accounts re-link to existing credentials) | — |
| profile name/handle | `accounts.profile` copied from `profile.name` and `profile.handle` | — |
| profile pronouns | `accounts.profile.pronouns` mapped from Sandstorm's `profile.pronoun`; unknown values fall back to neutral | — |
| profile pictures | not imported: Sandstorm stores an id into `StaticAssets` (plus GridFS), which the importer does not read | Users keep no avatar and must upload a new picture on `/account/profile` after migrating. |
| disabled/suspended accounts | `accounts.disabledAt` stays NULL, so every imported account starts enabled | A Sandstorm account that was suspended or disabled arrives enabled; disable it again on `/admin` if needed. |
| dev/email credentials | `credentials` rows of type dev and email | — |
| OAuth credentials (google/github) | `credentials` rows of type google and github, keeping the same scoped ids so the next login lands on the same account | — |
| LDAP credentials | `credentials` rows of type ldap keyed by the user's directory DN (no password is imported); the next LDAP bind lands on the same account | — |
| SAML credentials | `credentials` rows of type saml keyed by Sandstorm's bare `services.saml.id` (the assertion NameID); the next SAML login's issuer-scoped credential falls back to that bare id and lands on the same account | — |
| LDAP group-to-role mappings (`groupRoleMap`) | not imported: Sandstorm has no group-role mapping table, so configure mappings on `/admin/ldap` and roles refresh from the directory at each user's next login | Users keep their imported roles until their next LDAP login, which recomputes the role from the directory and the new mappings. |
| packages (manifest, ready) | `packages` rows marked ready, visible to every account (no owner) | — |
| package `appId` | `packages.appId` copied verbatim from Sandstorm's base32 text | — |
| package `appVersion` | `packages.appVersion` read from the unpacked manifest | — |
| package `minUpgradableAppVersion` | `packages.minUpgradableAppVersion` read from the unpacked manifest | — |
| package install time | `packages.installTime` from `createdAt`/`updatedAt`; NULL when the snapshot has no timestamp | — |
| package owner | `packages.ownerAccountId` is NULL, so imported apps are global and visible to every account | — |
| app updates for imported grains | `UpdatableGrains` skips grains whose package `appId` is empty, so two unknown packages never match each other | — |
| Sandstorm app-ID replacement pairs (read-time aliases) | replacement pairs from Sandstorm's table are applied at read time; imported package and grain `appId` values are not rewritten, and a grain of an old app ID is offered a visible replacement package as an update | — |
| grains (id, package, title, owner) | `grains` rows with their id, package, title and owner | — |
| grain trash state | not imported: the export drops trashed grains; imported grains are live | Trashed grains from Sandstorm cannot be restored through the migration; only live grains arrive. |
| grain sharing (`apiTokens` named shares; legacy `grains.users` array when present) | `grants` rows: grantee from `owner.user.accountId`, grantor from `accountId`, permissions resolved from `roleAssignment` against the grain's cached view info | Shares whose permissions cannot be resolved (for example "all access" on a grain that was never opened) are skipped with a warning and must be re-created. |
| grain sharing tokens | not importable: Sandstorm stores only a hash of a share-link token | Existing share links stop working; re-create them in Tempest (named grants are imported). |
| API tokens (Sandstorm `apiTokens` documents owned by `webkey` with `forSharing` false) | `apiTokens` rows: the raw sha256 decoded from the base64 `_id`, the creator from `accountId`, `petname` as the label, permissions from `roleAssignment`, delivery `bearer`, and the original `created`/`expires`. Revoked, suspended, trashed, expired, saved-capability, unknown-creator and malformed documents are skipped with a warning | Sandstorm share links (`forSharing` true) are not imported; re-create them as links or named grants in Tempest. |
| share token creation time | not imported: new rows get a timestamp, imported and legacy rows stay NULL ("unknown") | Imported share-link and grant rows show an unknown creation time. |
| saved capabilities | not importable: Sandstorm stores saved capabilities as sturdy refs; the grain settings listing and revoke UI (M8-02) are runtime state, not imported | Apps that saved capabilities to grains cannot restore them after migrating; the app must save a new reference. |
| invite keys (`signupKeys`) | `invites` rows keyed by sha256 of the `signupKeys` `_id`; role defaults to `user`, `createdBy` is the first imported admin, used keys get `usedAt` with no redeemer, and there is no expiry | — |
| sessions | not imported: every pre-migration cookie has no `sessions` row and is rejected | Every user must log in again after migrating; active Sandstorm sessions do not carry over. |
| admin audit trail (`auditLog`) | not imported: `auditLog` records Tempest admin actions only | The admin audit log starts empty; earlier Sandstorm admin actions are not preserved. |
| activity history | not imported: the feed restarts empty | Users lose their old activity history and notifications; new activity is recorded from the migration onward. |
| scheduled jobs | not imported: a Sandstorm export carries no scheduled jobs, so `scheduledJobs` starts empty | Apps with scheduled tasks must re-register them after migration; old schedules do not run. |
| email-notification preference (`accounts.emailNotifications`) and ongoing notifications (`ongoingNotifications`) | not imported: `accounts.emailNotifications` keeps its default (on) and `ongoingNotifications` is never imported (the table is cleared at every server start) | Migrated accounts start with email digests on and can opt out on `/account/profile`; ongoing notifications must be re-registered by the app. |
| organizations | `orgs` from the optional `organization` document (name, lower-case unique domain, outside-collaboration policy, ToS/privacy links); membership is recomputed from verified email domains, org admins are not imported (Sandstorm has no org-admin rows, so imported orgs stay server-admin-only), and branding (logo/splash) is not imported | Organization membership reappears at startup or on next login; org admins must be designated on `/admin/orgs` after migrating; uploaded logos and splash images must be added again on `/admin/orgs`. |
| settings | not imported: configure `/opt/tempest/tempest.conf` or `/admin/settings` | All Tempest settings start at their defaults; re-apply SMTP, OAuth and TLS configuration after migrating. |
| grain public ids and published sites | `publishedSites` rows from `grains.publicId` (same 22-character id, owner as account, path empty, published, scripts allowed) | — |
| per-grain cgroup overrides (`grains.memoryMax`, `grains.cpuMax`) | not imported: `grains.memoryMax` and `grains.cpuMax` stay NULL and use the server-wide `MEMORY_MAX`/`CPU_MAX` defaults | Imported grains run under the server-wide memory and CPU limits until an admin sets a per-grain override on `/admin/grains`. |
| per-grain disk quota (`grains.diskQuota`, `diskUsed`, `diskOverQuota`, `projectId`) | not imported: `grains.diskQuota` stays NULL (the server-wide `DISK_QUOTA_BYTES` default applies), `diskUsed`/`diskOverQuota` start at 0, and `projectId` stays NULL until the disk-quota pass assigns one | Imported grains use the server-wide disk quota; per-grain overrides can be set on `/admin/grains`. |
| inbound mailboxes (`mailboxes`) | no source mapping: Sandstorm has no durable mailbox table in the snapshot, so imported grains start with no address and the table starts empty. | Imported grains start with no inbound address; create or rotate one from the grain settings after migrating. |
| inbound mail messages (`mailMessages`) | no source mapping: Sandstorm has no durable mailbox/message table in the snapshot, so imported grains start with no messages and the table starts empty (the table is present in a migrated target). | Imported grains start with no inbound messages; old mail is not carried over. |
| grain data directories and Sandstorm-format backup zips | grain data directories from an imported Sandstorm install are already on disk, and a Sandstorm grain backup zip (`data/` plus stream-framed metadata) can be restored with `POST /grain/restore` without a database import; sharing is not restored | Sharing is not restored from a backup zip; the restoring caller becomes the sole owner. |
| grain transfers (`incomingTransfers`/`outgoingTransfers`) | no source mapping: Sandstorm snapshots carry no exportable transfer records and raw transfer tokens are never imported, so the `transfers`/`transferGrains` tables start empty (created by migration 22) | Any in-flight transfer tokens from the old Sandstorm server must be re-created in Tempest after migrating. |
| per-grain standby overrides (`grains.standbyTimeout`, `standbyDisabled`) | not imported: `standbyTimeout` and `standbyDisabled` stay NULL and use the server-wide `GRAIN_STANDBY_TIMEOUT`/`GRAIN_STANDBY_ENABLED` defaults | Imported grains use the server-wide standby settings until a per-grain override is set. |
| cross-grain powerbox attachments and permission caps (`sturdyRefs.attenuatedPermissions`) | no source mapping: Sandstorm has no cross-grain target attachment or stored permission cap, so the importer creates no target rows and `attenuatedPermissions` stays NULL for every imported row | Attachments created on the old Sandstorm server do not carry over; re-accept those offers in Tempest. |
| per-view keyring rows (`keyringEntries`) | no source mapping: Sandstorm stores shares as grants and saved capabilities as opaque sturdy refs, not per-view keyring rows, so import creates only each grain owner's root view entry (`isRoot=1`, title falling back to the grain title; `viewTitle`/`createdAt`/`updatedAt` filled by migration 25) and no non-root views | Only each imported grain's owner root view exists after migration; saved non-root views from Sandstorm cannot be listed and must be re-opened in the app. |

After import, check the admin users list and a few grains, re-create share
links, configure SMTP/OAuth/TLS in Tempest, and ask users to log in once.