# M1-03a - Grain backup download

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

`appId`/`appVersion` do not exist in the `packages` table until `M1-06`.
If you implement in plan order, write empty strings for now and fill them after
`M1-06`; the code should read them from the DB, so it needs no rewrite - only
the data improves.

## Goal

`GET /grain/<id>/backup` streams a zip containing `metadata` and the grain's
`var/` tree, owner-only. The format is exactly what `M1-03b` (and Sandstorm)
reads back; the restore endpoint is not part of this step.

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
Record in `M7-05` that Sandstorm grain backups restore into Tempest (same
`metadata` format) and add a fixture test there once `appId` is populated.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: download a grain backup and `unzip -l` it; `metadata` is at the root
  and `var/` contains the sandbox contents.

## Pitfalls

- `c/sandbox-launcher.c` bind-mounts `<grain>/sandbox` at `/var`. The zip must
  contain the *contents* of `sandbox`, under `var/`, not the directory
  `sandbox` itself, or Sandstorm-compatible restores break.
- File modes: the sandbox runs as the server's uid, so 0644/0755 is enough. Do
  not preserve group/other write bits.
- `zip.Writer` writes to `w` directly; if the client disconnects mid-stream you
  get a write error, not a panic. Log at debug and return.
- Do not include `metadata` in the walk (it is not on disk).
- Stopping the grain is a visible side effect; say so in the UI/response
  comment and log at debug.
