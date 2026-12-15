# M1-03a - Grain backup download

Status: implemented (2026-12-12); see Implementation notes.

Milestone: M1 - Grain and app lifecycle
Plan item: M1.3 (part a of two; part b is `M1-03b`)
Depends on: M1-06 (needs `appId`/`appVersion` for metadata), M1-02a
Blocks: M1-03b, M1-08, M7-01a
Size: 2 days

## Context

Grain storage is `config.GrainsDir + "/" + grainID + "/sandbox"` (created in
`pkgController.Create`, `external-api.go:364-368`; the launcher bind-mounts it
at `/var`, `c/sandbox-launcher.c:244-246`). Nothing reads or writes it from Go
except that mkdir.

The schema already defines the backup metadata format:
`grain.GrainInfo` (`capnp/grain.capnp:711+`) with `appId`, `appVersion`,
`title`, `ownerIdentityId`, `users`. Sandstorm writes a `metadata` file at the
zip root next to a `var/` tree.

`appId`/`appVersion` did not exist in the `packages` table when this step was
implemented. The code read them from the DB already, so `M1-06` only improved
the data: `encodeGrainBackupMetadata` now writes the package row's real
`appId`/`appVersion` (see the Implementation notes, deviation 3).

## Goal

`GET /grain/<id>/backup` streams a zip containing `metadata` and the grain's
`var/` tree, owner-only. The format is what `M1-03b` reads back; it is
Tempest-native (`var/` and unframed canonical metadata), not the layout
Sandstorm's own backup tool emits — see Implementation notes, deviation 1.
The restore endpoint is not part of this step; `M1-03b` implements it against
this format.

## Requirements

R1. Route on the root host: `GET /grain/{id}/backup`, authenticated by the user
   session cookie (`session.ReadCookie` with `UserSession`). Authorise owner or
   admin. 404 for unknown grain, 403 for non-owner, 410 for trashed.
R2. Response: `Content-Type: application/zip`,
   `Content-Disposition: attachment; filename="<title>.zip"` (sanitise the
   title: keep `[A-Za-z0-9 ._-]`, replace others with `_`, cap at 80 chars).
   Stream with `archive/zip` over `http.ResponseWriter`; do not buffer the whole
   archive in memory. Set `Content-Length` only if you can compute it; otherwise
   use chunked encoding.
R3. Zip layout: `metadata` (canonicalised capnp `grain.GrainInfo`, uncompressed)
   and `var/...` mirroring the sandbox directory. Directory entries for empty
   dirs. Skip sockets/FIFOs/devices (there should be none, but do not crash).
R4. `metadata.users` lists the grain's keyring entries (account ids + login
   credentials' scoped ids) so a restore can rebuild sharing where possible.
   Keep it simple: account id and role string; do not include secrets.
R5. Backup must be consistent with a running grain: stop the container first
   (use `dropGrainRuntime` from `M1-02a`; since `M1-02b` it returns the removed
   container and a found flag, so `Wait()` for it before snapshotting), then
   snapshot. Choose "stop,
   snapshot, leave stopped" and document it - the next request respawns the
   grain. Do **not** snapshot while the app writes.
R6. Never include the grain id in `metadata`; Sandstorm's format does not have
   it (the new id is assigned on restore).

## Design

```go
zw := zip.NewWriter(w)
mw, _ := zw.CreateHeader(&zip.FileHeader{Name: "metadata", Method: zip.Store, Modified: time.Now()})
mw.Write(metaBytes) // capnp.Canonicalize + single segment, raw (unpacked)
filepath.WalkDir(sandboxDir, func(p string, d fs.DirEntry, err error) error {
    rel, _ := filepath.Rel(sandboxDir, p)
    if rel == "." { return nil }
    hdr := &zip.FileHeader{Name: "var/" + filepath.ToSlash(rel), Modified: info.ModTime()}
    hdr.SetMode(info.Mode())
    ...
})
return zw.Close()
```

`grain.GrainInfo` is written with `capnp.Canonicalize` and raw `seg.Data()` (no
`packed.Pack`): the restore path is the only reader, but Sandstorm compatibility
is a stated goal and Sandstorm writes a raw canonical message. Document this in
the code.

## Steps

1. `internal/server/main/backup.go` (new): `writeGrainBackup`, metadata
   encode, title sanitising, sandbox walk.
2. `internal/server/main/server.go`: the `GET` route on the root host, before
   the static file server.
3. `internal/browser/main/view.go` + `message.go`: a "Download backup" link
   (`<a href>` on the root origin, so the browser handles the download).
4. Tests.
5. `make build`.

## Tests

- `TestBackupZipLayout`: create a grain with files in `sandbox/`, download,
  open the zip, assert `metadata` parses as `GrainInfo` with the right title and
  that `var/<file>` bytes match.
- `TestBackupStopsContainer`: fake container is killed before the walk.
- `TestBackupRequiresOwner`: viewer gets 403.
- `TestBackupSanitisesTitle`: a title with quotes/newlines does not break the
  `Content-Disposition` header.

## Legacy import parity

No schema change in this step. The importer does not need to produce backups.
Do **not** record Sandstorm backup compatibility in `M7-05`: Sandstorm's
backup tool writes `data/` entries and a framed metadata message, while this
step (and `M1-03b`) define Tempest's own `var/` + unframed format. Restoring
metadata is implemented by `M1-03b` for Tempest archives only; it is not an
import-parity item.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: download a grain backup and `unzip -l` it; `metadata` is at the root
  and `var/` contains the sandbox contents.

## Pitfalls

- `c/sandbox-launcher.c` bind-mounts `<grain>/sandbox` at `/var`. The zip must
  contain the *contents* of `sandbox`, under `var/`, not the directory
  `sandbox` itself, or `M1-03b`'s restores break. (`var/` is Tempest's
  convention; Sandstorm's own backups use `data/` — see Implementation notes,
  deviation 1.)
- File modes: the sandbox runs as the server's uid, so 0644/0755 is enough. Do
  not preserve group/other write bits.
- `zip.Writer` writes to `w` directly; if the client disconnects mid-stream you
  get a write error, not a panic. Log at debug and return.
- Do not include `metadata` in the walk (it is not on disk).
- Stopping the grain is a visible side effect; say so in the UI/response
  comment and log at debug.

## Implementation notes

Implemented 2026-12-12 (commit `e220344`). Context line numbers above describe
the tree before the step.

Code:

- `internal/server/main/backup.go` (new, 383 lines): `handleGrainBackup` 32,
  `authorizeGrainBackup` 85, `encodeGrainBackupMetadata` 174,
  `backupCredentialID` 245, `backupFilename` 253, `writeGrainBackup` 279,
  `addSandboxToZip` 300. `M1-08` added `writeGrainBackupToFile` (298, after
  `writeGrainBackup`) for the automatic pre-update backup; the download path
  is unchanged. `M5-04` moved the sandbox walk itself into
  `internal/server/backup.WalkTree` so the whole-server archive shares it;
  `addSandboxToZip` is now a thin zip adapter over that walk.
- `internal/server/main/server.go`: `GET /grain/{id}/backup` route at 431,
  registered before the static file server.
- `internal/server/database/queries.go`: `CredentialAccountID` 775,
  `GrainKeyringAccountIDs` 794, `LoginCredentials` 829.
- `internal/browser/main/view.go`: `viewDownloadBackupItem` 454, added to
  `viewOpenGrainMenu`; the link's `title` says the grain stops while it is
  copied.
- Tests: `internal/server/main/backup_test.go` (351 lines).

Tests added: `TestBackupZipLayout`, `TestBackupListsSharedAccounts`,
`TestBackupStopsContainer`, `TestBackupRequiresOwner`, `TestBackupAllowsAdmin`,
`TestBackupTrashedIsGone`, `TestBackupUnknownGrainIsNotFound`,
`TestBackupRequiresSession`, `TestBackupSanitisesTitle`, `TestBackupFilename`.
All four named tests from the step exist; the rest are extras (admin access,
401/404/410, shared-account metadata, filename unit). RED was verified by
keeping the container cached (`TestBackupStopsContainer` failed) and by
weakening the role check (`TestBackupRequiresOwner` got 200).

Deviations:

1. **`var/` is Tempest's layout, not Sandstorm's.** The step called the
   archive "exactly what Sandstorm reads back", but Sandstorm's
   `src/sandstorm/backup.c++` binds `<grain>/sandbox` at `.../data` and zips
   `data/*`; it never produces `var/`. This step keeps `var/` because R3, the
   Pitfalls, and `M1-03b` are written against it. Consequence: a Sandstorm
   grain backup is **not** directly restorable in Tempest, and vice versa.
   `M1-03b` keeps it that way: it reads only `var/` and an unframed metadata
   message, so a Sandstorm archive fails at metadata decoding (its message is
   framed) and its `data/` entries would be ignored. Accepting both prefixes
   on the restore side remains possible without changing this archive.
2. **Metadata is unframed raw canonical capnp.** `capnp.Canonicalize` returns
   `seg.Data()`, so `metadata` is one segment with no stream header and is read
   with `&capnp.Message{Arena: capnp.SingleSegment(data)}` (what `M1-03b` must
   do), not with `capnp.Unmarshal`. Sandstorm's own backup writes
   `capnp::writeMessage`, i.e. a framed message, so this is also not upgraded
   to a Sandstorm-compatible file. The step's Design and `M1-03b` R2 specify
   the unframed form; keep it.
3. **`appId` was empty; `appVersion` was already real — closed by `M1-06`.**
   When this step landed there was no `packages.appId` column, so
   `encodeGrainBackupMetadata` wrote `""` and read `appVersion` from the
   stored manifest. `M1-06` added the columns and replaced both with the
   package row's `AppID`/`AppVersion`; `TestBackupZipLayout` now asserts
   `app123` instead of `""`.
4. **`metadata.users` has no role field.** R4 asked for "account id and role
   string", but `grain.GrainInfo.User` only has `identityId`, `credentialIds`
   and `profile`, and adding a field would change a shared schema for a
   Tempest-only concept. Each user records `identityId` = account id,
   `credentialIds` = `"<type>:<scopedId>"` for login credentials only (the
   type is needed to look the credential up again on restore), and the
   account profile. Roles are not restored through metadata: `M1-03b` makes
   the restoring caller the sole owner and does not recreate sharing.
5. **Authorization uses a new read-only query.** `CredentialAccount` creates
   an account for an unknown credential, which is wrong for a `GET`; added
   `database.Tx.CredentialAccountID` (returns `""` when absent). A valid
   cookie whose credential has no account gets 403 instead of minting a
   visitor. Admins pass via `CredentialRole`; a grant on a shared grain is
   intentionally not enough to export the owner's data.
6. **Database reads happen before the container is stopped.** One read
   transaction (always rolled back) resolves account, owner, metadata and the
   user list; only then is `dropGrainRuntime` called and waited on. This keeps
   the SQLite read lock off the stop/wait and the archive walk.
7. **Symlinks are stored, not followed** (`zip -y` semantics); sockets,
   FIFOs and device nodes are skipped. Group/other write bits are masked off
   (`perm &^ 0022`); the remaining permission bits are kept.
8. **Known race:** another request can start the grain again between the
   `Wait` and the walk, because the grain UI is served on another host and
   does not consult the backup path. The archive is consistent only if nobody
   opens the grain during the walk. Closing this needs a per-grain backup
   latch checked in `getWebSession`, which is out of scope for this step.

Legacy import parity: no schema change, so `import.go`, its tests, and the
`M7-05a` parity table are untouched. The note above about Sandstorm backups
restoring into Tempest is corrected by deviation 1: metadata matches the
schema, but the archive layout and metadata framing differ.

Manual DoD not run (no installed dev server in this environment). The zip
layout and metadata are asserted end-to-end by `TestBackupZipLayout` and
`TestBackupListsSharedAccounts` (open the archive with `archive/zip`, parse
`metadata`, compare `var/` bytes), and `make build` type-checks the wasm shell
including the new download link.
