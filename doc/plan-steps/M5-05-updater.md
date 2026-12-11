# M5-05 - Updater and release channels

Milestone: M5 - Deployment and operations
Plan item: M5.5
Depends on: M5-02, M5-03
Blocks: M5-08
Size: 5-6 days

## Context

There is no updater. Upgrading means `git pull && make && make install` and a
service restart, with no signature verification and no rollback.

`pkg/exp/spk` already has Ed25519 signing/verification
(`sign.go:142-200`, `VerifySignature`) used for app packages - the same
primitive fits release manifests.

## Goal

An operator can run `tempest check-update` and `tempest update`; updates are
signed, verified against a pinned release key, applied atomically, and roll back
if the new binary fails to start. Channels: `stable` and `beta`.

## Requirements

R1. Release manifest (JSON, detached signature):

```json
{"version":"1.2.3","channel":"stable","minFromVersion":"1.0.0",
 "url":"https://.../tempest-1.2.3-linux-amd64.tar.zst",
 "sha256":"...","notesUrl":"...","publishedAt":"..."}
```

   Signature: Ed25519 over the canonical JSON bytes, `signature` field appended
   or a `.sig` sibling. Pin the public key at build time
   (`internal/make` embeds it via `-ldflags`), and allow
   `TEMPEST_RELEASE_KEY` to override for private deployments.
R2. `tempest check-update [--channel stable|beta] [--manifest-url URL]`:
   fetches, verifies, compares versions (semver), prints "up to date" or the
   new version and notes URL. Exit 0 always unless the fetch/verify fails
   (exit 1), so it is safe in cron.
R3. `tempest update`:
   - verify signature and `sha256`
   - refuse if `current < minFromVersion` (print the required intermediate
     version)
   - download to `<prefix>/lib/tempest/staging/<version>/`
   - extract; verify the binaries' hashes against the manifest
   - take a DB backup (`M5-04`, DB+packages, `--exclude-grains`)
   - stop the service, `rename()` the current dir to `<version>.old`, rename
     staging into place (same filesystem -> atomic)
   - start the service; if it fails health check within 60s, roll back and
     restart the old version, exit non-zero
   - keep the last two old versions, prune the rest
R4. Health check: `tempest version --json` and an HTTP `GET /health` (add it
   here: returns 200 when the DB is open and the server is accepting; 503
   otherwise). `M5-08` documents it.
R5. Layout change: binaries must live in a versioned directory with a stable
   symlink (`<prefix>/bin/tempest -> ../lib/tempest/current/tempest`), or the
   atomic swap cannot work. Adjust `M5-02`'s unit to `ExecStart=<prefix>/bin/tempest`
   (the symlink) and `make install` to create `current`.
R6. `tempest update --check-only` == `check-update`. `--yes` for non-interactive.
R7. Never update across a major version without `--allow-major`.
R8. Log everything to the journal; the updater must be safe to run from cron
   with `--check-only`.

## Design

Atomic swap:

```
lib/tempest/
  current -> 1.2.3
  1.2.3/          tempest, sandbox-launcher, grain-agent
  1.1.0.old/
  staging/1.2.4/
```

`rename("staging/1.2.4", "1.2.4")`, then `symlink` swap via
`rename(tmpLink, "current")` (atomic on POSIX).

## Steps

1. `internal/server/update/` (new): manifest fetch/verify, semver compare,
   download, swap, rollback.
2. `cmd/tempest`: `check-update`, `update`.
3. `internal/make`: versioned layout + `current` symlink; embed release key.
4. `server.go`: `/health`.
5. `make build`.

## Tests

- `TestManifestSignatureVerified` (bad signature -> refused).
- `TestSha256MismatchRefused`.
- `TestMinFromVersionEnforced`.
- `TestMajorVersionRequiresFlag`.
- `TestAtomicSwap`: simulate with temp dirs; `current` points at the new version.
- `TestRollbackOnFailedHealth`: fake health check failure -> old version
  restored.
- `TestKeepsLastTwoOldVersions`.
- `TestHealthEndpoint`: 200 when serving, 503 when the DB is closed.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: run a local manifest server with a signed 1.2.4 over an installed
  1.2.3; `tempest update --yes` upgrades, service restarts, version reports
  1.2.4; break the new binary's health check and confirm rollback.

## Pitfalls

- `rename` across filesystems is not atomic; staging must be under the same
  prefix.
- The release key must not be replaceable by the manifest (no key id in the
  manifest unless you also pin a keyring). One key, pinned at build time, is
  the simplest safe design.
- `minFromVersion` exists because DB migrations are forward-only (`M5-03`);
  skipping versions can skip a migration that cannot run out of order. Enforce
  it strictly.
- Do not delete the old version before the health check passes; that is the
  whole rollback story.
- If the service manager is absent (`tempest serve` under a supervisor), the
  updater must refuse rather than kill an unrelated process tree.
