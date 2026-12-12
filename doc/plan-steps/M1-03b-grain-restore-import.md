# M1-03b - Grain restore from a backup

Status: implemented (2026-12-12); see Implementation notes.

Milestone: M1 - Grain and app lifecycle
Plan item: M1.3 (part b of two; part a is `M1-03a`)
Depends on: M1-03a, M1-06, M0-05 (container factory for tests)
Blocks: M7-01a
Size: 2 days

## Context

`M1-03a` produces a zip with a canonical `grain.GrainInfo` `metadata` file and
a `var/` tree. The metadata is unframed raw canonical capnp
(`capnp.Canonicalize` output): read it with
`&capnp.Message{Arena: capnp.SingleSegment(data)}`, **not** `capnp.Unmarshal`,
which expects a stream header. Since `M1-06`, `appVersion` and a non-empty
`appId` are both written from the grain's `packages` row; backups made before
`M1-06` and backups of packages whose `appId` could not be backfilled carry an
empty `appId`. The archive is Tempest-native: Sandstorm's backup tool
writes `data/` and a framed message, so its archives are not directly
restorable here (see `M1-03a` implementation notes).

Restore creates a **new** grain; it does not reuse a trashed row (that is
`M1-02a`'s `RestoreGrain`, a different concept).

## Goal

`POST /grain/restore` accepts a backup zip and creates a new grain owned by the
caller, with the archived data, refusing unknown apps or newer app versions with
a clear error.

## Requirements

R1. `POST /grain/restore` on the root host, authenticated by the user session
   cookie. Body is a raw `application/zip` (simpler than multipart). Stream the
   body to a temp file under `config.TempDir`, then `zip.OpenReader`; do not
   `io.ReadAll` the request.
R2. Validate `metadata`: it must parse as `grain.GrainInfo` (raw canonical
   capnp, no packing), have a non-empty `appId`, and be the only `metadata`
   entry. Reject duplicates and missing metadata with 400. (Entry order is not
   checked: the metadata is read in its own pass, so "first" has no meaning
   here. See Implementation notes, deviation 1.)
R3. Find an installed, ready package with `appId` equal to `metadata.appId`;
   409 with a clear message if none (or if the app is installed but its
   installation has not finished). If `metadata.appVersion` is greater than
   the installed `appVersion`, reject with 409 naming both versions.
R4. Create a new grain id, a new `grains` row with the metadata title (suffixed
   " (restored)", then " (restored 2)" and so on, if a grain with that title
   already exists), copy `var/` into the new sandbox dir, and attach the
   owner's keyring entry with the caller's permissions. Return `{"id": "..."}`
   (201).
R5. Zip-slip protection: reject any entry whose cleaned name escapes the target
   (`..`, absolute paths, backslashes). Reject entries over a configurable size
   limit (default 2 GiB total, 256 MiB per file) to avoid zip bombs.
R6. Set file modes from the zip but never setuid/setgid bits, and never create
   symlinks pointing outside the tree. Do not trust directory entry modes.
R7. On any error after creating the temp dir/grain row, clean up: remove the
   temp upload, the new sandbox directory, and the row (or create the row only
   after the copy succeeds).
R8. Keep the endpoints discoverable in code comments; `M5-08` documents them.

## Design

```go
zr, err := zip.OpenReader(tmpPath)
for _, f := range zr.File {
    name := filepath.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
    if strings.HasPrefix(name, "..") || filepath.IsAbs(name) { return errZipSlip }
    if f.Name == "metadata" { metaBytes, err = readLimited(f, maxMetadata) ; continue }
    if !strings.HasPrefix(name, "var/") { continue }
    dst := filepath.Join(sandboxDir, strings.TrimPrefix(name, "var/"))
    if !strings.HasPrefix(dst, sandboxDir+string(os.PathSeparator)) { return errZipSlip }
    ...
}
```

Restore is a two-phase operation: extract to a staging directory, validate
everything, then rename into place and commit the DB row. A failure at any point
must leave no half-restored grain visible in the keyring.

## Steps

1. `internal/server/main/backup.go`: `readGrainBackup`, metadata decode,
   extraction with zip-slip/size checks.
2. `internal/server/main/server.go`: the `POST` route.
3. `internal/browser/main/view.go` + `message.go`: upload form on the grains
   page.
4. Tests.
5. `make build`.

## Tests

- `TestRestoreRoundTrip`: backup -> delete grain -> restore -> new grain has the
  same `var/` contents and title.
- `TestRestoreRejectsNewerAppVersion`: metadata appVersion 5, installed 4 -> 409.
- `TestRestoreRejectsZipSlip`: entry `../../etc/passwd` -> 400, nothing written
  outside.
- `TestRestoreRejectsSymlinkEscape`.
- `TestRestoreUnknownAppId`: 404/409 with a clear message.
- `TestRestoreDuplicateMetadata`: two `metadata` entries -> 400.
- `TestRestoreCleansUpOnFailure`: failed extraction leaves no row or directory.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: restore a backup through the UI, open the restored grain, confirm the
  data is present; try an archive with `../` entries and confirm 400.

## Pitfalls

- The title is attacker-controlled from a zip: sanitise before storing it. The
  download path (`M1-03a`) also sanitises for `Content-Disposition`.
- `zip.File.Mode()` may claim setuid bits or a symlink; mask the mode and
  reject symlinks whose target escapes.
- Do not restore into an existing sandbox directory. Always a fresh id.
- Backups whose `metadata.appId` is empty (made before `M1-06`, or of a
  package whose app id could not be recovered) cannot be matched to an
  installed app: reject them with a message that names the missing app id,
  not a crash.

## Implementation notes

Implemented 2026-12-12. The Context line numbers above describe the tree before
the step.

Code (line numbers in the current tree):

- `internal/server/main/restore.go` (new, 674 lines): `handleGrainRestore` 81,
  `restoreAccountID` 149, `receiveRestoreUpload` 173,
  `readGrainBackupMetadata` 208, `packageForRestore` 275,
  `uniqueRestoreTitle` 328, `restoreGrainData` 371, `extractGrainBackup` 443,
  `extractZipFile` 530, `checkSymlinkTarget` 569, `readZipEntry` 587,
  `normalizeZipName` 613, `pathWithin` 618, `sanitizeRestoreTitle` 630,
  `truncateTitle` 649, `respondRestoreError` 665.
- `internal/server/main/server.go`: `POST /grain/restore` route at 437,
  registered next to the backup route and before the static file server.
- `internal/server/database/queries.go`: `AccountGrainTitleExists` 355.
  `RenameGrain` moved to 376 (was 351).
- `internal/browser/main/view.go`: `viewRestoreBackupForm` 440, rendered on the
  grains page (`View`, 85) only when the session has a user.
- `internal/browser/main/message.go`: `RestoreBackupFile` 194,
  `RestoreBackupFile.Update` 668.
- Tests: `internal/server/main/restore_test.go` (558 lines).

Tests added: `TestRestoreRoundTrip`, `TestRestoreRejectsNewerAppVersion`,
`TestRestoreRejectsZipSlip`, `TestRestoreRejectsSymlinkEscape`,
`TestRestoreRejectsSymlinkEscapeRelative`, `TestRestoreUnknownAppId`,
`TestRestoreRejectsMissingAppId`, `TestRestoreRejectsUnreadyApp`,
`TestRestoreDuplicateMetadata`, `TestRestoreMissingMetadata`,
`TestRestoreCleansUpOnFailure`, `TestRestoreTitleGetsRestoredSuffix`,
`TestRestoreSanitisesTitle`, `TestRestoreDropsSetuidBits`,
`TestRestoreRequiresSession`, `TestRestoreRequiresUserRole`,
`TestRestoreRejectsOversizedArchive`, `TestRestoreRejectsOversizedFile`,
`TestNormalizeZipName`, `TestSanitizeRestoreTitle`.

RED was verified by mutating production code and restoring it in the same
command: disabling the `..`/absolute and `pathWithin` checks made
`TestRestoreRejectsZipSlip` return 201; disabling `checkSymlinkTarget` failed
`TestRestoreRejectsSymlinkEscape`; disabling the version comparison made
`TestRestoreRejectsNewerAppVersion` return 201; always returning the plain
title failed `TestRestoreTitleGetsRestoredSuffix`; removing the staging
`defer os.RemoveAll` failed `TestRestoreCleansUpOnFailure`.

Deviations:

1. **Metadata order is not enforced, only uniqueness.** R2 said "the
   first/only `metadata` entry". This implementation reads metadata in a
   separate pass from extraction, so position carries no meaning; it rejects a
   second `metadata` entry and a missing one, which is what the ambiguity risk
   actually requires. `M1-03a` always writes `metadata` first, so round trips
   are unaffected.
2. **The restore target is the newest *ready* package, not just any package.**
   `PackagesByAppId` returns rows whose `ready` flag is false too (an install
   in progress has no files in place yet), so `packageForRestore` walks the
   list in newest-first order and takes the first ready one. If none is ready
   the response is 409 ("installed but not ready yet") rather than a grain that
   cannot start. An older backup restored against a newer installed version is
   an upgrade, which is deliberate.
3. **Unknown app is 409, not 404.** R3 allowed either. The endpoint and the
   request are valid; the server state is missing a prerequisite, which is what
   409 means, and the message tells the user to install the app first.
4. **Title uniqueness is scoped to the caller's keyring.** There is no
   global title constraint, and two accounts may legitimately own grains with
   the same name. Collisions get " (restored)", " (restored 2)", … (the suffix
   is trimmed from the base if the result would exceed `maxGrainTitleLen`).
   An empty or all-control title becomes "Restored grain"; other control
   characters are dropped, newlines/tabs become spaces, and whitespace runs
   collapse.
5. **`metadata.users` is ignored.** Sharing is not restored: the new grain has
   exactly one keyring entry, the caller's, attached by `AddGrain` with an
   empty permission set (the owner holds every permission regardless, and
   `M1-03a` deviation 4 records that roles are not part of the format). A
   later named-grant feature (`M2-04`) can extend this without changing the
   archive.
6. **Size limits are package-level variables.** `maxRestoreArchiveBytes`
   (2 GiB, applied to both the upload body and the sum of extracted bytes),
   `maxRestoreFileBytes` (256 MiB) and `maxRestoreMetadataBytes` (1 MiB) are
   `var`s so tests can shrink them; production never reassigns them. The
   per-file check is enforced on the bytes actually read as well as on the
   header, because `UncompressedSize64` is attacker-controlled. Over-limit
   responses are 413.
7. **The shell uploads with `fetch()`.** A browser form post cannot send a raw
   `application/zip` body, so the grains page's file input hands the `File`
   object to `RestoreBackupFile`, whose command posts it to `/grain/restore`
   and resyncs the grain list on success (or shows the response text as an
   error). The control is hidden for visitors, matching `pkgController.Create`.
8. **Extraction details.** Directory entries are created 0755 regardless of
   the archived mode (R6: do not trust directory modes); regular files keep
   their permission bits minus group/other write, and `Perm()` cannot carry
   setuid/setgid/sticky, so none is ever set. Symlinks are restored only when
   their target is relative and resolves inside the sandbox; absolute or
   escaping targets reject the whole archive with 400. Sockets/FIFOs/devices
   are skipped, duplicate names are rejected (`O_EXCL`), and entries outside
   `var/` (other than `metadata`) are ignored, matching `M1-03a`'s writer.
9. **Staging directory naming.** The extraction staging directory is
   `os.MkdirTemp(grainsDir, ".restore-*")`, i.e. on the same filesystem as the
   final `grainsDir/<id>/sandbox`, so the commit step is a rename, not a copy.
   A crashed process can leave a `.restore-*` directory behind; it is inert
   (no row references it) and the purge loop ignores it.
10. **Manual DoD not run** (no installed dev server in this environment).
    The journeys it names are covered by the router-level tests:
    `TestRestoreRoundTrip` downloads a real backup through the backup handler,
    deletes the grain, restores it, and compares the `var/` bytes and title;
    `TestRestoreRejectsZipSlip` posts a `../` archive and asserts 400 with
    nothing written outside. "Open the restored grain" additionally needs a
    container, which these tests fake or skip elsewhere; the restored row's
    package id and keyring entry (what opening needs) are asserted instead.

Legacy import parity: no schema change, so `import.go`, its tests and the
`M7-05a` parity table are untouched. The new query is a read-only title lookup.

Post-step line-number map for later steps: `server.go` grew by 6 lines after
the backup route (routes below 431 shift +6); `queries.go` grew by 25 lines
before `RenameGrain` (everything from old 351 shifts +25); `view.go` grew by 35
lines before `viewNavLinks` (old 430 is now 465); `message.go` grew by 54 lines
before `ResyncGrains` (old 663 is now 717), and the new
`RestoreBackupFile` type sits at 194. Steps that cite those files "as of" an
older commit stay anchored to that commit.
