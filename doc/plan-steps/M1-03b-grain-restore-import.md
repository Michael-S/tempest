# M1-03b - Grain restore from a backup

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
   capnp, no packing), have a non-empty `appId`, and be the first/only
   `metadata` entry. Reject duplicates and missing metadata with 400.
R3. Find an installed package with `appId` equal to `metadata.appId`; 404/409
   with a clear message if none. If `metadata.appVersion` is greater than the
   installed `appVersion`, reject with 409 naming both versions.
R4. Create a new grain id, a new `grains` row with the metadata title (suffixed
   " (restored)" if a grain with that title already exists), copy `var/` into
   the new sandbox dir, and attach the owner's keyring entry with the caller's
   permissions. Return `{"id": "..."}` (201).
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
