# Upgrade

Tempest ships a signed release manifest and an in-place updater that keeps
versioned binaries, takes a database backup, swaps the active version, checks
`/health`, and rolls back on failure. A source install can also be upgraded by
building and running `make install` again.

## Release manifest and channels

Channels are `stable` (default) and `beta`. A release manifest is JSON signed
with Ed25519 over its exact bytes. The signature is either a detached sibling
`<manifest-url>.sig` (preferred) or an appended inline `"signature"` member at
the end of the JSON object. A bad signature, missing signature, channel
mismatch, or malformed manifest is refused; there is no warning-only path.

Manifest fields: `version`, `channel`, `minFromVersion` (optional), `url` of
the `.tar.zst` release archive, `sha256`, `notesUrl`, `publishedAt`, and
`files` (a required map of archive-relative path → hex sha256 for every file
the updater will extract).

Configuration:

- `--channel stable|beta` or `TEMPEST_UPDATE_CHANNEL`; when neither is set the
  `UPDATE_CHANNEL` setting (env file or database) is used, then the build-time
  default channel, then `stable`. Any other channel is an error.
- `--manifest-url URL`, `TEMPEST_MANIFEST_URL`, or the `UPDATE_MANIFEST_URL`
  setting (env file or database); a `{channel}` placeholder is replaced with
  the requested channel. **No default manifest URL is baked into the build**;
  with none configured, update commands exit 2 as a usage error.
- Release public key: `TEMPEST_RELEASE_KEY` (hex or base64 32-byte Ed25519
  public key) overrides a key pinned at build time with
  `TEMPEST_BUILD_RELEASE_KEY`. A release build may also pin
  `TEMPEST_BUILD_MANIFEST_URL` (the pinned key is only stamped when this URL is
  also set), `TEMPEST_BUILD_DEFAULT_CHANNEL` and `TEMPEST_BUILD_TRUSTED_KEYS`.
  If no key is configured, verification fails (exit 1) rather than trusting an
  unsigned manifest.
- Trusted-key allowlist: `TEMPEST_TRUSTED_KEYS` (comma-separated fingerprints,
  each the 64-hex SHA-256 of the raw 32-byte public key, optional `sha256:`
  prefix) plus the build-time `TEMPEST_BUILD_TRUSTED_KEYS` pin. When the
  allowlist is non-empty, the resolved key must match one of its fingerprints
  or verification fails closed. The manifest, archive and URL never supply a
  key.
- `tempest-release-key keygen` prints a public/private pair; `tempest-release-key
  sign --key KEY MANIFEST` prints a hex signature. It is a build-tree release
  tool (`_build/tempest-release-key`), not installed by `make install`.

Both `check-update` and `update` print the resolved channel, manifest URL and
key fingerprint in their plain-text output so an operator can audit what was
trusted.

## Checking for updates

`tempest check-update` is read-only, makes no writes, never restarts anything,
and is safe from cron:

```sh
tempest check-update --channel stable
tempest version --json
```

It prints whether the running version is up to date, the new version, and
notices (`requires intermediate <minFromVersion>`,
`major update needs --allow-major`), and prints the release notes URL when an
update exists. Exit codes: 0 when fetch and verification succeed (up to date or
not), 1 on fetch/verify/key/channel-mismatch failures, 2 on usage errors. A
running version that is not semver (for example a `dev` build) is reported as
not comparable and exits 0 for check-only.

`check-update` accepts `--channel`, `--manifest-url`, `--sandstorm-dir` and
`--env-file` (the last two only locate the stored env `OFFLINE_MODE`
setting). Offline mode refuses the check before any network request; see
[Offline](offline.md).

## Applying an update

```sh
sudo tempest update
```

or non-interactively (required when stdin is not a terminal; `/dev/null` is
detected as non-TTY):

```sh
sudo tempest update --yes
```

Options: `--check-only` (same as `check-update`), `--yes`, `--allow-major`,
`--channel stable|beta`, `--manifest-url URL`. Operator/test overrides:
`--prefix`, `--sandstorm-dir`, `--env-file`, `--health-url`.

The update sequence:

1. Fetch and verify the signed manifest, check the channel, and enforce:
   the running version must be semver; `minFromVersion` (refuses with the
   required intermediate version); a major-version jump requires `--allow-major`;
   every required binary must be listed in `files`.
2. Download the `.tar.zst` to `<prefix>/staging/<version>/` and verify the
   archive's `sha256`. Extract only the regular files listed in `files` (extra
   entries, symlinks, hardlinks, devices, path escapes, and unexpected files
   are refused), then verify each file's `sha256`.
3. Move the verified release into `<prefix>/tempest-<version>/` beside the
   running release.
4. Write a database-and-packages-only backup to
   `<sandstormDir>/backups/pre-update-<oldVersion>-<UTC>.tar.zst`. A failed
   backup aborts the update and removes the new release directory.
5. Stop the `tempest` systemd unit, atomically swap the `<prefix>/latest`
   symlink to `tempest-<version>`, and start the unit.
6. Poll `GET /health` for up to 60 seconds. If start or the health check fails,
   remove the new release directory, switch `latest` back, and start the old
   version again. The command exits non-zero.
7. On success, rename the old release directory to `tempest-<version>.old` and
   prune `.old` directories keeping the two most recent. The old version is
   never moved or deleted before the health check passes.

The updater requires systemd: if `/run/systemd/system` is absent or `systemctl`
is missing it refuses rather than killing a process tree it does not manage.

The installed layout is:

```
<prefix>/bin/tempest -> ../latest/tempest
<prefix>/latest -> tempest-<version>
<prefix>/tempest-<version>/{tempest,tempest-sandbox-launcher,tempest-grain-agent}
<prefix>/tempest-<older-version>.old/
```

State lives separately under `<prefix>/var` (`<localstatedir>`) and scratch
under `<prefix>/tmp` (`<tempdir>`), so swapping releases never touches grain or
account data. The `tempest-sandbox-launcher` and `tempest-grain-agent` resolve
each other from the same release directory, so an update swaps all three
together.

## Database migrations

Database migrations are versioned, ordered, and append-only. The server applies
pending migrations at startup (`InitDB` uses `Migrate`). Before the first
pending migration on a file-backed database, `Migrate` copies the database to
`<path>.pre-v<N>.bak` with `VACUUM INTO`. A database whose recorded version is
newer than the binary is refused (`ErrDatabaseNewer`) rather than modified:
downgrading binaries across a migration is not supported; restore the database
backup from the upgrade instead.

Inspect or apply migrations explicitly:

```sh
tempest migrate --dry-run
sudo tempest migrate
tempest migrate --dry-run --db /path/to/sandstorm.sqlite3
```

`--dry-run` lists pending versions and exits 1 while any are pending; it makes
no changes. Without it, every pending migration is applied and the final schema
version is printed. Foreign-key enforcement is enabled on every Tempest database
connection.

If `minFromVersion` refuses your running version, upgrade to the named
intermediate release first; migrations and manifest rules are forward-only.

## Release bundles

`make bundle` builds a self-contained release bundle in `_build/`:

- `tempest-<version>-bundle.tar.zst` holding the binaries (`tempest`,
  `tempest-sandbox-launcher`, `tempest-grain-agent`, `spk`,
  `tempest-make-user`, `tempest-make-invite`, `tempest-dev-login`), the
  `tempest.service` unit template, the `tempest.conf.example` env example
  template, the operator `doc/` tree and `license.txt`;
- `tempest-<version>-bundle.json`, a signed `update.Manifest`-shaped manifest
  with the archive SHA-256 and every archive-relative file hash;
- `tempest-<version>-bundle.json.sig` when a release signing key is available
  (`TEMPEST_BUILD_RELEASE_KEY` or `TEMPEST_RELEASE_KEY`). `make bundle
  ARGS=--sign` fails unless one of those keys is set; an unsigned bundle is
  refused by `tempest install`.

The manifest is the tarball's sibling, not inside it (it cannot hash itself).
`tempest install --bundle PATH` verifies the manifest signature, the archive
`sha256` and each file's `sha256` before extracting, and rejects path
traversal, symlinks, hardlinks and unlisted entries. See
[Install](install.md#install-from-a-release-bundle).

On an existing installation, `tempest install --bundle PATH --upgrade` runs the
same swap sequence as `tempest update`: it takes the pre-update database
backup, stops the `tempest` systemd unit, swaps the `latest` symlink, starts
the unit, polls `/health` for up to 60 seconds and rolls back to the old
release directory on start or health failure. An existing installation without
`--upgrade` is a usage error. The in-place upgrade step requires systemd
(it stops and starts the unit); on a sysvinit or OpenRC host, install a release
bundle with `tempest install --bundle` into a fresh prefix or unpack the new
release and restart with `tempest restart` — see
[Alternative init systems](install.md#alternative-init-systems-sysvinit-and-openrc).
`tempest start`, `tempest stop`, `tempest restart` and `tempest status`
themselves work with sysvinit and OpenRC, and
`tempest install-service --type sysvinit|openrc` writes the service script.

## Source upgrade

Building and installing from source also uses the release-directory layout:

```sh
git pull
./configure
make
sudo env PATH="$PATH" HOME="$HOME" make install
sudo tempest restart
```

`PATH` and `HOME` are passed through `sudo` because `make install` invokes Go
and needs your module cache; see [Install](install.md#build-and-install).

`make install` creates the new `<prefix>/tempest-<version>` directory and swaps
`latest`, leaving existing `.old` directories for rollback. It preserves an
existing systemd unit unless `--force` is passed (`sudo env PATH="$PATH"
HOME="$HOME" make install ARGS=--force`); pass `--force`
when the generated unit template changed, such as the removal of
`NoNewPrivileges=yes` so the sandbox launcher's file capabilities apply. After
a `--force` rewrite of the unit, run `sudo systemctl daemon-reload` before
restarting so systemd loads the new unit. The `tempest` service must be
restarted to load the new binaries. Back up first
with `tempest backup` if you want a whole-server rollback point; `make install`
does not take a backup.
