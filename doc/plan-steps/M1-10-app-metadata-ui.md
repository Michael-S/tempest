# M1-10 - App metadata in the UI

Milestone: M1 - Grain and app lifecycle
Plan item: M1.10
Depends on: M1-06, M1-07
Blocks: M6-01b
Size: 2-3 days
Status: implemented (2026-12-12); see Implementation notes.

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

## Implementation notes

Implemented 2026-12-12 on `step/M1-10-app-metadata-ui`; merged to `main`. No
database schema change, so the legacy-import parity rules do not apply; the
packages AppID column already existed (`M1-06`).

### Post-step line map

- `capnp/external.capnp`: `Package.appId @2 :Text` at `:88`. Ordinals 0 and 1
  were the manifest and controller; the next step that adds a `Package` field
  must use `@3`. `make build` regenerates `capnp/external/external.capnp.go`
  (gitignored).
- `internal/common/appinfo/appinfo.go` (new): `Group` at `:84`, `localized`
  at `:207`, `Icon` at `:224`; the `Icon*` context constants are at the top.
- `internal/server/main/icons.go` (new): `handleAppIcon` at `:21`,
  `appIcon` at `:42`. The route is registered in `server.go` at `:445`, before
  the static-file fallback.
- `internal/server/main/external-api.go`: `ListPackages` sets `appId` at
  `:477`.
- `internal/server/main/install-app.go`: `GetPackage` sets `appId` at `:187`.
- `internal/browser/main/apps.go` (new): `refreshApps` at `:14`.
- `internal/browser/main/model.go`: `Model.Apps`, `AppWarnings`, `AppAction`
  at `:32-44`; `AppAction` initialised at `:369`.
- `internal/browser/main/message.go`: `EditAppAction` at `:54-60`; the
  package messages call `refreshApps` in `UpsertPackage` (`:397-402`),
  `RemovePackage` (`:404-411`), `ClearPackages` (`:413-421`),
  `EditAppAction` (`:423-426`), and `PackageUninstalled` (`:475-483`).
- `internal/browser/main/view.go`: `viewApps` at `:638`;
  `appActionLabel` at `:836`.
- `internal/server/embed/style.css`: the `.app-card*`/`.app-icon*` block is
  appended at the end of the file.

### Tests added

- `internal/server/main/icons_test.go`: `TestAppIconServesManifestAsset`,
  `TestAppIconUsesNewestVersion`, `TestAppIconLegacyPackageID`,
  `TestAppIconUnknownApp`, `TestAppIconUnknownSize`,
  `TestAppIconRejectsTraversal`, `TestAppIconRequiresSession`,
  `TestAppIconPrivatePackageHidden`, `TestAppIconNoIcon`.
- `internal/common/appinfo/appinfo_test.go`: `TestGroupPackagesByAppID`,
  `TestGroupLegacyPackagesStaySeparate`, `TestGroupSkipsBrokenManifest`,
  `TestIconSVG`, `TestIconGrainFallsBackToAppGrid`,
  `TestIconPNGPrefersHiDPI`, `TestIconUnknownContext`, `TestIconMissing`.

### Deviations

1. **R1 needed one schema append.** The shell cannot group by `appId` because
   `external.Package` carried only the manifest and controller. `appId @2` was
   appended and is set by both `ListPackages` and `installPackage`. Empty means
   legacy (`M1-06`), which groups by package id exactly as R1 asks.
2. **R2's premise does not match Tempest's schema.** `capnp/package.capnp`
   defines `Metadata.Icon` as a union of embedded `svg :Text` and `png` bytes,
   not `Util.StaticAsset` with a `path` (the Apache-licensed schema Tempest
   copied differs from some Sandstorm versions). `/app-icon/{appId}/{size}`
   therefore serves manifest bytes; there is no package file to read and no
   path to validate. "Size" is a context allowlist (`appGrid`, `grain`,
   `market`, `marketBig`) with Sandstorm's fallbacks (`grain`/`market` ->
   `appGrid`, `marketBig` -> `market` -> `appGrid`). The traversal test remains
   in spirit: encoded traversal is cleaned/rejected by the router and unknown
   contexts 404.
3. **Icons are per-user.** The endpoint resolves the caller from the session
   cookie and serves only a package `packageAccessibleTo` admits; an anonymous
   request gets 404. `CredentialAccountID` (read-only) is used, not
   `CredentialAccount`, so an icon fetch can never create an account (the
   `M2-05` concern). A legacy package is looked up by package id when the appId
   lookup misses.
4. **Grouping lives in `internal/common/appinfo`, not `internal/browser/main`.**
   The step expected the pure function in the wasm package, which
   `./scripts/run-tests.sh` cannot test. `appinfo` is host-buildable, so
   `TestGroupPackagesByAppID` (and the icon selection tests) run in CI; the
   shell's `refreshApps` is a thin adapter.
5. **R4 is a dropdown plus one button, per app.** The old per-action `<a>`
   links are replaced by a `<select>` of `Action.title` (falling back to
   `New <nounPhrase>`) and a "Create new grain" button that calls `Create` with
   the selected index on the newest installed package. `Model.AppAction` keeps
   the selection per app and clamps it when an update changes the action list.
6. **R3's placeholder is client-side.** The `<img>` has an inline `onerror`
   that swaps in the `.app-icon--missing` placeholder, so a 404 (no icon, or a
   package uninstalled in another tab) does not show a broken-image glyph.
   The URL keeps the `appId` shape R2 specifies, which means a changed icon is
   cached for the 24h `Cache-Control`; a size/version query can be added later
   if that matters.
7. **The manual DoD was not run.** It needs a privileged `make dev`, a real
   browser, and `make test-app` installs. The automated tests cover the icon
   endpoint end-to-end through the router (including 200/404, content type,
   cache headers, newest-version choice, per-user visibility) and the grouping
   logic; `make build` type-checks the wasm shell. The one visual claim not
   machine-verified is the card layout itself.

### Behaviour notes for later steps

- Any future construction of `external.Package` must set `appId`; otherwise the
  shell groups that package as legacy ("unknown app") even if it has an appId
  in the database.
- `appinfo.Group` skips a package whose manifest is missing or whose title
  cannot be decoded and returns a warning string; the shell renders warnings as
  `.app-warning` rows rather than failing the page (R6).
- Uninstall remains per installed version, and `Model.PackageErrors` stays
  keyed by package id. The card shows one uninstall button per version with a
  version-specific label.
- The Apps page reads only `Model.Apps`; do not iterate `Model.Packages` in the
  view again. `refreshApps` is the single place that derives presentation data.
