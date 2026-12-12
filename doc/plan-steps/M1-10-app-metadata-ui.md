# M1-10 - App metadata in the UI

Milestone: M1 - Grain and app lifecycle
Plan item: M1.10
Depends on: M1-06, M1-07
Blocks: M6-01b
Size: 2-3 days

## Context

`external.Package` carries `manifest @0 :Spk.Manifest` and the shell stores the
raw manifest (`internal/browser/main/message.go:305-309` as of `M1-07`,
`UpsertPackage{ID, Pkg}`). The app list renders only the package id
(`internal/browser/main/view.go`, the Apps focus).

The manifest has everything needed (`capnp/package.capnp`):
`appTitle @7 :Util.LocalizedText`, `appVersion @4`, `appMarketingVersion @6`,
`metadata @8 :Metadata` with `icons` (`appGrid`, `grain`, `market`,
`marketBig`), `website`, `description` (via `Metadata`), and `actions @2`
(`title`, `nounPhrase`, `description`).

Icons are `Util.StaticAsset` - a capability, not bytes
(`capnp/util.capnp`). The shell cannot load a capnp capability directly; it
needs a URL. `Util.StaticAsset` exposes `getUrl()` in Sandstorm's implementation,
which returns an HTTP path served by the platform. Tempest has no static-asset
server for app assets yet (plan 3.5 marks `Util.StaticAsset` as partial).

## Goal

The app list shows each app once (grouped by `appId`), with its icon, title,
marketing version, description, and the installed version, and offers the
manifest's actions when creating a grain. No raw package ids.

## Requirements

R1. Group packages by `appId` in the shell model:
   `map[string][]external.Package` or `Apps map[AppID]AppInfo` with
   `AppInfo{Title, MarketingVersion, Description, IconURL, InstalledVersions}`.
   Packages with an empty `appId` (legacy, `M1-06`) group by package id and are
   labelled "unknown app".
R2. Server-side icon serving: add
   `GET /app-icon/{appId}/{size}` on the root host, returning the manifest's
   `metadata.icons.appGrid` (or `market`) bytes. This requires reading the icon
   out of the package's `sandstorm-manifest`... **it is not in the manifest**:
   `Util.StaticAsset` in the manifest refers to a path inside the package.
   Check `capnp/package.capnp` `Metadata.icons` - each `Icon` is a
   `Util.StaticAsset` with a `path` (the `StaticAsset` struct has `path` and
   optional `mimeType`). Read that file from `config.PackagesDir/<pkgID>/` and
   serve it with a strict `Content-Type` and `Cache-Control: public, max-age=86400`.
   Reject paths that escape the package dir.
R3. The shell requests the icon URL for the highest installed version of each
   app; if the fetch 404s, render a placeholder.
R4. Creating a grain shows the manifest's actions: a dropdown of
   `Action.title` + `nounPhrase` (`"New spreadsheet"` etc.), defaulting to
   action 0. `pkgController.Create` already takes `actionIndex` (as of `M1-07`
   `external-api.go:386-395`; `M1-07` added six lines to `Create`, so older
   anchors are no longer current, and after `M1-09` the method is at
   `external-api.go:488-582`); pass the
   selected index.
R5. Localised text: use `LocalizedText.defaultText` for now; full i18n is
   `M7-03`. Add a helper `localizedText(lt) string` in the shell rather than
   sprinkling `DefaultText()`.
R6. The app list must not break for packages whose manifest fails to parse -
   skip with a warning row.

## Design

Icon endpoint:

```go
r.Host(root).Path("/app-icon/{appId}/{size}").
    HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
        pkgID := newestPackageForApp(vars["appId"])   // DB
        path := iconPathFromManifest(pkgID, vars["size"])
        // path is validated to be inside config.PackagesDir/<pkgID>
        http.ServeFile(w, req, path)
    })
```

`iconPathFromManifest`: parse `sandstorm-manifest`, read
`metadata.icons.<size>` -> `StaticAsset.path`, `filepath.Join` and verify
`filepath.Rel(pkgDir, full)` does not start with `..`.

## Steps

1. `internal/server/main/icons.go` (new): path resolution + route.
2. `internal/browser/main/model.go`: `Apps` map + `AppInfo`.
3. `internal/browser/main/message.go`: build `Apps` on `UpsertPackage`/sync;
   drop the flat `Packages` map (or keep it internally).
4. `internal/browser/main/view.go`: app cards with icon, title, versions,
   description, actions dropdown.
5. `make build`.

## Tests

- `TestAppIconServesManifestAsset`: fixture package with an icon file -> 200,
  correct content type, bytes match.
- `TestAppIconRejectsTraversal`: manifest path `../../etc/passwd` -> 404, never
  reads outside.
- `TestAppIconUnknownApp`: 404.
- `TestGroupPackagesByAppID`: two versions of one app -> one entry with both
  versions and the newest icon.

The shell grouping logic should live in a pure function in
`internal/browser/main` that can be compiled for `GOOS=js` only - it cannot be
unit-tested by `go test`. Keep it trivial and verify via `make build` plus a
manual check.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: install two versions of test-app; the Apps page shows one card with
  the icon and both versions; the create button offers the manifest's action.

## Pitfalls

- `Util.StaticAsset` field names: check `capnp/util.capnp` before writing the
  accessor; Sandstorm's `StaticAsset` has `path` and `mimeType` in some versions
  and is an interface in others. Tempest's copy is authoritative - read it.
- Do not serve arbitrary files from the package directory: only the exact icon
  path from the manifest, after `filepath.Clean` + prefix check.
- `appId` strings are attacker-controlled (from a signature, so not arbitrary,
  but treat as opaque): use them only as DB keys, never as filesystem paths.
- The shell's `Packages` map is keyed by package id and used by
  `message.go:336-397` (`SpawnGrain`, as of `M1-07`; `:438-499` after
  `M1-09`); changing its shape
  ripples. Add `Apps` alongside, then migrate the view, then delete the old
  map in a follow-up commit if unused.
