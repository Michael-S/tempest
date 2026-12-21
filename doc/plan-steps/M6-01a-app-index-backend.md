# M6-01a - App index backend

Status: implemented (see Implementation notes)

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

## Implementation notes

Implemented on branch `step/M6-01a-app-index-backend` (commit `M6-01a: signed
app-index backend, cache, icon proxy, offline mirror`), merged into `main`. No
database table or column changed: the three new settings live in
`capnp/settings.capnp` (generated schema defaults, not SQLite), so the legacy
importer needs no mapping and the `M7-05a` parity table is unchanged.

Design questions (index format, signature delivery/scope, HTTP surface,
default URL, public-key display) were put to the user with `clarify`; the call
timed out with no answer, so the recommended options were taken. Deviations
and decisions:

1. **Index document shape.** `internal/server/market` parses the step's Design
   shape: `{"apps":[{"appId","name","tagline","description","categories",
   "version","packageUrl","iconUrl"}],"signature":"..."}`. It does not accept
   the real `app-index.sandstorm.io/apps/index.json` field aliases
   (`shortDescription`, `packageId`, `imageId`): that document is unsigned and
   carries no package/icon URLs, so it cannot satisfy R3 anyway. Every app's
   `packageUrl` must be an `https` URL and app ids are restricted to
   `[A-Za-z0-9_-]` (they become icon filenames); duplicate/empty ids are
   refused. `APP_INDEX_URL` itself accepts `http` or `https` (tests use a local
   `httptest` server).
2. **Signature encoding and signed bytes.** The signature is the inline
   `"signature"` member and must be the last member; the signed bytes are the
   JSON object up to that member minus the separating comma, closed by `}`
   (the same convention as `M5-05a`'s release manifests). `update`'s
   `SplitInlineSignature` and `DecodeSignature` were exported and reused along
   with `update.ParsePublicKey`; base64, hex and raw 64-byte signatures are
   accepted. An unsigned index is refused. Verification happens before parsing
   or replacing the cache.
3. **HTTP surface (not named by the step).** `GET /account/apps/index`,
   `GET /account/apps/index/icon/{appId}` and `POST /account/apps/index/refresh`
   all require a live user session (`requireSession`, 401 otherwise; a guest
   session counts as a session). The list response is `{"apps":[...]}` with
   each entry shaped as R4 specifies; `iconUrl` is always the local proxy path
   `/account/apps/index/icon/{appId}`, never the index host. `latestVersion`
   is the index's `version` string; `installedVersion` is the decimal string
   of the highest installed `appVersion` among the caller's visible packages
   (own + global) and is omitted when the app is not installed. A manual
   refresh error returns 502/503 JSON and leaves the cached copy serving. The
   refresh route is the entry point `M6-01b` calls (`M6-01b` is implemented).
4. **Default `APP_INDEX_URL` is empty (disabled).** No default signing key can
   verify a remote index, so an unconfigured server reports "app index is not
   configured" until both URL and key are set. All three settings are
   live-read; none is restart-required.
5. **`APP_INDEX_PUBLIC_KEY` is displayed, not write-only.** It ends in `_KEY`,
   so `logging.IsSecret` now exempts names ending in `_PUBLIC_KEY`. The key is a
   public trust root, not a credential, and `/admin/settings` shows/edits it
   normally. R6 is honoured by a dedicated `index.key` audit row (old/new
   key fingerprints, `market.KeyFingerprint` = first 8 bytes of sha256 in hex)
   written alongside the existing `setting.update` row when the setting
   changes through the admin page. Environment-only changes are not audited.
6. **Cache and loop.** Cache lives under `config.IndexDir`
   (`<localstatedir>/sandstorm/index`): `index.json`, `index.meta.json`
   (ETag/Last-Modified/FetchedAt) and `icons/<appId>.png`; writes are atomic
   temp+rename with 0600 modes, fetches are bounded by 30 s and 10 MiB
   (icons 4 MiB). A cached index is served without touching the network; a
   missing/invalid cache triggers a refresh. The 6-hour refresh loop
   (`server.marketLoop`) starts at its first tick rather than at startup, so
   the first request or a manual refresh fills the cache; a failed tick keeps
   the old cache and logs. 304 handling updates metadata and reuses the
   verified cache.
7. **Mirror layout and offline behaviour.** `APP_INDEX_MIRROR_DIR` is read as
   `<dir>/index.json` and `<dir>/icons/<appId>.png` (documented in
   `doc/offline.md`). When set, the mirror wins even without `OFFLINE_MODE`,
   works with `OFFLINE_MODE` on, and the index is still signature-verified
   (URL and key must be configured). With `OFFLINE_MODE` on and no mirror, an
   index/icon fetch returns `market.ErrOffline` before any HTTP request; an
   already-cached index and cached icons still serve. `Server.offlineModeEnabled`
   was not needed: the service reads `OFFLINE_MODE` through `settings.Source`.
8. **Read path does not create accounts.** `database.AccountPackages(accountID)`
   was added (and `CredentialPackages` now delegates to it) so the listing
   uses the session's account id instead of `CredentialAccount`, which creates
   an account on a missing credential.
9. **Manual DoD not run.** The manual "local signed index, curl, kill the
   network" check was not run here (no installed layout/browser); the cached
   serve-after-failure and 304 paths are test-covered. `doc/configure.md`,
   `doc/offline.md`, `doc/index.md` and `doc/develop/api-compat.md` were
   updated so `scripts/doc-check.sh` passes (now 48 commands, 29 settings).

Tests added:
- `internal/server/market/market_test.go`: `TestIndexSignatureVerified`
  (valid/unsigned/wrong key), `TestIndexBadSignatureKeepsCache`,
  `TestIndexCachedWithETag`, `TestIndexRejectsOversize`,
  `TestOfflineModeBlocksIndexFetch` (deferred from `M5-07`),
  `TestOfflineModeUsesMirror`, `TestOfflineModeWithoutMirrorFails`,
  `TestIconProxyCaches`.
- `internal/server/main/market_test.go`: `TestIndexKeyChangeAudited`,
  `TestAppIndexRoutesRequireSession`,
  `TestAppIndexHandlerServesNormalisedListAndIcon`.
- `internal/server/logging/redact_test.go`: `APP_INDEX_PUBLIC_KEY` is not a
  secret.
RED was proven by seven temporary mutations: removing signature verification,
the offline gate, mirror precedence, `If-None-Match`, the size limit, the icon
cache read, and the `index.key` audit branch each made the corresponding test
fail. `./scripts/run-tests.sh -count=1` and `make build` pass. Two full-suite
flakes were observed intermittently under load (`TestConnectProxiesBytes`
TempDir cleanup race and `TestSaveConcurrent` database-locked); both pass alone,
and both have since been fixed so the suite passes reliably.
