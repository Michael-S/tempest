# M5-04 - Whole-server backup and restore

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
