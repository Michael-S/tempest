# M17-26 - Self-contained installer bundle, uninstall, and update channels

Milestone: M17 - Sandstorm parity completion
Plan item: M17.26
Depends on: M5-02, M5-05a, M5-05b
Blocks: M17-27
Size: 3-4 days
Status: implemented

## Context

Tempest installs from source with `make install` into versioned `/opt/tempest`
directories and a systemd unit; the updater consumes a signed manifest via
`check-update`/`update`, but there is no self-contained installer bundle,
uninstall command, or default signed release channel. Sandstorm ships an
installer bundle with install/uninstall/service management and a default
release key/channel. Line numbers are as of Tempest commit `9e1fb85`.

## Resolved design choices

Formerly in `design_choices.md`; all five questions use the recorded
recommendations (option A for each) and the handoff was applied and deleted. Do
not recreate it.

1. **CLI installer/uninstaller surface (Q1 option A).** Add `tempest install`/
   `tempest uninstall` subcommands backed by a host-testable
   `internal/server/bundle` package. `tempest install --bundle PATH [--manifest
   FILE] [--prefix DIR] [--systemd-dir DIR] [--user USER] [--group GROUP]
   [--force] [--upgrade] [--yes]`; `tempest uninstall [--purge] [--yes]
   [--prefix DIR]`. No shell installer is shipped. `make bundle` is the only
   new Make target.
2. **Bundle layout, format, and signing (Q2 option A).** `make bundle` writes
   to `_build/`:
   - `tempest-<version>-bundle.tar.zst` with root entries: `tempest`,
     `tempest-sandbox-launcher`, `tempest-grain-agent`, `spk`,
     `tempest-make-user`, `tempest-make-invite`, `tempest-dev-login`,
     `tempest.service` (unit template), `tempest.conf.example` (systemd env
     template), the `doc/...` tree, and `license.txt`. Excluded: `test-app`,
     `sandstorm-import-tool`, `tempest-release-key`.
   - a sibling signed manifest `tempest-<version>-bundle.json` in the existing
     `update.Manifest` shape (`version`, `channel`, `url`, `sha256`, `files`
     with archive-relative file hashes plus the archive hash), and a detached
     `tempest-<version>-bundle.json.sig` when a release signing key is
     available (`TEMPEST_BUILD_RELEASE_KEY`/`TEMPEST_RELEASE_KEY`). `make
     bundle` fails if signing is requested without a key, and install refuses
     an unsigned manifest; there is no warning-only path.
   The manifest is not inside the tarball (it cannot hash itself without a
   circularity); the bundle output directory is the tarball plus manifest plus
   optional signature. Install verifies the manifest signature and archive
   `sha256` before extracting, then verifies each file's `sha256`, rejecting
   path traversal, symlinks, hardlinks and unlisted entries.
3. **Update channel, manifest URL, and trusted-key config (Q3 option A).**
   - Append `UPDATE_CHANNEL` (string, default `stable`, validated
     `stable`/`beta`) and `UPDATE_MANIFEST_URL` (string, default empty,
     `{channel}` allowed) to `capnp/settings.capnp`, documented in
     `doc/configure.md`; no database schema change, so no importer mapping.
   - Resolution order: channel = explicit `--channel` >
     `TEMPEST_UPDATE_CHANNEL` > `UPDATE_CHANNEL` setting/env-file > build-time
     default channel > `stable`; manifest URL = explicit `--manifest-url` >
     `TEMPEST_MANIFEST_URL` > `UPDATE_MANIFEST_URL` setting/env-file >
     build-time pinned URL. No default URL is baked into the build, so with
     none configured the first check exits 2 and requires `--manifest-url`.
   - Build-time defaults: `TEMPEST_BUILD_DEFAULT_CHANNEL` -> `-X
     zenhack.net/go/tempest/internal/server/update.pinnedDefaultChannel` and
     `TEMPEST_BUILD_MANIFEST_URL` -> `...pinnedManifestURL`.
   - Trusted-key allowlist: `TEMPEST_TRUSTED_KEYS` (comma-separated
     fingerprints, each the 64-hex SHA-256 of the raw 32-byte Ed25519 public
     key, optional `sha256:` prefix) plus a build-time
     `TEMPEST_BUILD_TRUSTED_KEYS` pin (`-X update.pinnedTrustedKeys`). When
     the allowlist is non-empty, `ReleaseKey()` accepts a key (from
     `TEMPEST_RELEASE_KEY` or the pinned key) only if its fingerprint is
     listed; otherwise it fails closed. The manifest, archive and URL never
     supply a key. `ldflagsFor` only stamps `pinnedReleaseKey` when
     `TEMPEST_BUILD_MANIFEST_URL` is also set.
   - A manifest whose `channel` differs from the requested one remains a hard
     error, and a key outside the allowlist is rejected. `check-update` and
     `update` print the channel, manifest URL host and key fingerprint in
     their plain-text output for auditability; no `--json` flag is added.
4. **Uninstall ownership and data semantics (Q4 option A).** Install writes
   `<prefix>/bundle-install.json` listing every path it installed (release
   version dir, symlinks, unit file if it wrote it, `tempest.conf.example`,
   docs, ownership manifest). Uninstall removes only recorded paths and never
   deletes a version directory newer than the recorded one. A missing
   ownership manifest on a tree that looks like a source install
   (`latest`/`tempest-<version>`/`config.json` present) is refused with
   "this looks like a source install; use `make uninstall`" (exit 1) without
   touching anything. When `<localstatedir>/sandstorm` contains data (or
   backups/temp exist), uninstall refuses unless `--yes` (proceed, keep data,
   report the path) or `--purge` (proceed and delete
   `<localstatedir>/sandstorm` and `<tempdir>`; `--purge` implies
   confirmation). With no data, uninstall proceeds.
5. **Bundle install vs upgrade and service behavior (Q5 option A).** A fresh
   `tempest install --bundle` lays files into `<prefix>/tempest-<version>` and
   the stable symlinks, creates state directories, installs the unit (an
   existing unit is preserved unless `--force`), writes the ownership
   manifest, and prints `systemctl daemon-reload && systemctl enable --now
   tempest` without starting a service. On an existing install, `--upgrade`
   runs the M5-05b swap sequence through shared `update.Apply` helpers
   (pre-update database backup, stop unit, swap `latest`, start, 60 s
   `/health` poll, roll back to the old version directory on start/health
   failure); an existing install without `--upgrade` is a usage error telling
   the operator to pass `--upgrade`. Systemd is required for this step
   (sysvinit is M17-27). Tests inject fake service/health/backup/setcap
   dependencies and never call the host service manager.

| Question | Choice |
| --- | --- |
| Installer surface | A: `tempest install`/`uninstall` CLI, no shell installer |
| Bundle format/signing | A: `.tar.zst` + signed sibling `update.Manifest` + detached `.sig`, verify before extract |
| Channel/key config | A: `UPDATE_CHANNEL`/`UPDATE_MANIFEST_URL` settings, build-time/env pins, fingerprint allowlist |
| Uninstall semantics | A: ownership manifest, refuse source installs, `--yes` keeps data, `--purge` deletes it |
| Install/upgrade service behavior | A: fresh install lays files down; `--upgrade` runs M5-05b swap/health/rollback |

## Goal

An operator can install, upgrade, and uninstall Tempest from a self-contained
signed release bundle with a documented default update channel, while retaining
the source-install path and failing safely on signature/health errors.

## Requirements

R1. Add a release packaging target (e.g. `make bundle`) producing a tarball
   containing the built binaries (`tempest`, launcher, agent, utility helpers),
   systemd unit, default env/config template, docs, license, and a manifest
   listing files/checksums signed with the release key. Include a versioned
   `install`/`uninstall` script or `tempest install`/`uninstall` commands.
R2. Install records a manifest/ownership manifest so uninstall removes only
   files this bundle installed, refuses while data exists unless `--purge`/
   `--yes` is explicit, and preserves data/backups by default. Do not remove
   `/opt/tempest` config or data accidentally; detect a source install and
   give a clear message.
R3. Add an update-channel setting/config for the default signed manifest URL
   and channel (`stable`/`beta`), with an allowlist of trusted key fingerprints
   and no unsigned fallback. Provide a build-time-configurable default channel
   with a pinned key only when an official Tempest manifest URL exists;
   otherwise require an explicit `--manifest-url` for the first update check.
   Keep `check-update`/`update` readable and auditable; reject a channel/key
   change without explicit config.
R4. Add tests for bundle layout/signature/checksum, install/uninstall dry-run
   and rollback, uninstall refusing a dirty/data directory, and update
   manifest channel selection. Do not actually install/uninstall in unit tests;
   use a temp prefix config seam.
R5. Update `doc/install.md`, `doc/upgrade.md`, `doc/configure.md`, and
   `README.md`; state systemd requirement for this step (sysvinit is M17-27).

## Design

Reuse `internal/make/make.go` for build packaging and the existing Ed25519
manifest code/signing helpers. Make install/uninstall operate on an injected
destination prefix so tests exercise the real file-ownership logic in a temp
tree. A bundle signature verifies the manifest/checksums before extracting; an
upgrade keeps the current version directory until health passes and rolls back
on failure. Document the build-time channel/default-manifest configuration and
the explicit `--manifest-url` fallback.

## Steps

1. Add bundle target and signed manifest/checksum generation.
2. Add install/uninstall/version-manifest logic with temp-prefix tests.
3. Add default channel/config and update verification.
4. Add docs and end-to-end temp-prefix test.

## Tests

- `TestBundleManifestVerifiesAndTamperFails`.
- `TestBundleInstallWritesOwnershipManifestAndService`.
- `TestBundleUninstallPreservesDataAndRefusesWithoutForce`.
- `TestBundleUpgradeRollsBackOnHealthFailure`.
- `TestUpdateChannelSelectionRejectsUnknownKey`.
- `TestSourceInstallNotClobberedByBundleUninstall`.

## Legacy import parity

No database schema change; no import mapping. Update operator docs only.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Bundle smoke test runs with a temp prefix and no service installation; the
privileged installer smoke check is documented and env-gated.

## Implementation notes

Implemented. New host-testable `internal/server/bundle` package (`bundle.go`,
`unit.go`) owns bundle build/verification, fresh install, upgrade glue,
ownership manifest and uninstall; `make bundle` (`internal/make/bundle.go`)
builds `_build/tempest-<version>-bundle.tar.zst`, its sibling manifest and the
detached `.json.sig`; `cmd/tempest/bundle.go` (`installCommand`/
`uninstallCommand`) exposes `tempest install --bundle ...` and
`tempest uninstall ...`. `capnp/settings.capnp` appends `UPDATE_CHANNEL`
(default `stable`) and `UPDATE_MANIFEST_URL` (default empty), validated in
`internal/server/settings`; no database schema change, so `import.go` and the
`M7-05a` parity table are unchanged (next free migration version stays **27**).

`internal/server/update` adds `KeyFingerprint`, `TrustedKeyFingerprints`,
`ResolveChannel`, `ResolveManifestURLSetting`, the trusted-key allowlist check
in `ReleaseKey`, build-time pins `pinnedDefaultChannel`/`pinnedTrustedKeys`,
`ApplyOptions.ArchivePath` (local bundle archive; SHA-256 still checked),
`Layout.CurrentVersion`, `VerifyArchiveSHA256` and `ExtractVerified`. `ldflagsFor`
now stamps `pinnedReleaseKey` only when `TEMPEST_BUILD_MANIFEST_URL` is set and
passes `TEMPEST_BUILD_DEFAULT_CHANNEL`/`TEMPEST_BUILD_TRUSTED_KEYS`; the CLI
reads `UPDATE_CHANNEL`/`UPDATE_MANIFEST_URL` from process env, env file, then
the database (`cmd/tempest/install_setting.go`) and prints channel, manifest URL
and key fingerprint in `check-update`/`update` output.

Deviations and implementation choices:

1. A local bundle manifest's `url` is the archive file name (there is no
   official release host); `update.Manifest.Validate` only requires a non-empty
   URL and bundle upgrades pass `ArchivePath` so nothing is downloaded.
2. `bundle.ValidateManifest` accepts a non-semver version such as `dev` for
   local bundles; the `--upgrade` path still goes through `update.Apply` and its
   semver/`minFromVersion` rules, so release upgrades remain semver-gated.
3. `make bundle` treats `TEMPEST_BUILD_RELEASE_KEY`/`TEMPEST_RELEASE_KEY` as the
   Ed25519 private signing key, writes the detached `.sig` when one is set,
   warns (writing an unsigned bundle) when neither is set, and fails when
   `ARGS=--sign` is passed without a key. `tempest install` and
   `check-update`/`update` still resolve a public key from those variables as
   before. The manifest/archive/URL never supply a key.
4. The shipped `tempest.service` and `tempest.conf.example` are templates
   (`@USER@`, `@GROUP@`, `@ENVFILE@`, `@BINDIR@`, `@LOCALSTATEDIR@`,
   `@TEMPDIR@`/`@ENVFILE@`) rendered at install time for the requested prefix,
   user and group. `internal/make` now renders its unit/env example through the
   same bundle helpers.
5. The release archive excludes `doc/plan-steps/` from the doc tree and ships
   `license.txt` at `<prefix>/doc/license.txt`; the installed doc tree is
   `<prefix>/doc`. `make bundle` also excludes `test-app`,
   `sandstorm-import-tool` and `tempest-release-key` as required.
6. An unprivileged `tempest install` skips chown and setcap with warnings (a
   temp-prefix smoke run); as root it applies ownership and file capabilities.
   The privileged systemd install smoke was not run on this host.
7. After a successful `--upgrade`, `bundle.Install` refreshes
   `<prefix>/bundle-install.json` to record the new version directory (so a
   later uninstall removes the active release); this is beyond the step text.
   A failed/rolled-back upgrade leaves the old ownership manifest and version
   in place.
8. `check-update`/`update` print the full resolved manifest URL (the step said
   host); this is a superset for auditability.
9. Tests: the six named tests (`TestBundleManifestVerifiesAndTamperFails`,
   `TestBundleInstallWritesOwnershipManifestAndService`,
   `TestBundleUninstallPreservesDataAndRefusesWithoutForce`,
   `TestBundleUpgradeRollsBackOnHealthFailure`,
   `TestUpdateChannelSelectionRejectsUnknownKey`,
   `TestSourceInstallNotClobberedByBundleUninstall`) plus
   `TestBundleUpgradeSuccessUpdatesOwnership` and
   `TestInstallUninstallCommandsUseTempPrefix` (CLI temp-prefix install,
   existing-install refusal, data-safe uninstall). `make build`,
   `./scripts/run-tests.sh -count=1 -timeout 30m` and `./scripts/doc-check.sh`
   pass; a signed-bundle temp-prefix install/uninstall smoke ran without
   starting a service. Operator docs (`doc/install.md`, `doc/upgrade.md`,
   `doc/configure.md`, `README.md`, `env.sh.example`) are in the code commit.
   Systemd is required for bundle install/upgrade; alternative init systems
   were completed in `M17-27` (the CLI and `install-service` support systemd,
   sysvinit and OpenRC; in-place upgrade remains systemd-only).

## Pitfalls

- Never extract an archive before verifying its signature/checksums; reject
  path traversal in bundle entries.
- Uninstall must not delete user data or a newer version directory.
- Do not make an unsigned default channel or silently trust a new key.
