# Backup and restore

There are two backup layers: a whole-server archive for disaster recovery and
per-grain archives for individual documents.

## Whole-server backup

Run as the server user (or root) with the service running:

```sh
sudo -u sandstorm tempest backup /var/backups/tempest-$(date +%Y%m%dT%H%M%S).tar.zst
```

Useful flags:

- `--stop-grains` (default true): ask the running server, over
  `<localstatedir>/sandstorm/control.sock`, to stop each grain before copying
  its directory and wait for it to exit. Only one grain stops at a time; the
  next request restarts it. If no server answers the control socket, the
  command warns and copies live data.
- `--stop-grains=false`: copy live grain directories without stopping them.
  This can capture half-written files and prints a warning.
- `--pause 1s`: wait between grains to give the server idle gaps.
- `--exclude-grains`: back up the database and packages only (fast
  configuration backup).
- `--prune-orphans`: skip `apps/<package-id>` directories with no database row.
- `--sandstorm-dir DIR`, `--env-file PATH`, `--control-socket PATH`: overrides
  for non-default layouts.

The archive is written atomically (temporary file beside the destination, then
renamed) and has mode 0600. It contains the session-signing key and all grain
data, so treat it as a secret.

### Archive layout

`.tar.zst` archive entries:

```
tempest-backup.json         manifest: formatVersion, tempestVersion, created, hostname
sandstorm.sqlite3           consistent SQLite snapshot (VACUUM INTO, not a live copy)
session-key                 seals cookies; required for users to stay logged in
env                         copy of the env file if it was readable (e.g. /opt/tempest/tempest.conf)
apps/<pkgID>/...            installed package images
grains/<grainID>/sandbox/... grain data (the sandbox /var tree)
acme/...                    ACME account key/registration/attempts, when present
certs/...                   stored TLS certificates, when present (including the
                            local CA pair for self-signed certificates)
```

Not included:

- `mnt/` (the sandbox bind-mount point; restore recreates it),
- sockets (including `control.sock`) and other special files,
- `backup.lock`,
- package-unpack scratch under `<tempdir>`,
- runtime container state (containers are restarted lazily).

The archive is only a Tempest backup: it is not a Sandstorm backup and does not
contain MongoDB data.

### Restore

Stop the service first: restore refuses to run while the systemd unit is active,
even with `--force`.

```sh
sudo tempest stop
sudo tempest restore /var/backups/tempest-20261214T120000Z.tar.zst --force
sudo tempest start
```

Restore behaviour:

- Refuses if the target database already exists unless `--force` is passed.
- Extracts to a staging directory beside the data directory, validates the
  manifest (format version), checks that the database exists and passes
  `PRAGMA integrity_check`, and rejects entries that escape the staging tree.
  A corrupt or foreign archive leaves the live data untouched.
- Moves the existing `<localstatedir>/sandstorm` aside to
  `sandstorm.restore-<timestamp>` (never deletes it), then moves the restored
  tree into place, recreates `mnt/`, and fixes ownership to the replaced
  directory's owner (or `--owner user:group`).
- Runs pending database migrations on the restored database, so a backup from an
  older release is upgraded.
- **Env-file rule:** the archive's `env` is written back to `--env-file`
  (default `/opt/tempest/tempest.conf`) only when that target file already exists.
  Otherwise it remains at `<sandstormDir>/env`; the summary prints the path and
  the operator decides whether to install it.
- `--sandstorm-dir DIR`, `--env-file PATH`, `--owner user:group` override
  defaults for non-standard layouts.

The old `sandstorm.restore-<timestamp>` tree is left for you to remove after
confirming the restore.

## Grain backup and restore

An owner or admin can download one grain without stopping the server:

- `POST /grain/{id}/backup` streams `application/zip`. The caller proves the
  session's CSRF token in either of two ways: the `X-Tempest-CSRF` header
  (for scripts, fetched from `/shell/api/bootstrap`) or, for a browser
  navigation, a `csrf` field in an
  `application/x-www-form-urlencoded` request body. The shell's **Download
  backup** button in the grain menu posts a hidden form with the `csrf` field
  into a hidden iframe, so the browser streams the zip straight to disk
  instead of buffering it in memory; an oversized form body is rejected. A
  `GET` is rejected with 405: the
  endpoint stops the grain, so it is not a safe method. The container is
  stopped and waited for
  before the walk and left stopped (the next request restarts it). Unknown
  grains return 404, non-owners 403, trashed grains 410, a missing, wrong or
  oversize CSRF token 403. Scripts that downloaded backups with `GET
  /grain/{id}/backup` must switch to `POST` and send `X-Tempest-CSRF` (fetch
  it from `GET /shell/api/bootstrap`).
- By default the zip uses Tempest's own format: `metadata` (a canonical,
  unframed capnp `grain.GrainInfo` with appId, appVersion, title, owner
  identity, and the grain's keyring accounts/login credentials) and `var/...`
  with the sandbox contents. Symlinks are stored as links; sockets/FIFOs/
  devices are skipped; group/other write bits are cleared.
- Add `?format=sandstorm` to the URL (or a `format=sandstorm` form field) to
  download the **Sandstorm-compatible** layout instead: the same metadata as a
  stream-framed capnp message (`metadata`) and the sandbox under `data/...`,
  with deflate compression and a `data/` root entry. That layout is what
  Sandstorm's own grain backup tool produces and restores. `format=tempest` is
  the explicit default; any other value is rejected with 400. The shell's
  download form currently sends `format=tempest` (there is no format picker
  yet).
- Compatibility for writing: Sandstorm restores `data/` + framed metadata from
  this layout, and ignores/keeps only the metadata fields it understands
  (sharing is not in either format's metadata; a restore never recreates
  grants). Tempest still writes the keyring accounts in its metadata for its
  own restores, but neither format restores sharing.

Restore a grain through the shell or by posting the zip as a raw body to
`POST /grain/restore`:

```sh
curl -X POST --cookie "$COOKIE" -H 'Content-Type: application/zip' \
  --data-binary @grain-backup.zip https://tempest.example.com/grain/restore
```

Restore auto-detects the format: an archive with a `data/` tree and
stream-framed capnp metadata is read as Sandstorm format, while `var/` with
unframed metadata is Tempest's legacy format. Archives with both trees or
neither tree, or whose metadata framing does not match the tree, are rejected
with 400. Every entry is validated (absolute paths, `..` components and
symlinks escaping the sandbox are rejected; special entries are skipped), the
same size limits apply, and metadata is validated before anything is written
or a grain is created.

The restoring caller becomes the sole owner of the new grain; sharing is not
recreated from the metadata, and the metadata's original owner identity is
recorded but does not transfer ownership. The archive must name an appId that
is installed on the server (archives with an empty appId are rejected with 400;
an appId that is not installed is rejected with 409; a backup from a newer
appVersion than the installed one is rejected with 409). The response is
`{"id": "<new grain id>"}` with status 201.

For moving selected grains between two Tempest servers over the network, see
[Grain transfers](transfers.md); that flow uses the Sandstorm-format layout as
its wire format and the same restore validation.

## Automatic pre-update grain backups

When a user updates a grain to a newer version of its app (`UpdateApp`), the
current grain is stopped and backed up first, before the `packageId` changes.
The backup is written to:

```
<localstatedir>/sandstorm/backups/<grainID>-<UTC timestamp>.zip
```

in the same (legacy Tempest) format as a grain download. If writing the backup fails, the update
is aborted and the grain stays on the old version. These per-grain backups are
not part of the whole-server archive; include the `backups/` directory in your
own file-level retention if you want to keep them.

## Database-only backups from `tempest update`

`tempest update` writes a database-and-packages-only archive before swapping
binaries, under `<sandstormDir>/backups/pre-update-<oldVersion>-<UTC>.tar.zst`
(see [Upgrade](upgrade.md)). It is a normal `tempest restore`-able archive with
no grain data and can also be used to roll the database back after a bad
update.