# Migrate from Sandstorm

Tempest can import users, credentials, packages, grains, named grants, invites,
and an optional organization from a Sandstorm installation's MongoDB database.
The import is one-way; keep the Sandstorm instance and its data as a fallback
until you have verified the migrated instance.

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
- Build the tools with `make`; `_build/sandstorm-import-tool` is not installed
  by `make install`.
- By default the tool expects MongoDB on `127.0.0.1:6081` with the Sandstorm
  password file at `/opt/sandstorm/var/mongo/passwd`. Override with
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

Then import the snapshot into Tempest's SQLite database. Stop the Tempest
service during the import, then start it:

```sh
sudo tempest stop
sudo -u sandstorm ./_build/sandstorm-import-tool --snapshot-dir ../sandstormexport import
sudo tempest start
```

`--sqlite-path PATH` overrides the target database (default: the configured
`<localstatedir>/sandstorm/sandstorm.sqlite3`). The importer runs the schema
migrations, so the target is created or upgraded as needed. Do not import into a
database that already holds live Tempest data; use a fresh database and take a
backup first if you need to retry. The importer never starts containers.

## What maps

| Sandstorm data | Tempest result | Notes |
|---|---|---|
| Accounts, roles, profiles | `accounts` | Name/handle copied; pronouns mapped (unknown values fall back to neutral). |
| Dev, email, Google, GitHub credentials | `credentials` | Google's `sub` and GitHub's numeric id are kept, so existing logins re-link. Other credential services (LDAP, SAML, ...) are skipped and reported. |
| Packages (manifest, ready) | `packages` | Imported apps are global (owner NULL) and visible to every account. `appId` copied when present; `appVersion`/`minUpgradableAppVersion` come from the manifest; install time is NULL when absent. |
| Grains (id, package, title, owner) | `grains` | |
| Named shares (`apiTokens`, and a legacy `grains.users` array when present) | `grants` | Grantee from `owner.user.accountId`, grantor from `accountId` (or owner), permissions resolved from `roleAssignment` against the grain's `cachedViewInfo`. Shares whose permissions cannot be resolved (for example "all access" on a grain that was never opened) are skipped rather than guessed. |
| Invite keys (`signupKeys`) | `invites` | Stored as sha256 of the key; role defaults to `user`; used keys get `usedAt` without a redeemer; unused keys still redeem; no expiry. |
| Optional `organization` document | `orgs` | Name, domain, outside-collaboration flag, ToS/privacy URLs. Membership is not imported; it is recomputed from email domains at startup/next login. |

## Known gaps

These are deliberately not imported or cannot be recovered:

- **Sessions:** every user must log in again after migrating. Cookies minted
  before the migration have no Tempest `sessions` row and are rejected (session
  enforcement since `M3-01`). CSRF tokens are minted at each Tempest login.
- **Sharing links (webkey tokens):** not importable. Sandstorm stores only a
  hash of a link token, so existing share URLs stop working; re-create links in
  Tempest. Named grants are imported as above.
- **Saved capabilities / sturdyRefs:** not importable.
- **Activity history:** not imported; the activity feed restarts empty.
- **Scheduled jobs:** not imported. A Sandstorm export has no scheduled jobs,
  and a saved callback object id is meaningful only to the app version that
  produced it; migrated grains start with an empty schedule.
- **Email-notification preference:** no source in Sandstorm; migrated accounts
  keep the default (email digests on) and can opt out on `/account/profile`.
  Ongoing notifications are transient capabilities and are never imported (the
  table is cleared at every server start).
- **Profile pictures:** Sandstorm stores these via StaticAssets/GridFS, which
  the importer does not read. Users can upload a new avatar.
- **Organization membership and branding:** membership is recomputed from
  verified email domains; logo/splash images are not imported.
- **Disabled/suspended accounts:** Sandstorm deletes users outright (absent
  from the export); its `suspended` object is not mapped, so imported accounts
  start enabled (`disabledAt` NULL).
- **Trash state:** not imported (dropped by the export); imported grains are
  live.
- **Audit log and settings:** no Sandstorm source; Tempest's audit log starts
  empty and settings are not imported (configure `/etc/tempest/env` or
  `/admin/settings`).
- **Packages without an `appId`:** old exports may lack `appId`; the importer
  does not fabricate one (it is a signing-key hash). Such packages never match
  future updates by app id; reinstall them from a signed `.spk` if you need
  updates.
- **Grain and server backups:** Sandstorm backups are not in Tempest's formats
  and are not imported.

After import, check the admin users list and a few grains, re-create share
links, configure SMTP/OAuth/TLS in Tempest, and ask users to log in once.
