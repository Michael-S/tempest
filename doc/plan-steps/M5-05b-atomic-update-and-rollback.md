# M5-05b - Atomic update apply and rollback

Milestone: M5 - Deployment and operations
Plan item: M5.5 (part b of two; part a is `M5-05a`)
Depends on: M5-05a, M5-04
Blocks: M5-08
Size: 3-4 days

## Context

`M5-05a` verifies release manifests and reports updates but writes nothing.
Applying an update safely needs a versioned layout, a DB backup, an atomic
swap, a health check, and rollback.

`M5-05a` is implemented. It ships `internal/server/update`:
`FetchAndVerify(manifestURL string, key ed25519.PublicKey) (Manifest, error)`
(detached `<url>.sig` sibling preferred, appended inline `"signature"` member
accepted), `ReleaseKey()` (`TEMPEST_RELEASE_KEY` over the build-time pin
`TEMPEST_BUILD_RELEASE_KEY`), `ResolveManifestURL(flagValue, channel)`
(`--manifest-url` > `TEMPEST_MANIFEST_URL` > the build-time pin
`TEMPEST_BUILD_MANIFEST_URL`; `{channel}` substituted; no default URL is baked
in), `ParseVersion`/`Compare`, `Check(current, manifest) Report` and
`Report.Notices`. `cmd/tempest check-update` is `checkUpdateCommand` in
`cmd/tempest/check_update.go`; `update --check-only` can delegate to it. The
health check is `GET /health` on the root host: 200 `{"status":"ok"}` while
the database answers, 503 `{"status":"unavailable"}` otherwise.
`cmd/tempest-release-key` (keygen/sign) produces signatures. `Manifest` has a
single archive `sha256` and **no** per-file hash list — see R2.

## Goal

`tempest update` verifies a manifest, backs up the DB, swaps the versioned
directory atomically, restarts the service, and rolls back automatically if the
new version fails its health check. Channels remain `stable`/`beta`.

## Requirements

R1. Layout change: binaries live in a versioned directory with a stable symlink
   (`<prefix>/bin/tempest -> ../lib/tempest/current/tempest`), or the atomic
   swap cannot work. Adjust `M5-02`'s unit to
   `ExecStart=<prefix>/bin/tempest` (the symlink) and `make install` to create
   `current`.
R2. `tempest update`:
   - verify signature and `sha256` (reuse `M5-05a`)
   - refuse if `current < minFromVersion` (print the required intermediate
     version)
   - refuse a major-version jump unless `--allow-major`
   - download to `<prefix>/lib/tempest/staging/<version>/`
   - extract; verify the archive's `sha256` against the manifest. The `M5-05a`
     manifest carries only that one archive digest, so verifying the binaries'
     hashes needs a new manifest field (e.g. `files: {path: sha256}`), appended
     to `Manifest` and checked by its `Validate` in this step; re-document the
     manifest in `M5-05a`'s notes
   - take a DB backup (`M5-04`'s `internal/server/backup`:
     `backup.Backup(dest, opts)` with `ExcludeGrains: true`, called in-process,
     so no control socket is involved)
   - stop the service, `rename()` the current dir to `<version>.old`, rename
     staging into place (same filesystem -> atomic)
   - start the service; if it fails `M5-05a`'s health check within 60s, roll
     back and restart the old version, exit non-zero
   - keep the last two old versions, prune the rest
R3. `tempest update --check-only` == `check-update`. `--yes` for non-interactive
   runs. (`update --check-only` can call `checkUpdateCommand` from
   `cmd/tempest/check_update.go` directly.)
R4. Log everything to the journal; the updater must be safe to run from cron
   with `--check-only`, and must refuse to apply without `--yes` when stdin is
   not a TTY.
R5. If the service manager is absent (`tempest serve` under a supervisor), the
   updater must refuse rather than kill an unrelated process tree.
R6. Do not delete the old version before the health check passes.

## Design

Atomic swap:

```
lib/tempest/
  current -> 1.2.3
  1.2.3/          tempest, sandbox-launcher, grain-agent
  1.1.0.old/
  staging/1.2.4/
```

`rename("staging/1.2.4", "1.2.4")`, then symlink swap via
`rename(tmpLink, "current")` (atomic on POSIX). Staging must be on the same
filesystem as `lib/tempest`.

## Steps

1. `internal/server/update/`: download, extract, hash check, swap, rollback,
   prune.
2. `cmd/tempest`: `update`, `--check-only`, `--yes`, `--allow-major`.
3. `internal/make`: versioned layout + `current` symlink; update the unit.
4. Tests.
5. `make build`.

## Tests

- `TestSha256MismatchRefused`.
- `TestMinFromVersionEnforced`.
- `TestMajorVersionRequiresFlag`.
- `TestAtomicSwap`: simulate with temp dirs; `current` points at the new
  version.
- `TestRollbackOnFailedHealth`: fake health check failure -> old version
  restored.
- `TestKeepsLastTwoOldVersions`.
- `TestRefusesWithoutServiceManager`.
- `TestNonTTYWithoutYesRefuses`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: run a local manifest server with a signed 1.2.4 over an installed
  1.2.3; `tempest update --yes` upgrades, service restarts, version reports
  1.2.4; break the new binary's health check and confirm rollback.

## Pitfalls

- `rename` across filesystems is not atomic; staging must be under the same
  prefix.
- Do not delete the old version before the health check passes; that is the
  whole rollback story.
- A failed DB backup aborts the update; do not proceed on a warning.
- If the service manager is absent, refuse rather than kill an unrelated
  process tree.
- Pruning must never remove the version `current` points at or the rollback
  target.
