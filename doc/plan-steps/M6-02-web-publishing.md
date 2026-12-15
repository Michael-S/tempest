# M6-02 - Web publishing

Status: implemented (merged to `main`; see Implementation notes)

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

R1. ~~Vendor the missing schema~~ **There is no `capnp/web-publishing.capnp` or
   `WebPublishing` interface in `sandstorm_code` (or Tempest).** Upstream
   Sandstorm's static publishing is `HackSessionContext.getPublicId` (already
   in Tempest's `capnp/hack-session.capnp`, previously an `Unimplemented`
   stub) plus serving the files an app writes to `/var/www` in its sandbox
   (host path `<grainsDir>/<grainID>/sandbox/www`). Implemented that way; no
   new schema was vendored.
R2. `internal/server/main/publish.go`: `sessionCtxImpl.GetPublicId` allocates
   (or returns the stable) public id, host and URL; it does not itself publish
   the site (the owner does, through `/account/published-sites/publish`).
R3. Public ids: 128-bit base64url (22 chars, never starting with `ui-`),
   stored in a `publishedSites` table
   `(publicId, grainId, accountId, path, createdAt, revokedAt)`.
   Implementation adds `published` (0 until the owner publishes) and
   `allowScripts` (owner's CSP choice), plus a unique index on
   `(grainId, path)`. One site per (grain, path).
R4. Routing: `<publicId>.<root>` (no `ui-` prefix) -> a dedicated handler that:
   - looks up the site (404 if unknown, unpublished, revoked, or the grain is
     trashed)
   - accepts GET/HEAD only (405 otherwise)
   - serves static files directly from the grain's `sandbox/www` (no app
     process, no WebSession proxy, no session/cookie unsealed)
   - rejects traversal and symlinks that escape `sandbox/www`
   - sets `Cache-Control: public, max-age=60`,
     `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, and a
     CSP that forbids scripts unless the site's `allowScripts` is set
   - never sets `Set-Cookie` or any `X-Sandstorm-*` header
R5. Static-only enforcement: documented at the app contract level (publishing
   serves `sandbox/www` for static assets) and enforced by the CSP; HTML is
   not parsed. The owner chooses `allowScripts` (a checkbox on the publish
   control) because `getPublicId` has no options parameter.
R6. Revocation: owner unpublishes -> `revokedAt` set, `published` cleared, the
   public host 404s immediately; the purge loop deletes the row after 30 days.
R7. DNS: no extra DNS is needed - the existing wildcard `*.<root>` record
   covers `ui-*`, `ui-<grainID>` and public ids; documented in `doc/install.md`
   and `doc/offline.md`.
R8. Rate limit: 1000 requests/minute per public id, 100/min per IP; 429 on
   excess (in-memory limiters).
R9. No authentication, no session, no write methods. A published site cannot
   read the grain's private data through the platform: only files inside
   `sandbox/www` are reachable.

## Design

```go
r.Host("{publicId:[A-Za-z0-9_-]{22}}." + root).HandlerFunc(s.servePublic)
```

Registered after the `ui-` route; the `M0-07` `checkExternalHost` already
accepts any single label so it needed no change. `EnsurePublicID` never
allocates an id starting with `ui-`, so the two host namespaces cannot collide.

## Steps

1. ~~Vendor + regenerate schema~~ (not needed; see R1). Migration 16 adds
   `publishedSites` in `internal/server/database/migrations.go`.
2. `database/publish.go`: allocation, publish/unpublish, listing, purge;
   `internal/server/main/publish.go`: capability + public handler + owner JSON
   routes.
3. `M0-07` host middleware: no change needed (already accepts a single label).
4. Shell: Published sites page (`#/published`) + unpublish.
5. `make build`.

## Tests

- `TestPublishCreatesSiteAndServes`.
- `TestPublicHostStripsCookies`.
- `TestPublicHostRejectsPost`.
- `TestRevokedSiteIs404`.
- `TestUnknownPublicId404`.
- `TestCSPHeadersSet`.
- `TestRateLimit` -> `TestPublicHostRateLimit` (the name `TestRateLimit`
  already exists in `email_test.go`; see deviations).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: publish a static directory from an app, fetch it with `curl` from
  outside the session, unpublish, confirm 404. (Not run: no installed
  launcher; covered by `TestPublishCreatesSiteAndServes` and
  `TestRevokedSiteIs404`.)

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
  published site. (Not applicable to the implemented static-file handler: no
  app code runs, so no app-generated `Location` exists.)

## Implementation notes

Implemented on branch `step/M6-02-web-publishing` (commit `M6-02: web
publishing via getPublicId and sandbox/www`), merged into `main`. Every design
question was put to the user in one `clarify` call (publishing mechanism,
owner control, static vs proxied serving) and timed out with no answer, so the
recommended options were taken; they are the deviations below.

### Function map

- `internal/server/database/migrations.go`: `upgradePublishedSites`,
  migration **16** (latest). The next free migration version is **17**.
- `internal/server/database/publish.go`: `PublishedSite`, `OwnedGrain`,
  `EnsurePublicID`, `PublishedSiteForGrainPath`, `PublishedSiteByPublicID`,
  `PublishGrainSite`, `UnpublishPublishedSite`, `PublishedSitesForAccount`,
  `OwnedGrainsBy`, `DeleteRevokedSitesBefore`, `ImportPublishedSite`.
  `PermanentlyDeleteGrain` deletes the grain's `publishedSites` rows;
  `TransferGrains` moves `accountId` to the new owner; `DeleteAccount`
  deletes rows where `accountId` is the account.
- `internal/server/main/publish.go`: `sessionCtxImpl.GetPublicId` (moved out of
  `email.go`), `servePublic`, `resolvePublicFile`, `resolveContained`,
  `publicSiteCSP`, `HTTPConfig.publicHost`/`publicSiteURLFor`,
  `handlePublishedSitesList`, `handlePublishSite`, `handleUnpublishSite`,
  `purgePublishedSitesBefore`.
- `internal/server/main/server.go`: `publicSiteLimiter`/`publicIPLimiter`
  fields, initialised in `newServer`; the `<publicId>.<root>` route is
  registered after the `ui-` route and before `/health`; the three
  `/account/published-sites...` routes are registered after `/avatar/...`.
- `internal/server/main/purge.go`: `purgePublishedSitesBefore(now - 30d)` in the
  purge loop.
- `internal/browser/main/publish.go`: `LoadPublishedSites`,
  `PublishedSitesResult`, `TogglePublishScripts`, `PublishSite`,
  `UnpublishSite`, `viewPublishedSites`; `model.go` carries the state and
  `FocusPublishedSites` (`#/published`); `view.go` adds the nav link and page
  title; `message.go`'s `Navigate` loads it.

### Deviations

1. **No `web-publishing.capnp` exists** (R1's premise was false in both
   `sandstorm_code` and Tempest). Implemented upstream's actual mechanism:
   `HackSessionContext.getPublicId` assigns the id and the public host serves
   the grain's `/var/www` (host `grains/<id>/sandbox/www`) directly. No new
   capnp schema was vendored and no ordinals were touched.
2. **Serving is static, not a WebSession proxy** (R4 vs Goal/R9). No app
   process is started and no session/cookie is unsealed; files are read from
   `sandbox/www` with traversal and symlink-escape rejection
   (`resolvePublicFile`). A grain in the trash 404s.
3. **Explicit owner publish.** `getPublicId` allocates a stable unpublished
   row; the site serves nothing until the owner publishes it via
   `POST /account/published-sites/publish` (allocating the id if the app never
   called `getPublicId`). `publishedSites` therefore gained `published` and
   `allowScripts` columns beyond R3's list, and a unique index on
   `(grainId, path)`. Public ids never start with `ui-`, so the `ui-` host
   route (registered first) cannot shadow one.
4. **`allowScripts` is chosen by the owner** (checkbox on the publish control)
   and stored per site, because `getPublicId` has no options parameter. CSP is
   `default-src 'none'` plus `script-src 'none'` or `'self'`.
5. **Shell page is `#/published`** (nav link "Published sites"), not a modal
   list; it lists owned grains (server's `OwnedGrainsBy`), each with its URL,
   status, Publish + allow-scripts or Unpublish, and the world-readable
   warning. Verified by reading + wasm type-check (`make build`), not a
   browser.
6. **`TestRateLimit` renamed `TestPublicHostRateLimit`** because
   `email_test.go` already defines `TestRateLimit` in the same package.
7. **Manual DoD not run** (no installed launcher); the publish/serve/revoke
   path is covered by the tests listed below.
8. **No extra DNS record**: R7's "document the wildcard" now lives in
   `doc/install.md` and `doc/offline.md` (the existing `*.<root>` record also
   covers public ids).

### Tests added

Server (`internal/server/main/publish_test.go`): `TestPublishCreatesSiteAndServes`,
`TestPublicHostStripsCookies`, `TestPublicHostRejectsPost`,
`TestRevokedSiteIs404`, `TestUnknownPublicId404`, `TestCSPHeadersSet`,
`TestPublicHostRateLimit`, `TestPublicHostRejectsSymlinkEscape`,
`TestPublishSiteRequiresOwner`, `TestPublishedSiteListShowsOwnedGrains`,
`TestTrashedGrainPublicSiteIs404`.
Database (`internal/server/database/publish_test.go`):
`TestEnsurePublicIDStableAndUnpublished`, `TestPublishRequiresOwner`,
`TestPermanentDeleteRemovesPublishedSites`,
`TestTransferGrainsMovesPublishedSites`.
Legacy: `TestImportPublicId` (`internal/server/database/legacy/import_test.go`).

RED proven by eight compiling mutations (method gate, unpublished/revoked
check, CSP `script-src`, rate limiter, symlink containment, database owner
check, importer mapping, `PermanentlyDeleteGrain` cleanup).

### Legacy import parity

`importGrains` reads `grains.publicId`; a grain that had one gets a
`publishedSites` row with the same 22-char id, `accountId` = the grain's
owner, `path=''`, `published=1`, `allowScripts=1` (Sandstorm applies no CSP),
`revokedAt=NULL`; `createdAt` is the import time (Sandstorm's grain document
has no public-id timestamp). Grains without `publicId` get no row.
`TestImportPublicId` covers it, and the `M7-05a` parity table has the row.

`./scripts/run-tests.sh -count=1` and `make build` pass. The doc changes are
in a separate commit per the user's request.
