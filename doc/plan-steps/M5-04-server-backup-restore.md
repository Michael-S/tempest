# M5-04 - Whole-server backup and restore

Status: implemented (2026-12-14); see Implementation notes.

Milestone: M5 - Deployment and operations
Plan item: M5.4
Depends on: M5-03, M1-03a (grain backups share the walk code)
Blocks: M5-05a, M5-08
Size: 3-4 days

## Context

There is no server-level backup. Data lives in:

- `<localstatedir>/sandstorm/sandstorm.sqlite3` (DB)
- `<localstatedir>/sandstorm/apps/<pkgID>/` (package images)
- `<localstatedir>/sandstorm/grains/<grainID>/sandbox/` (grain data)
- `<localstatedir>/sandstorm/session-key` (seals cookies)
- `<localstatedir>/sandstorm/mnt/` (sandbox mount point, ephemeral)
- settings: env file (`/etc/tempest/env`) and the DB settings table (`M3-07`)

A naive `cp` of a live SQLite DB is corrupt. A naive tar of live grain dirs can
capture half-written files.

## Goal

`tempest backup <path>` produces a single archive that restores to a working
server with `tempest restore <path>`, while the server is running, without
stopping grains for longer than necessary.

## Requirements

R1. Archive format: `.tar.zst` (zstd is already a dependency? check `go.mod`;
   `ulikunitz/xz` is present for spk, zstd may not be - if not, use `.tar.xz`
   with the existing xz package, or add `klauspost/compress/zstd`).
   Layout:

```
tempest-backup.json          # format version, tempest version, created, hostname
sandstorm.sqlite3            # consistent snapshot (VACUUM INTO)
session-key                  # 0600 in the archive
apps/<pkgID>/...
grains/<grainID>/sandbox/...
env                          # copy of the env file if readable
```

R2. DB snapshot: `VACUUM INTO '<tmp>/sandstorm.sqlite3'`. This is safe on a live
   DB and produces a consistent file. Do **not** copy the file.
R3. Grain data: the only reliable consistency mechanism is stopping the grain.
   Implement: for each grain, `dropGrainRuntime` (stop + drop sessions; since
   `M1-02b` it returns the container, so `Wait()` for it before copying), copy
   its `sandbox/` dir, leave it stopped (it respawns on demand). Batch this with
   a configurable pause so the server is not fully down: default
   `--stop-grains=true`; `--stop-grains=false` copies live with a warning that
   the archive may be inconsistent.
R4. Packages: copy `apps/` as-is. Packages are immutable once installed, so no
   stopping needed. Skip the temp dir (`config.TempDir`).
R5. `tempest restore <path> [--force]`:
   - refuse if the target DB exists and `--force` is absent
   - extract to a staging dir, validate `tempest-backup.json` and the DB
     (`PRAGMA integrity_check`)
   - move current data aside (`<localstatedir>/sandstorm.restore-<ts>`) rather
     than deleting, then move the staged tree into place
   - fix ownership/permissions (the server user)
   - print the next steps (start the service, run `tempest migrate`)
R6. Restore must run migrations on the restored DB (a backup from an older
   version must upgrade).
R7. Progress: print per-grain progress and a final summary (grains, packages,
   bytes, duration).
R8. `tempest backup --exclude-grains` for DB+packages only (fast, for config
   backup).
R9. The archive must not contain the `mnt/` directory or any sockets.

## Design

```go
func backup(dest string, opts Options) error {
    tmp, _ := os.MkdirTemp("", "tempest-backup-*")
    db.Exec(`VACUUM INTO ?`, filepath.Join(tmp, "sandstorm.sqlite3"))
    // stop grains if requested, collect list
    // tar + compress
}
```

## Steps

1. `internal/server/backup/server.go` (new): snapshot, walk, manifest.
2. `cmd/tempest`: `backup`, `restore` subcommands.
3. Reuse `M1-03`'s walk helpers where possible (they operate on one grain; the
   server backup is a superset).
4. `make build`.

## Tests

- `TestBackupArchiveLayout`: run against a temp localstatedir with one package
  and one grain; assert the tar entries.
- `TestBackupDbIsConsistent`: write rows in a goroutine while backing up; open
  the archived DB and `PRAGMA integrity_check` -> ok.
- `TestBackupStopsGrainsWhenAsked`: fake container killed.
- `TestRestoreRoundTrip`: backup, wipe, restore, start a server, list grains.
- `TestRestoreRefusesExistingWithoutForce`.
- `TestRestoreMovesOldDataAside`.
- `TestRestoreRejectsCorruptArchive`.
- `TestRestoreRunsMigrations`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: back up a server with 3 grains, restore into a fresh localstatedir,
  log in (session key preserved), all grains open with data.

## Pitfalls

- `VACUUM INTO` fails if the destination exists; use a fresh temp path.
- The session key must be included or every user is logged out after restore.
  Treat the archive as a secret (it contains the key and all grain data):
  `chmod 0600`, and say so in the CLI output.
- Restoring over a running server corrupts it. The CLI must detect a running
  service (`systemctl is-active`) and refuse unless `--force` plus the service
  is stopped.
- Hard links and symlinks inside grain dirs: preserve symlinks as symlinks, but
  refuse absolute symlinks that escape the archive root (same rule as `M1-03`).
- Do not include `apps/` package dirs that are not referenced by the DB
  (orphans from `M1-09` failures); they waste space and can be skipped with
  `--prune-orphans`.

## Implementation notes

Implemented 2026-12-14 (commit `0ec99c5`). Context above describes the tree
before the step.

Code:

- `internal/server/backup/` (new package):
  - `backup.go`: `FormatVersion` 1, `ManifestPath`, `DefaultEnvFile`,
    `Manifest`, `Options`, `DefaultOptions` 117, `withDefaults` 133,
    `Backup` 191, `snapshotDatabase` 438, `listSnapshotIDs` 451,
    `addTree` 481, `addFile` 537, `addBytes` 563, `copyFile` 580.
  - `restore.go`: `ErrDatabaseExists`/`ErrCorruptArchive`/`ErrUnsafeArchive`,
    `RestoreSummary`, `Restore` 67, `extractArchive` 259, `integrityCheck` 372,
    `moveAside` 383, `chownTree` 407, `ownerOf` 421, `pathWithin` 429,
    `checkSymlinkTarget` 439.
  - `walk.go`: `TreeEntry`, `WalkTree` — M1-03a's sandbox walk, extracted so the
    grain zip download and this archive agree on what a grain's data is.
- `internal/server/database/backup.go` (new): `VacuumInto`, `IntegrityCheck`,
  `OpenExistingSQL`, `Tx.AllGrainIDs`, `Tx.AllPackageIDs`.
- `internal/server/main/control.go` (new): `startControlSocket` 58,
  `Close` 84, `probeControlSocket` 93, `serve` 111, `handle` 124,
  `dispatch` 150, `checkPeerCredentials` 185.
- `internal/server/main/main.go`: starts the control socket after `newServer`
  (fatal-free: a failure only logs and leaves the CLI copying live data).
- `internal/server/main/backup.go`: `addSandboxToZip` now calls
  `backup.WalkTree`; behaviour unchanged (`TestBackupZipLayout` and
  `TestBackupStopsContainer` still pass).
- `internal/config/derived.go`: `ControlSocket`.
- `cmd/tempest/backup.go` (new): `systemdServiceIsActive` 30,
  `backupCommand` 48, `restoreCommand` 139, `pluralGrains`, `humanBytes`,
  `parseOwner`/`lookupID`, `openControlStopper` 301, `StopGrain` 314,
  `request` 326.
- `cmd/tempest/main.go`: `backup`/`restore` dispatch; `check-update`/`update`
  kept the not-implemented stub at this commit (`check-update` is since
  implemented by `M5-05a`; `update` is since implemented by `M5-05b`, which
  also versioned the installed binaries under `<prefix>/lib/tempest/`).
- `go.mod`: `github.com/klauspost/compress` promoted to a direct dependency
  (zstd; it was already in the module graph).

Tests added (`internal/server/backup/backup_test.go`,
`internal/server/main/control_test.go`, `cmd/tempest/backup_test.go`): the eight
named tests (`TestBackupArchiveLayout`, `TestBackupDbIsConsistent`,
`TestBackupStopsGrainsWhenAsked`, `TestRestoreRoundTrip`,
`TestRestoreRefusesExistingWithoutForce`, `TestRestoreMovesOldDataAside`,
`TestRestoreRejectsCorruptArchive`, `TestRestoreRunsMigrations`) plus
`TestBackupStopperErrorFailsTheBackup`, `TestBackupExcludesGrains`,
`TestBackupPrunesOrphans`, `TestRestoreRejectsUnsafePaths`,
`TestRestoreLeavesEnvWhenTargetHasNone`, `TestControlSocketStopsGrain`,
`TestControlSocketRejectsUnknownCommand`,
`TestControlSocketRefusesSecondServer`, `TestBackupAndRestoreCommands`,
`TestRestoreCommandRefusesRunningService`, `TestBackupRestoreUsage`,
`TestBackupRefusesStoppingWithoutServer`, `TestControlStopper`,
`TestOpenControlStopperRequiresServer`, `TestParseOwner`, `TestHumanBytes`,
and `TestCLIDelegatesBackupAndRestore` (which replaces the backup/restore half
of `TestCLIReservedSubcommandsReportNotImplemented`).

RED was proven by mutation for every new named test except R2's: making the
archive 0644 failed `TestBackupArchiveLayout`; disabling the `StopGrain` call
failed `TestBackupStopsGrainsWhenAsked`; disabling the force check, the
move-aside rename, the integrity check, the migration call, the path-escape
guards and the control socket's grain argument each failed the test that owns them.
**R2's mutation was not proven:** replacing `VACUUM INTO` with a plain file copy
of the database still passed `TestBackupDbIsConsistent` in 5 of 5 runs, because
SQLite writes pages to the database file only during a commit and the window is
microseconds. The test asserts the archived database is valid and complete under a
continuous writer, which a lucky copy also satisfies; the requirement is enforced by
construction (`database.VacuumInto` is the only snapshot path).

Deviations:

1. **Grain stopping goes through a new local control socket.** R3 says to call
   `dropGrainRuntime` per grain, but `tempest backup` is a separate process and
   only the server owns containers. `internal/server/main/control.go` listens on
   `<localstatedir>/sandstorm/control.sock` (mode 0600, peer uid must be the
   server's uid or root via `SO_PEERCRED`) and serves `ping` and
   `stop-grain <id>` (drop + `Wait`). This was the recommended option on the
   design question put to the user; the answer timed out. When no socket answers
   the CLI warns, sets `StopGrains=false` and copies live data. The protocol is
   versionless and an unknown command answers `error: ...`, so a CLI/server
   version skew degrades instead of failing a backup.
2. **The env file is restored only over an existing one** (the second design
   question, also unanswered): an archive's `env` is written to `--env-file` only
   when that file already exists; otherwise it is left at `<sandstorm>/env` and the
   summary names it. Restore never creates `/etc` configuration 0644-style.
3. **`--pause` is a per-grain delay**, default 0. R3's "configurable pause so the
   server is not fully down" is satisfied by construction: only one grain is stopped
   at a time, so the pause is a courtesy gap between stops, not a batching knob.
4. **A running service refuses a restore even with `--force`.** The Pitfall says
   "--force plus the service is stopped"; `--force` here only overrides the
   existing-database refusal, and `systemctl is-active --quiet tempest` alone
   blocks. The check needs `/run/systemd/system`; without systemd it is skipped.
5. **Archive layout details:** an explicit directory entry per tree
   (`apps/<pkgID>/`, `grains/<id>/sandbox/`) so an empty tree survives;
   ownership fields are zeroed in tar headers; file modes drop group/other write
   bits; the archive is written to a temp file beside the destination and
   renamed, so an existing archive is replaced atomically (R did not say).
6. **Ownership of the restored tree** comes from the directory being replaced
   (or `--owner user:group`); running as root with nothing to inherit warns
   rather than guessing an account.
7. **R6 always runs `Migrate`**; `RestoreSummary.Migrated` reports whether the
   version actually changed.
8. **No cross-process lock.** A grain can be restarted between its stop and its
   copy, the same race M1-03a records in its deviation 8; there is no per-grain
   latch here either. `M5-07` R3 assumes a shared lock for the demo reset;
   `M5-07` has since added it at `<sandstormDir>/backup.lock` (`flock`,
   `internal/server/backup/lock.go`), held by `tempest backup` for the whole
   backup and tried non-blocking by the demo reset.
9. **New database-package entry points** (`VacuumInto`, `IntegrityCheck`,
   `OpenExistingSQL`, `AllGrainIDs`, `AllPackageIDs`) keep the "no SQL outside
   `internal/server/database/`" rule intact.

`M5-06`'s pitfall ("include `acme/` in `M5-04`'s archive") was **not** true of
this archive: it covers the database, `apps/`, `grains/`, the session key and the
env file only. `M5-06` has since extended `Backup` with both `acme/` and
`certs/` (user decision); the archive-layout and restore-round-trip tests
cover both extra trees, and `restore` needs no special handling because it
extracts any entry in the archive.

Legacy import parity: no schema change, so `import.go`, its tests and the
`M7-05a` parity table are untouched. A backup/restore round trip is not an import
mapping (both ends are Tempest's own format).

Manual DoD not run (needs an installed launcher and a browser). The automated
equivalents: `TestRestoreRoundTrip` (grain rows, sandbox bytes, session key and
`mnt/` come back), `TestBackupAndRestoreCommands` (the same through the CLI's
flag parsing, including the `--force` refusal and the env-file rule) and
`TestControlSocketStopsGrain` (the server-side stop the CLI depends on). The
"log in after restoring into a fresh localstatedir" half is untested: no dev server
or browser in this environment.
