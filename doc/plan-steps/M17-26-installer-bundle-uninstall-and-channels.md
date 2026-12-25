# M17-26 - Self-contained installer bundle, uninstall, and update channels

Milestone: M17 - Sandstorm parity completion
Plan item: M17.26
Depends on: M5-02, M5-05a, M5-05b
Blocks: M17-27
Size: 3-4 days
Status: planned

## Context

Tempest installs from source with `make install` into versioned `/opt/tempest`
directories and a systemd unit; the updater consumes a signed manifest via
`check-update`/`update`, but there is no self-contained installer bundle,
uninstall command, or default signed release channel. Sandstorm ships an
installer bundle with install/uninstall/service management and a default
release key/channel. Line numbers are as of Tempest commit `9e1fb85`.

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

## Pitfalls

- Never extract an archive before verifying its signature/checksums; reject
  path traversal in bundle entries.
- Uninstall must not delete user data or a newer version directory.
- Do not make an unsigned default channel or silently trust a new key.
