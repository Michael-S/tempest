# M6-02 - Web publishing

Milestone: M6 - Advanced/optional platform
Plan item: M6.2
Depends on: M4-09b (IP), M4-04c (powerbox), M0-09
Blocks: nothing
Size: 3-4 weeks

## Context

Sandstorm's `WebPublishing` capability lets a grain publish static content at
`<publicId>.<root>` for anonymous visitors. Tempest has no such capability; the
schema may not even be in its `capnp/` copy (check before starting - plan 3.5
says "Schema/interface absent from Tempest's copy?").

Grain UIs are served from `ui-<grainID>.<root>` (`M0-09`), and the router is
built around that. Publishing needs a different host namespace and a
deliberately narrower security posture (anonymous, static-only).

## Goal

An app can publish a directory as a public site at a stable public id; the
owner can unpublish; content is served without a session, with no cookies, no
dynamic app code, and strict headers.

## Requirements

R1. Vendor the missing schema (`capnp/web-publishing.capnp` from
   `sandstorm_code/src/sandstorm/`) and regenerate. If the interface is
   incompatible with the current go-capnp version, port it and note the change.
R2. `internal/server/main/publish.go`: `webPublishingImpl{server, grainID,
   accountID}` implementing `WebPublishing.publish(path, options)` ->
   `WebPublishingSite` with a `publicId`.
R3. Public ids: 128-bit base64url, stored in a `publishedSites` table
   `(publicId, grainId, accountId, path, createdAt, revokedAt)`. One site per
   (grain, path).
R4. Routing: `<publicId>.<root>` (no `ui-` prefix) -> a dedicated handler that:
   - looks up the site (404 if unknown/revoked)
   - proxies GET/HEAD only (405 otherwise) to the grain's `WebSession` with a
     synthetic anonymous context
   - strips all cookies both ways, sets `Cache-Control: public, max-age=60`,
     `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, and a
     CSP that forbids scripts unless `options.allowScripts`
   - never forwards `Set-Cookie` or `X-Sandstorm-*`
R5. Static-only enforcement: reject responses with `Content-Type:
   text/html` containing `<script` when scripts are disallowed? That is
   unreliable. Instead: enforce at the app contract level (document that
   publishing is for static assets) and set the CSP; do not attempt to parse
   HTML.
R6. Revocation: owner unpublishes -> `revokedAt` set, host 404s immediately;
   delete the row after 30 days.
R7. DNS: document the wildcard `A/AAAA` requirement (the same `*.<root>` record
   covers `ui-*` and public ids, so no extra DNS is needed - state it).
R8. Rate limit: 1000 requests/minute per public id, 100/min per IP; 429 on
   excess.
R9. No authentication, no session, no write methods. A published site cannot
   read the grain's private data through the platform.

## Design

```go
r.Host("{publicId:[A-Za-z0-9_-]{22}}." + root).HandlerFunc(s.servePublic)
```

Register *before* the `ui-` route and after host validation; the `M0-07`
middleware must accept this shape too.

## Steps

1. Vendor + regenerate schema.
2. `schema.go`: `publishedSites`.
3. `publish.go`: capability + handler.
4. `M0-07` host middleware: accept public ids.
5. Shell: published-sites list + unpublish.
6. `make build`.

## Tests

- `TestPublishCreatesSiteAndServes`.
- `TestPublicHostStripsCookies`.
- `TestPublicHostRejectsPost`.
- `TestRevokedSiteIs404`.
- `TestUnknownPublicId404`.
- `TestCSPHeadersSet`.
- `TestRateLimit`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: publish a static directory from an app, fetch it with `curl` from
  outside the session, unpublish, confirm 404.

## Pitfalls

- Public sites are a data-exfiltration surface by design; the owner must
  explicitly publish, and the UI must say "anyone with the link can read this".
- Do not reuse the grain session cookie path: a request to a public host must
  never unseal `sandstorm-grain-session`.
- The `ui-` host route and the public route both match a single label; order the
  mux registration so `ui-` wins (it is a prefix match on the label, but be
  explicit).
- If the app returns a redirect with an absolute `Location` to `ui-*`, rewrite
  it to the public host or drop it - leaking the internal host breaks the
  published site.
