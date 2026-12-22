# M13-03 - Sandbox SVG app and market icons against stored XSS

Milestone: M13 - Security audit hardening
Plan item: M13.3 (audit finding 2)
Depends on: nothing
Blocks: nothing
Size: half a day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). Two root-host icon endpoints
serve attacker-controlled SVG bytes with an SVG content type and no
restrictive response policy:

- `handleAppIcon` (`internal/server/main/icons.go:20-36`) writes bytes from
  the installed package manifest. `appinfo.Icon`
  (`internal/common/appinfo/appinfo.go:242-281`) returns
  `image/svg+xml; charset=utf-8` for an SVG union variant. The manifest is
  authored by the app developer.
- `handleAppIndexIcon` (`internal/server/main/market.go:162-186`) proxies a
  marketplace icon from the signed index or mirror. `market.iconFormats`
  (`internal/server/market/market.go:65-76`) and the icon fetch path
  (`:246-251`, `:522-535`) accept and preserve `image/svg+xml`.

`securityHeaders` (`internal/server/main/headers.go:16-43`) sets only nosniff
and referrer policy for ordinary root pages; there is no CSP on these icon
responses. A browser rendering a standalone SVG document executes its
`<script>` in the document's origin (the Tempest root host), unlike SVG loaded
through `<img>`. The session cookie is HttpOnly, but script can call
`/shell/api/bootstrap` for the CSRF token and act as the signed-in user
(including admin). App authors are untrusted by design, and the icon URL is
guessable from the app id.

Line numbers are as of commit `1efc46f`.

## Goal

Every SVG response from `/app-icon/{appId}/{size}` and
`/account/apps/index/icon/{appId}` carries a CSP that forbids scripts and
sandboxes the document, plus `X-Content-Type-Options: nosniff`, while PNG,
JPEG and WebP icons and the rest of the shell are unchanged.

## Requirements

R1. Add one helper in `internal/server/main/icons.go` (or a small new file)
   that writes an icon response:

   ```go
   func writeIconBytes(w http.ResponseWriter, data []byte, contentType string) {
       w.Header().Set("Content-Type", contentType)
       w.Header().Set("X-Content-Type-Options", "nosniff")
       if isSVGIconType(contentType) {
           w.Header().Set("Content-Security-Policy",
               "default-src 'none'; style-src 'unsafe-inline'; sandbox")
       }
       _, _ = w.Write(data)
   }
   ```

   `isSVGIconType` must use `mime.ParseMediaType` (fall back to a
   case-insensitive prefix check if parsing fails) and match exactly the
   `image/svg+xml` media type, so parameters such as `; charset=utf-8` do
   not bypass the policy.

R2. Route both `handleAppIcon` (`icons.go:20-36`) and `handleAppIndexIcon`
   (`market.go:162-186`) through the helper. Preserve existing per-handler
   headers where they differ (`Cache-Control` values, `Content-Length` in the
   market handler). Do not remove the nosniff header that the global
   middleware also adds.

R3. Keep non-SVG icons unchanged: an `image/png`, `image/jpeg` or
   `image/webp` response must not receive the sandbox CSP, and its
   `Content-Type` must stay byte-for-byte what the existing tests expect.

R4. Do not rasterize or rewrite icon bytes in this step; the CSP/sandbox
   response policy is the containment. (A future step may sanitize SVGs, but
   do not silently drop icons from apps that use them.)

## Design

CSP on a non-HTML resource applies to the resource document itself. For an
SVG served at the root origin, `default-src 'none'` blocks script/fetch/frame
loads and `sandbox` forces a unique opaque origin, so even an inline handler
or an embedded `<script>` cannot read the Tempest session or call same-origin
APIs. `style-src 'unsafe-inline'` keeps icon styling working. The header is
only needed for SVG; adding it to all icons is harmless but the requirement
keeps existing PNG expectations untouched.

Existing tests already pin the SVG content types:
`internal/server/main/icons_test.go:79-96` (`TestAppIconServesManifestAsset`)
and `market_test.go:1183-1218` (`TestAppIndexIconSVGContentType`). Extend
those rather than creating duplicate fixtures.

## Steps

1. Add `isSVGIconType` + `writeIconBytes` in `internal/server/main/icons.go`.
2. Use it in `handleAppIcon` (replace the manual Content-Type/Cache-Control/
   `w.Write` block; keep the cache header) and in `handleAppIndexIcon`
   (`market.go:181-185`; preserve `Content-Length` and `Cache-Control`).
3. Extend `icons_test.go` and `market_test.go` with CSP assertions and a
   non-SVG negative assertion.
4. Search for any other handler writing `image/svg+xml` (`orgs.go` branding
   is PNG; `avatar.go` is PNG) and record that they are not affected.

## Tests

- `TestAppIconServesManifestAsset` additionally asserts
  `Content-Security-Policy` contains `default-src 'none'` and `sandbox`, and
  `X-Content-Type-Options: nosniff`.
- `TestAppIndexIconSVGContentType` additionally asserts the same CSP and
  nosniff on the proxied SVG.
- `TestAppIconPNGHasNoSVGCSP` (new, or an extension of the existing PNG icon
  fixture): a PNG icon has no `sandbox` directive and keeps `image/png`.
- `TestAppIndexIconPNGHasNoSVGCSP`: the market PNG fixture keeps `image/png`
  and has no sandbox CSP.

Run the focused tests with
`go test ./internal/server/main/ -run 'TestAppIcon|TestAppIndexIcon' -count=1`.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l internal/server/main/icons.go internal/server/main/market.go`
  reports nothing.
- `go test ./internal/server/main/ -run 'TestAppIcon|TestAppIndexIcon' -count=1`
  passes.
- `go test ./internal/server/main/ -count=1` and `./scripts/run-tests.sh`
  pass.
- `make check` passes.

## Pitfalls

- `image/svg+xml` content types can carry `; charset=utf-8`
  (`appinfo.go:281`); a naive `contentType == "image/svg+xml"` comparison
  fails open. Parse or prefix-match case-insensitively.
- Setting the CSP after `WriteHeader`/`Write` is too late. Set all headers
  before the first body byte.
- `handleAppIndexIcon` sets `Content-Length`; if the helper writes after the
  caller has set it, keep the values consistent and do not call
  `WriteHeader` twice.
- Existing tests assert exact `Content-Type` strings including the charset for
  manifest SVGs; preserve the original contentType value rather than
  normalizing it in the handler.
- The CSP is a defense-in-depth response header, not a replacement for
  `M13-01`; keep the origin gate for the API surface.

## Implementation notes

Implemented as specified; the only callers of `appinfo.Icon` and
`market.Service.Icon` are the two handlers below, and no other
root-host handler writes `image/svg+xml` (`orgs.go` branding and
`avatar.go` are always `image/png`; public sites in `publish.go` carry
their own CSP). No schema change, so the importer and `M7-05a` parity
table are untouched.

- `internal/server/main/icons.go` adds `iconSVGCSP`
  (`default-src 'none'; style-src 'unsafe-inline'; sandbox`),
  `isSVGIconType` (uses `mime.ParseMediaType`, with a case-insensitive
  prefix fallback, so `image/svg+xml; charset=utf-8` is matched) and
  `writeIconBytes` (sets `Content-Type`, `X-Content-Type-Options: nosniff`,
  and the CSP for SVG only, before writing the body).
- `handleAppIcon` keeps its `Cache-Control: public, max-age=86400` and
  delegates the body write to `writeIconBytes` (the old debug log on a
  write error is gone; the helper ignores it as the requirement's snippet
  does).
- `handleAppIndexIcon` keeps `Cache-Control: private, max-age=86400` and
  `Content-Length`, drops its explicit `WriteHeader(http.StatusOK)` and
  delegates to `writeIconBytes`, which writes the body through `Write`
  (still 200, no double `WriteHeader`).
- Tests: `TestAppIconServesManifestAsset` and
  `TestAppIndexIconSVGContentType` now also assert nosniff and the CSP
  (`default-src 'none'`, `sandbox`); new `TestAppIconPNGHasNoSVGCSP` and
  `TestAppIndexIconPNGHasNoSVGCSP` assert a PNG icon keeps `image/png`,
  has nosniff, and gets no sandbox CSP. PNG fixtures use small
  manifest/mirror helpers added beside the existing SVG ones. RED proven
  by disabling the `isSVGIconType` branch in `writeIconBytes`
  (`if false && ...`): both SVG tests fail, then pass once restored.
- `gofmt -l` on the four touched files is clean; focused tests,
  `./scripts/run-tests.sh -count=1 -timeout 30m`, `./scripts/run-js-tests.sh`
  and `doc-check.sh` pass. No manual browser check was needed: the
  response headers are asserted on the real router in the tests above.
