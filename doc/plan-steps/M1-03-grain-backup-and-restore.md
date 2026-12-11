# M1-03 - Grain backup download and restore

Milestone: M1 - Grain and app lifecycle
Plan item: M1.3
Depends on: M1-06 (needs `appId`/`appVersion` for metadata), M1-02
Blocks: M1-08 (update backs up first), M7-01
Size: 3-4 days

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
`var/` tree, owner-only. `POST /grain/restore` accepts such a zip and creates a
new grain, refusing incompatible app versions with a clear error.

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
   (use `dropGrainRuntime` from `M1-02`), or accept a torn snapshot. Choose
   "stop, snapshot, leave stopped" and document it - the next request respawns
   the grain. Do **not** snapshot while the app writes.
R6. `POST /grain/restore` (multipart or raw body; raw `application/zip` is
   simpler) reads the zip, validates `metadata`, then:
   - finds an installed package with `appId` equal to `metadata.appId`
   - if `metadata.appVersion` is greater than the installed `appVersion`, reject
     with 409 and a message naming both versions
   - creates a new grain id, a new `grains` row with the metadata title
     (suffixed " (restored)" if a grain with that title exists), copies `var/`
     into the new sandbox dir, attaches the owner's keyring entry
   - returns the new grain id (JSON `{"id": "..."}`)
R7. Zip-slip protection: reject any entry whose cleaned name escapes the target
   (`..`, absolute paths, backslashes). Reject entries over a configurable size
   limit (default 2 GiB total, 256 MiB per file) to avoid zip bombs.
R8. Import/restore must set file modes from the zip but never setuid/setgid
   bits, and never create symlinks pointing outside the tree.
R9. `Makefile`/README: document the two endpoints in `M5-08`; here just keep
   them discoverable in code comments.

## Design

Writer:

```go
zw := zip.NewWriter(w)
mw, _ := zw.CreateHeader(&zip.FileHeader{Name: "metadata", Method: zip.Store, Modified: time.Now()})
mw.Write(metaBytes)          // capnp.Canonicalize + single segment
filepath.WalkDir(sandboxDir, func(p string, d fs.DirEntry, err error) error {
    rel, _ := filepath.Rel(sandboxDir, p)
    if rel == "." { return nil }
    hdr := &zip.FileHeader{Name: "var/" + filepath.ToSlash(rel), Modified: info.ModTime()}
    hdr.SetMode(info.Mode())
    ...
})
return zw.Close()
```

`grain.GrainInfo` is written with `capnp.Canonicalize` then
`packed.Pack` (same convention as `encodeCapnp` in `queries.go:448-455`) or raw
`seg.Data()`. Pick one and document it in the code: the restore path is the
only reader, but Sandstorm compatibility is a stated goal, and Sandstorm writes
a raw (unpacked) canonical message. Use raw canonical, no packing.

Restore:

```go
zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))  // or stream to temp file
for _, f := range zr.File {
    name := filepath.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
    if strings.HasPrefix(name, "..") || filepath.IsAbs(name) { return errZipSlip }
    ...
}
```

Streaming a large upload: write to a temp file under `config.TempDir`, then
`zip.OpenReader`. Do not `io.ReadAll` the request body.

## Steps

1. `internal/server/main/backup.go` (new): `writeGrainBackup`, `readGrainBackup`,
   metadata encode/decode, title sanitising.
2. `internal/server/main/server.go`: two routes on the root host, before the
   static file server.
3. `internal/browser/main/view.go` + `message.go`: a "Download backup" link
   (`<a href>` on the root origin, so the browser handles the download) and an
   upload form on the grains page.
4. Tests.

## Tests

- `TestBackupZipLayout`: create a grain with files in `sandbox/`, download,
  open the zip, assert `metadata` parses as `GrainInfo` with the right title and
  that `var/<file>` bytes match.
- `TestBackupStopsContainer`: fake container is killed before the walk.
- `TestBackupRequiresOwner`: viewer gets 403.
- `TestRestoreRoundTrip`: backup -> delete grain -> restore -> new grain has the
  same `var/` contents and title.
- `TestRestoreRejectsNewerAppVersion`: metadata appVersion 5, installed 4 -> 409.
- `TestRestoreRejectsZipSlip`: entry `../../etc/passwd` -> 400, nothing written
  outside.
- `TestRestoreRejectsSymlinkEscape`.
- `TestRestoreUnknownAppId`: 404/409 with a clear message.

## Legacy import parity

No schema change in this step. The importer does not need to produce backups.
Record in `M7-05` that Sandstorm grain backups restore into Tempest (same
`metadata` format) and add a fixture test there once `appId` is populated.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: download a grain backup, `unzip -l` it, restore it through the UI, open
  the restored grain, confirm data is present.

## Pitfalls

- `c/sandbox-launcher.c` bind-mounts `<grain>/sandbox` at `/var`. The zip must
  contain the *contents* of `sandbox`, under `var/`, not the directory
  `sandbox` itself, or Sandstorm-compatible restores break.
- File modes: the sandbox runs as the server's uid, so 0644/0755 is enough. Do
  not preserve group/other write bits.
- `zip.Writer` writes to `w` directly; if the client disconnects mid-stream you
  get a write error, not a panic. Log at debug and return.
- Do not include `metadata` in the walk (it is not on disk) and do not include
  the grain id in `metadata` - Sandstorm's format does not have it; the new id
  is assigned at restore.
- The title is attacker-controlled from a zip: sanitise before putting it in
  `Content-Disposition` and before storing it in the DB.
