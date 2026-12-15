# M5-05b - Atomic update apply and rollback

Milestone: M5 - Deployment and operations
Plan item: M5.5 (part b of two; part a is `M5-05a`)
Depends on: M5-05a, M5-04
Blocks: M5-08
Size: 3-4 days
Status: implemented (2026-12-14); see Implementation notes.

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
`cmd/tempest-release-key` (keygen/sign) produces signatures. At the start of
this step `Manifest` had a single archive `sha256` and **no** per-file hash
list — see R2 (the step added `files`; see Implementation notes).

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

## Implementation notes

Implemented 2026-12-14 on top of `1aa07b2`; code committed as `7496f37`, this
documentation commit separate (the user asked for a separate doc commit). No
database schema change: only a read-only `database.DB.SettingNames()` preflight
and a new settings constructor; no legacy-import mapping is needed.

What shipped:

- `internal/server/update/apply.go` (new):
  - `Layout` / `DefaultLayout(prefix)` for `<prefix>/lib/tempest` and the
    stable `<prefix>/bin/tempest` symlink (`VersionDir`, `CurrentLink`,
    `CurrentDir`, `StagingRoot`, `StagingDir`, `OldDir`), `InstallBinaries`
    (the three executables with their capabilities) and `ServiceManager`
    (`Available`/`Stop`/`Start`).
  - `Apply(ctx, ApplyOptions) (ApplyResult, error)`: enforces the upgrade
    restrictions (non-semver running version, `minFromVersion`, `--allow-major`,
    required binaries in `files`, installed-version/current-symlink match),
    downloads the archive to `staging/`, verifies the archive sha256, extracts
    a `.tar.zst` accepting only the regular files listed in `Manifest.Files`
    (directories ignored, extra entries and symlinks/hardlinks/devices
    refused, path-escape and size bounds), verifies each file's sha256, sets
    modes/ownership/capabilities in staging, writes the pre-update DB backup,
    stops the unit, renames the current version to `<version>.old`, renames
    staging into place, atomically swaps the `current` symlink, starts the
    unit, polls the health check for 60s (500ms default interval), rolls back
    on start/health failure (failed dir moved to `<version>.failed`, old dir
    renamed back, symlink restored, old service started) and prunes `.old`
    directories keeping the two most recent.
  - `Manifest.Files map[string]string` (`json:"files"`): archive-relative
    slash path -> 64-hex sha256. `Validate` requires a non-empty map, clean
    relative paths (no leading `/`, no `\`, no `.`/`..`/empty components) and
    valid sha256 digests. This is the field `M5-05a`'s notes flagged as
    needed by R2; `check-update` validates it too, so a manifest without
    `files` is now refused.
- `internal/server/main`: `container.go` gains `sandboxLauncherPath()`: the
  launcher is resolved as a sibling of `os.Executable()` (the versioned
  directory) with `config.Libexecdir + "/tempest/tempest-sandbox-launcher"`
  kept as a fallback for an uninstalled `_build` binary.
- `c/sandbox-launcher.c`: `open_agent()` resolves `tempest-grain-agent` beside
  `/proc/self/exe` and falls back to the compiled-in `AGENT_PATH`.
- `internal/make`:
  - `Config.Libdir` (flag `--libdir`, default `${PREFIX}/lib`; old configs get
    it via `Normalize`); `tempestLibDir()` is `<libdir>/tempest`.
  - `make install` runs `_build/tempest version --json`, sanitizes the version
    (`sanitizeVersionDir`: `[A-Za-z0-9._+-]`, fallback `dev`), installs
    `tempest`, `tempest-sandbox-launcher` and `tempest-grain-agent` into
    `<libdir>/tempest/<version>/` with the same modes/caps/ownership as
    before, points `<libdir>/tempest/current` at `<version>` and
    `<bindir>/tempest` at the relative target
    (`../lib/tempest/current/tempest` by default) with atomic symlink swaps
    (`installSymlink`).
  - `uninstall` removes the `<bindir>/tempest` symlink, the whole
    `<libdir>/tempest` tree, and still cleans the legacy `<libexecdir>/tempest`
    helper paths.
  - `installExe` now opens with `O_TRUNC` and chmods 0750 so a reinstall
    cannot leave trailing bytes from a larger previous binary.
  - The systemd unit is unchanged: its `ExecStart=<bindir>/tempest` now goes
    through the stable symlink; only the doc comment records this. The
    optional sysvinit script's `DAEMON` likewise uses the symlink.
- `cmd/tempest`:
  - `update.go`: `updateCommand` / `runUpdate` (`--check-only`, `--yes`,
    `--allow-major`, `--channel`, `--manifest-url`, plus test/manual
    overrides `--prefix`, `--sandstorm-dir`, `--env-file`, `--health-url`);
    `systemdService` (`/run/systemd/system` + `systemctl` preflight, stop,
    start); default setcap `tempest: cap_net_bind_service+ep`,
    `tempest-sandbox-launcher: cap_sys_admin,cap_net_admin,cap_mknod+ep`;
    default in-process backup via `backup.Backup(dest, opts)` with
    `ExcludeGrains: true`, `StopGrains: false`, destination
    `<sandstormDir>/backups/pre-update-<oldVersion>-<UTC>.tar.zst`; local
    health probe; interactive `[y/N]` confirmation when stdin is a TTY.
  - `isTerminal` uses `unix.IoctlGetTermios(TCGETS)` (not `ModeCharDevice`):
    `/dev/null` is a character device, so the first implementation let cron's
    `tempest update < /dev/null` through the non-TTY guard; found by smoke-
    testing the built binary and fixed with a test.
  - `localHealthCheck(sandstormDir, envFile)`: reads the service environment
    from its EnvironmentFile (`readEnvFile`, tolerant of `export`/quotes,
    missing file = empty), layers it over process env, DB `settings` rows and
    schema defaults via the new `settings.NewLayeredWithEnv`; probes
    `http://<local>:<HTTP_PORT>/health` with `Host: <BASE_URL host>`, where
    `<local>` is the first `BIND_ADDRESS` entry, loopback for empty/wildcard
    (`localProbeAddr`). The DB is opened without migrations
    (`database.OpenSQL` + `OpenExistingSQL`) and preflighted with
    `DB.SettingNames()` so a non-Tempest file yields an error instead of
    `settings.Layered`'s fatal exit. `--health-url` overrides this entire path.
  - `check_update.go`: shared `fetchVerifiedRelease(stderr, command, channel,
    manifestURL)` now does URL resolution, key loading, fetch/verify and
    channel check for both `check-update` and `update`.
  - `main.go`: `cliDeps.update`, `update` dispatch and usage line; the
    `update` "not implemented" stub is gone.
- `internal/server/settings/store.go`: `NewLayeredWithEnv(env, db)` exported
  for the CLI health probe.

Decisions (asked and answered by the user before coding):

1. **Layout scope:** all three binaries move together into
   `<prefix>/lib/tempest/<version>/`; the server and C launcher resolve their
   helpers beside their own executable, so rollback switches the server and
   helpers as one unit. `libexecdir` is no longer used for these binaries
   (the old paths stay only as runtime fallback and uninstall cleanup).
2. **`make install` version name:** read from the built binary's
   `version --json` (e.g. `v0.0.0-20261215021028-1aa07b24edce+dirty`), sanitized
   into a directory-safe component; no new build-time version stamp.
3. **Health-check target:** local probe derived from effective settings as
   above (decision 3 in the question), with `--health-url` as the override
   hook for tests/manual runs.
4. **Ownership/modes/caps:** copy owner/group from the installed
   `current/tempest` (chown runs only when euid is 0, so unprivileged library
   tests keep their own ownership), modes 0750, known capabilities via
   `setcap`; a setcap failure aborts while the old version is still running.
5. **Service manager:** systemd only (`/run/systemd/system` + `systemctl`);
   refuse otherwise rather than signalling a process tree.

Other deviations and notes:

- **`Manifest.Files` is required by `Validate`** and `Apply` requires the three
  `InstallBinaries` names to be present. This changes released-manifest
  format after `M5-05a` (no release exists yet); `M5-05a`'s notes and tests
  were updated in this commit. `Manifest` now contains a map, so the two
  `FetchAndVerify` equality checks in `update_test.go` use
  `reflect.DeepEqual`.
- **Archive format** is tar+zstd only (`klauspost/compress/zstd`, already a
  direct dependency from M5-04): archive entries must be the files named in
  `Manifest.Files`, at the archive root; only `TypeDir` and `TypeReg` are
  accepted.
- **Refusals before any write:** non-semver running version, already
  up-to-date (exit 0 "up to date", nothing fetched), `minFromVersion`,
  `--allow-major`, missing required binary in `files`, `current` symlink not
  naming the running version, unavailable service manager, missing
  backup/health/setcap collaborator.
- **Backup destination** is under `<sandstormDir>/backups` and the directory is
  created before the backup call; a backup failure aborts with the service
  still running (Pitfalls). `--sandstorm-dir` and `--prefix` exist for tests
  and non-default installs; `config.Localstatedir`/`config.Prefix` are the
  defaults.
- **The `M3-01` TODO about `--rotate-session-key` was assigned to this step in
  prose but is not in M5-05b's Requirements**; it was not implemented and the
  `M3-01` note was corrected to say so.
- **The manual DoD was not run:** this host has no installed layout/service
  and no systemd PID 1 (`/run/systemd/system`). The smoke check that found the
  `/dev/null` bug was `_build/tempest update < /dev/null`, which now prints
  the non-TTY refusal and exits 1; `_build/tempest version --json` prints a
  build-version-style version. The swap, rollback, prune, service, backup,
  setcap and health seams are covered by the tests below.

Tests added (`internal/server/update/apply_test.go`,
`cmd/tempest/update_test.go`, `internal/make/service_test.go`):

- Named in the step: `TestSha256MismatchRefused` (archive and per-file digest
  subtests), `TestMinFromVersionEnforced`, `TestMajorVersionRequiresFlag`
  (refused/allowed), `TestAtomicSwap`, `TestRollbackOnFailedHealth`,
  `TestKeepsLastTwoOldVersions`, `TestRefusesWithoutServiceManager`
  (unavailable/nil), `TestNonTTYWithoutYesRefuses`.
- Additional: `TestStartFailureRollsBack`,
  `TestArchiveRejectsUnexpectedEntry` (unlisted file, symlink),
  `TestBackupFailureAborts`, `TestApplyUpToDate`,
  `TestApplyUnknownCurrentVersionRefused`,
  `TestApplyRequiresRequiredBinariesInManifest`,
  `TestApplyMismatchedInstalledVersion`, `TestWaitHealthyRetriesUntilPass`,
  `TestUpdateCheckOnlyDelegates`, `TestUpdateInteractivePromptDeclines`,
  `TestUpdateAppliesWithYes` (full CLI path with signed manifest, archive,
  backup/setcap/service fakes and `--health-url`),
  `TestLocalHealthCheckUsesSettings`, `TestLocalHealthCheckMissingDatabase`,
  `TestLocalProbeAddr`, `TestReadEnvFile`, `TestConfirmYes`,
  `TestIsTerminalRejectsDevNull`; `internal/make/service_test.go`:
  `TestSanitizeVersionDir`, `TestTempestVersionFromJSON`,
  `TestTempestBinLinkTarget`, `TestInstallSymlinkReplacesExisting`;
  `cmd/tempest/main_test.go`: `TestCLIUpdateDelegates` (replaces
  `TestCLIReservedSubcommandsReportNotImplemented`).
- Manifest validation: `TestManifestValidate` gained missing/empty files,
  bad hash, absolute, parent and unclean path cases.

RED proven by mutation (`if false`/`if true` per site, each restored in a
`finally`): bypassing the archive sha256 check fails
`TestSha256MismatchRefused`; bypassing the `RequiresIntermediate` guard fails
`TestMinFromVersionEnforced`; bypassing the `MajorJump`/`AllowMajor` guard
fails `TestMajorVersionRequiresFlag`; bypassing the swap-symlink call fails
`TestAtomicSwap`; bypassing the start/health failure branch fails
`TestRollbackOnFailedHealth`; skipping the prune loop fails
`TestKeepsLastTwoOldVersions`; bypassing `Service.Available()` fails
`TestRefusesWithoutServiceManager`; bypassing the non-TTY guard fails
`TestNonTTYWithoutYesRefuses`. The `isTerminal` TCGETS fix was found by the
binary smoke check and pinned by `TestIsTerminalRejectsDevNull`.

Verification: `./scripts/run-tests.sh -count=1` and `make build` pass. One
intermediate full-suite run hit a pre-existing-looking `internal/server/main`
`TestConnectProxiesBytes` `TempDir RemoveAll cleanup: directory not empty`
flake; the test passed standalone and the full rerun passed. Next step in plan
order is `M5-06` (`Depends on: M5-01, M3-07a`, both implemented). Both
`M5-06`, `M5-07`, `M5-08`, `M6-01a` and `M6-01b` have since been implemented;
`M6-02` is next in plan order.
