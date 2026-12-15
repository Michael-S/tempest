# M6-01a - App index backend

Milestone: M6 - Advanced/optional platform
Plan item: M6.1 (part a of two; part b is `M6-01b`)
Depends on: M1-06 (appId/version)
Blocks: M6-01b
Size: 1-2 weeks

## Context

There is no app index. Apps arrive only as uploaded `.spk` files
(`installStream`, `install-app.go`). Sandstorm's index format
(`sandstorm-org/market`) is a JSON document listing app id, name, description,
categories, version, package URL, and a base64 signature. The signature chain
is: package signature (verified by `spk.Unpack`) plus the index author's
signature over the index.

This part builds fetching, verification, caching, and the read API. Install-by-
URL and the Market UI are `M6-01b`.

## Goal

Tempest can point at an index URL or a local mirror, verify it, cache it, and
serve a normalised app list with proxied icons. No browser UI yet.

## Requirements

R1. Settings (through `M3-07a`'s store): `APP_INDEX_URL` (default: the
   Sandstorm-compatible index URL, or empty meaning disabled),
   `APP_INDEX_PUBLIC_KEY` (the index signing key),
   `APP_INDEX_MIRROR_DIR` (optional local mirror).
R2. Index fetch: HTTP GET with a 30s timeout, max 10 MiB, cached on disk at
   `<localstatedir>/sandstorm/index/index.json` with `ETag`/`Last-Modified`
   revalidation. Refresh every 6h; expose a manual refresh entry point for
   `M6-01b`'s button.
R3. Verification: Ed25519 signature over the index bytes by
   `APP_INDEX_PUBLIC_KEY`; refuse an unsigned or mismatched index with a clear
   error and keep the cached copy.
R4. `GET /account/apps/index` returns a normalised list
   `{appId, name, tagline, description, categories, iconUrl, latestVersion,
   installedVersion?, packageUrl}`. Icons are fetched from the index and cached
   at `<localstatedir>/sandstorm/index/icons/<appId>.png` (the index URLs are
   remote; proxying them avoids mixed-content and privacy leaks).
R5. Offline: if `OFFLINE_MODE` (`M5-07`) is set, the fetch is refused; if
   `APP_INDEX_MIRROR_DIR` is set, the index and icons are read from there.
   Document how to populate the mirror (`rsync` of the index + spks).
   `M5-07` deferred this gate and its `TestOfflineModeBlocksIndexFetch` test to
   this step because the market package did not exist yet; read the setting
   through `settings.Source` (`GetBool("OFFLINE_MODE")`), which `M5-07`
   exposes on the server (`server.offlineModeEnabled`).
R6. Log index signing-key changes to the audit log (`M3-07b`'s table) when the
   key setting changes.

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

`internal/server/market/` owns fetch/verify/cache/normalise; `main/market.go`
owns the HTTP route. Verification happens before the cache is replaced, so a bad
index never downgrades a good one.

## Steps

1. `internal/server/market/` (new): fetch, verify, cache, normalise, icon proxy.
2. `internal/server/main/market.go`: `GET /account/apps/index`, refresh entry
   point.
3. Tests.
4. `make build`.

## Tests

- `TestIndexSignatureVerified` / `TestIndexBadSignatureKeepsCache`.
- `TestIndexCachedWithETag` (304 handling).
- `TestIndexRejectsOversize`.
- `TestOfflineModeBlocksIndexFetch` (deferred from `M5-07`).
- `TestOfflineModeUsesMirror`.
- `TestOfflineModeWithoutMirrorFails`.
- `TestIconProxyCaches`.
- `TestIndexKeyChangeAudited`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: point at a local signed index, `curl /account/apps/index`, kill the
  network, and confirm the cached list still serves.

## Pitfalls

- The index signature key is a trust root; if it is configurable in the admin
  UI, an attacker who gets admin can install anything - that is acceptable, but
  log key changes.
- Do not fetch icons from the browser directly: it leaks users' IPs to the
  index host and breaks under a strict CSP. Proxy and cache them.
- Index `packageUrl` must be HTTPS and is only authenticated by the package's
  own signature; the index signature authenticates the listing, not the bytes.
- Cache invalidation: an index that fails verification must not replace a good
  cache.
