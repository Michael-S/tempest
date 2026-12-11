# M6-01 - App market / app index

Milestone: M6 - Advanced/optional platform
Plan item: M6.1
Depends on: M1-06, M1-07, M1-09, M1-10
Blocks: nothing
Size: 4-5 weeks (with M1-10 it is the bulk of the marketplace experience)

## Context

There is no app index. Apps arrive only as uploaded `.spk` files
(`installStream`, `install-app.go`). The plan calls for `index.json` fetching,
featured apps, install-by-URL, signature verification, and an offline mirror.

Sandstorm's index format (`sandstorm-org/market`) is a JSON document listing
app id, name, description, categories, version, package URL, and a base64
signature. The signature chain is: package signature (verified by
`spk.Unpack`) plus the index author's signature over the index.

## Goal

An admin can point Tempest at an index URL (or a local mirror), browse apps,
and install one with a click. Signatures are verified at both levels. In
`OFFLINE_MODE`, only a local index works.

## Requirements

R1. Settings: `APP_INDEX_URL` (default: the Sandstorm-compatible index URL, or
   empty meaning disabled), `APP_INDEX_PUBLIC_KEY` (the index signing key),
   `APP_INDEX_MIRROR_DIR` (optional local mirror).
R2. Index fetch: HTTP GET with a 30s timeout, max 10 MiB, cached on disk at
   `<localstatedir>/sandstorm/index/index.json` with `ETag`/`Last-Modified`
   revalidation. Refresh every 6h; manual "refresh" button.
R3. Verification: Ed25519 signature over the index bytes by
   `APP_INDEX_PUBLIC_KEY`; refuse an unsigned or mismatched index with a clear
   error and keep the cached copy.
R4. Install by URL: `POST /admin/apps/install-url` (admin) and
   `POST /account/apps/install-url` (user, own install) fetch the `.spk`, run it
   through the existing `installStream` path (signature verification is already
   there), and enforce: HTTPS only, max 200 MiB, redirect limit 3, no
   credentials in the URL.
R5. `GET /account/apps/index` returns a normalised list
   `{appId, name, tagline, description, categories, iconUrl, latestVersion,
   installedVersion?, packageUrl}`. Icons are fetched from the index and cached
   at `<localstatedir>/sandstorm/index/icons/<appId>.png` (the index URLs are
   remote; proxying them avoids mixed-content and privacy leaks).
R6. UI: a "Market" tab listing apps with icons, categories, search, and an
   install button; installed apps show "Installed vN" and "Update" (reuses
   `M1-08`).
R7. Offline: if `OFFLINE_MODE` (`M5-07`) is set, the fetch is refused; if
   `APP_INDEX_MIRROR_DIR` is set, the index and icons are read from there.
   Document how to populate the mirror (`rsync` of the index + spks).
R8. Per-user vs global install: reuse `M1-07`'s `global` flag; admins get a
   checkbox.

## Design

```go
type indexApp struct {
    AppID string `json:"appId"`
    Name, Tagline, Description string
    Categories []string
    Version string
    PackageURL string `json:"packageUrl"`
    IconURL string `json:"iconUrl"`
}
type indexDoc struct { Apps []indexApp `json:"apps"`; Signature string `json:"signature"` }
```

## Steps

1. `internal/server/market/` (new): fetch, verify, cache, normalise.
2. `internal/server/main/market.go`: routes.
3. Shell: market tab.
4. `make build`.

## Tests

- `TestIndexSignatureVerified` / `TestIndexBadSignatureKeepsCache`.
- `TestIndexCachedWithETag` (304 handling).
- `TestInstallByURLVerifiesPackageSignature`.
- `TestInstallByURLRejectsHTTP`.
- `TestInstallByURLSizeLimit`.
- `TestOfflineModeUsesMirror`.
- `TestIconProxyCaches`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with a local signed index, browse and install an app; kill the
  network and confirm the cached index still lists apps.

## Pitfalls

- The index signature key is a trust root; if it is configurable in the admin
  UI, an attacker who gets admin can install anything - that is acceptable, but
  log key changes to the audit log.
- Do not fetch icons from the browser directly: it leaks users' IPs to the
  index host and breaks under a strict CSP (`app.go`'s CSP allows `img-src *`,
  but do not rely on it).
- Index `packageUrl` must be HTTPS and should be pinned by the package's own
  signature; the index signature only authenticates the listing, not the
  package bytes.
- Cache invalidation: an index that fails verification must not replace a good
  cache, or a transient attack downgrades the UI.
