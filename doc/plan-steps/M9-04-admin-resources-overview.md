# M9-04 - Admin Resources overview page

Milestone: M9 - Resource monitoring
Plan item: M9.4 (option A3 from `doc/resource-monitoring-options.md`)
Depends on: M9-01 (server snapshot), M9-03 (grain sampler/history)
Blocks: M9-05, M9-06 (both link from this page)
Size: 2 days
Status: implemented

## Context

Admin pages are plain server-rendered HTML (`admin.go`, `admin_grains.go`,
`admin_apps.go`, templates via `parsePage` and `renderHTML` in `i18n.go`/
`invites.go`), gated by `requireAdmin` (`invites.go`), with CSRF only for
mutations. `/admin` links users, invites, apps, grains, orgs, settings, audit
(`adminHomeTmpl` in `admin.go`).

`/admin/grains` (`admin_grains.go`) lists every grain with stored cgroup/disk
limits via `database.AdminGrainRow` / `Tx.ListGrainsWithLimits`
(`internal/server/database/queries.go`). The query currently selects `id,
title, ownerId, memoryMax, cpuMax, diskQuota, diskUsed, projectId`; it has no
package/app identity. The schema joins grains to packages (`packages.id`,
`packages.appId`, `packages.appVersion`).

M9-01 provides `s.Snapshot()` and `tempest stats`; M9-03 provides
`s.resources` with per-grain bounded history captured live and at exit.
M9-02 provides `cgroup.Usage` memory fields (`MemoryCurrent`, `MemoryPeak`,
`MemoryAnon`, `MemoryFile`, `MemoryEventsMax`, `MemoryEventsOOMKill`, ...).

## Goal

An admin-only `GET /admin/resources` page shows (a) a server memory summary
from the M9-01 snapshot and (b) the memory usage of grains, sorted by current
memory, grouped by app/package, with current/peak/limit, anon/file, limit
events and history summary. It is read-only, performs no writes/audits, works
without cgroup v2 (shows unavailable notes), and is linked from `/admin`.
M9-05 will link to a per-grain process breakdown and M9-06 will add the
shell-vs-app-proxy server-side cost section.

## Requirements

R1. Extend `database.AdminGrainRow` and `ListGrainsWithLimits` (no schema
   change) with `PackageID string` and `AppID string`:
   ```
   SELECT grains.id, grains.title, grains.ownerId, grains.memoryMax,
          grains.cpuMax, grains.diskQuota, grains.diskUsed, grains.projectId,
          grains.packageId, COALESCE(packages.appId, '')
   FROM grains LEFT JOIN packages ON packages.id = grains.packageId
   ORDER BY grains.title, grains.id
   ```
   Existing columns/order of fields must not change; update
   `internal/server/database/grain_limits_test.go` (or add a database test)
   asserting `PackageID`/`AppID` on a seeded grain/package. The legacy import
   importer does not change (no new schema columns; the join reads existing
   columns), so `import.go` and the `M7-05a` parity table are untouched.

R2. Add `internal/server/main/admin_resources.go`:
   - `handleAdminResources(w, req)` for `GET /admin/resources`: call
     `requireAdmin`; read `s.Snapshot()`; read `ListGrainsWithLimits` + owner
     display names in a short transaction (read before starting another
     transaction; follow `admin_grains.go`/`admin_apps.go` transaction
     ordering); collect the latest sampler sample + history for each grain via
     `s.resources.overview()`/`history()`; determine running grains from
     `state.containers.containersByGrainID` (copy ids under lock).
   - Data for the template:
     - server summary from `resourcemon.Snapshot`: process RSS/PSS/VmHWM,
       Go heap alloc/inuse/sys, goroutines, GC cycles, service cgroup
       current/max (availability note), containers running, cached grain
       sessions, debug rings/ring bytes;
     - grain rows (all grains with a sample, or running grains; choose all
       grains with any history/running, sorted by latest `MemoryCurrent`
       descending): title, id, owner name, appId/packageId, running bool,
       latest `MemoryCurrent`, `MemoryPeak` (max of latest peak and history
       peak), `MemoryMax`, `MemoryAnon`, `MemoryFile`, `MemoryEventsMax`,
       `MemoryEventsOOMKill`, sample count and last sample time, final/active
       note;
     - totals: sum of current and peak across shown grains, explicitly labelled
       "charged cgroup memory, not host RSS", and a "By app" table grouped by
       app id fallback package id: grain count, current sum, peak sum;
     - link to `/admin/grains` and to `tempest stats` (text mention).
   - Template `adminResourcesTmpl` using `{{T ...}}` catalog keys and
     `html/template` escaping; no user content concatenated unsafely.
   - Register route in `server.go` next to the other `/admin/*` GET routes:
     `r.Host(root).Path("/admin/resources").Methods("GET").HandlerFunc(...)`.
   - Add a link in `adminHomeTmpl` + catalog key
     `admin.nav.resources_desc`; add all new keys to
     `internal/browser/intl/locales/en.json` (e.g. `admin.resources.title`,
     `admin.resources.heading`, `admin.resources.server`,
     `admin.resources.grains`, `admin.resources.by_app`,
     `admin.resources.empty`, `admin.resources.unavailable`,
     `admin.resources.totals_note`, column labels). Run
     `go generate ./internal/browser/intl/...`; `intlgen -check` must pass.

R3. Tests (`internal/server/main/admin_resources_test.go`):
   - `TestAdminResourcesPageShowsServerAndGrains`: use `newAdminServer(t)`,
     seed an admin + package + grain using existing test helpers
     (`addTestAccount`, `addTestGrain` or direct DB methods; inspect
     `grain_limits_test.go`/`admin_apps_test.go` for package seeding helpers),
     point `cgroup.BasePath` at a temp tree with files for the grain, create a
     running test container if needed and call `srv.sampleResourcesOnce()`;
     GET `/admin/resources` with admin cookie; status 200; body contains server
     summary label, grain title/id, app id, memory numbers, totals, by-app
     section; no audit rows written; a non-admin user cookie gets 403.
   - `TestAdminResourcesPageNoCgroupDegrades`: no cgroup directory (or
     unavailable `cgroup.BasePath`); page is 200 with an unavailable/zero
     indication and no panic.
   - `TestAdminResourcesPageUnknownOrEmpty`: empty DB page is 200 with the
     empty-state string; no error.
   - `TestListGrainsWithLimitsIncludesPackageIdentity` (database): assert
     `PackageID`/`AppID` and that a grain with empty package appId still scans
     (COALESCE).

R4. Documentation: add a short "Grain and server memory" subsection to
   `doc/troubleshoot.md` pointing admins at `/admin/resources`, `/admin/grains`
   and `tempest stats` (no new settings; no schema). Update
   `doc/resource-monitoring-options.md` only if it describes implemented status
   (optional).

R5. Security/privacy: admin-only route, read-only, `Cache-Control: no-store`
   via `renderHTML`. Do not expose grain ids/titles to non-admins; do not add
   an unauthenticated endpoint. The page may show grain titles/ids to admins
   only, like `/admin/grains` already does.

## Design

Keep the handler's DB reads in one short transaction and take owner names
from it (copy pattern from `admin_grains.go`), roll back before rendering.
Read `s.resources.overview()` after the transaction so no DB connection is
held while locking the sampler. Use `bytes` formatting helpers on the server
(e.g. `formatByteCount(uint64) string` in `admin_resources.go`, similar to
the shell's `formatBytes`, or print raw bytes; choose one and test for
it — human units are more useful; document `0`/unlimited as "unlimited").

`running` can be computed from a copied `map[types.GrainID]bool`; do not hold
`serverState`'s lock while rendering. The "By app" grouping should use
`row.AppID` when non-empty else `row.PackageID` (grouping by package is
coarser but still answers "which app"); sort groups by current descending for
stability; tests should not depend on map order — sort keys.

If a grain has no sample yet but is running (first tick not happened), either
show it with zeros / "not yet sampled" or sample on demand in the handler; do
not read cgroup files in the request path if it can be avoided. The simplest
is to call `s.sampleResourcesOnce()` when the page is loaded? That does file
I/O per running grain in a request; acceptable for admin page but avoid
duplicating sampler logic. Better: start the sampler with an immediate first
sample in M9-03, and in the handler show running grains with "pending" zeros
if no history exists yet. Do not block on the sampler.

## Steps

1. `internal/server/database/queries.go`: extend `AdminGrainRow` and query;
   update/add DB test.
2. `internal/server/main/admin_resources.go` + template + handler; wire route
   in `server.go`; add link in `admin.go`'s `adminHomeTmpl`.
3. `internal/browser/intl/locales/en.json`: add keys; run `go generate`.
4. `admin_resources_test.go`; update docs (`doc/troubleshoot.md`).
5. Run checks; commit/merge; update status/index.

## Tests

- `TestAdminResourcesPageShowsServerAndGrains`
- `TestAdminResourcesPageNoCgroupDegrades`
- `TestAdminResourcesPageEmpty`
- `TestAdminResourcesPageRequiresAdmin`
- `TestListGrainsWithLimitsIncludesPackageIdentity`

(Adjust names to the existing test helpers; `newAdminServer`, `withCookie`,
`serveHTTP` live in `admin_test.go`.)

## Legacy import parity

No schema change: the query joins existing `grains`/`packages` columns and
adds no table/column. `import.go` and the `M7-05a` parity table are untouched.

## Definition of done

- `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, and
  `scripts/ci-lint.sh` pass (especially `intlgen -check` for new template
  keys).
- Manual: `/admin/resources` as admin shows server summary, grain rows,
  totals and by-app grouping; as a non-admin it returns 403; with cgroup v2
  absent it renders an unavailable note without error.
- Commit/merge as `M9-04: ...`; update `Status:` and `00-index.md`.

## Pitfalls

- Do not hold a SQLite transaction open while calling `s.Snapshot()` or the
  sampler; in-memory SQLite gives each connection its own view and the admin
  pages deliberately finish DB reads before rendering.
- `ListGrainsWithLimits`'s existing callers (`admin_grains.go`,
  `grain_limits_test.go`, `legacy/import_test.go`) must keep compiling and
  passing; append fields, do not reorder existing ones.
- Template keys must exist in `en.json` and be used (intlgen flags both
  missing and unused keys). Use `{{T ...}}` for every user-visible string.
- Sort maps/group rows deterministically; Go map iteration randomizes test
  output and page layout.
- The page is admin-only; use `requireAdmin` not a custom role check. GET
  routes need no CSRF token; do not add a form/mutation here.
- Distinguish cgroup `memory.current` (charged memory incl. page cache) from
  host RSS; label totals accordingly so admins do not add grain totals to the
  server's RSS and expect the host total.

## Implementation notes

Implemented as specified (no schema change; `import.go` and the `M7-05a`
parity table untouched). Code: `AdminGrainRow` gains `PackageID`/`AppID` and
`ListGrainsWithLimits` (`internal/server/database/queries.go`) selects
`grains.packageId` plus `COALESCE(packages.appId, '')` from a `LEFT JOIN`
(existing field order unchanged); `internal/server/main/admin_resources.go`
holds `handleAdminResources`, `adminResourcesTmpl`, the display structs and
`formatByteCount`/`byteCount`; the route is registered in `server.go` next to
`/admin/grains`; `adminHomeTmpl` gains the `/admin/resources` link; catalog
keys `admin.nav.resources_desc` and the `admin.resources.*` block are in
`internal/browser/intl/locales/en.json` (normalized with
`go generate ./internal/browser/intl/...`); `doc/troubleshoot.md` gains the
"Grain and server memory" subsection under "Server resource snapshot".
`doc/resource-monitoring-options.md` had no implemented-status prose, so it
was left unchanged.

Tests added: `TestListGrainsWithLimitsIncludesPackageIdentity` (database;
seeded app, empty-appId package, and missing package row) and
`internal/server/main/admin_resources_test.go`:
`TestAdminResourcesPageShowsServerAndGrains`,
`TestAdminResourcesPageNoCgroupDegrades`, `TestAdminResourcesPageEmpty`,
`TestAdminResourcesPageRequiresAdmin`. RED proven by six compiling mutations
(`COALESCE` appId replaced with `''`; row peak replaced with current; pending
flag cleared; `requireAdmin` refusal made non-returning; `HasSamples` forced
true; admin-home link removed). `make build`, `./scripts/run-tests.sh
-count=1`, `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and
`scripts/ci-lint.sh` pass on the committed tree (the baseline run's only
failure was the pre-existing `TestConnectProxiesBytes` flake, which passed on
the final run). The manual browser DoD was not run; the page is covered by
the httptest tests and the shell has no admin resource surface to verify by
reading.

Deviations:

1. Grain rows include every grain with retained sampler history or a running
   container; stopped grains with no history are omitted. A running grain
   with no sample yet (first 15 s tick not happened) shows pending zeros,
   status "not yet sampled" and limit "unavailable"; the handler never reads
   cgroup files in the request path (the Design's recommended option).
2. Peak is the maximum `Usage.MemoryPeak` over the retained history (the
   latest sample is included), and limit/anon/file/events come from the
   latest sample's live cgroup limits, not the stored per-grain override or
   server default (those are on `/admin/grains`).
3. "By app" groups by `AppID` when non-empty, else `PackageID` (Design);
   groups sort by current descending then app id, and grain rows by current
   descending then title and id, so map iteration cannot randomise the page.
4. Numbers use the shell's KiB/MiB shape (`%.1f MiB` at or above 1 MiB,
   integer KiB below); `memory.max` 0 displays `unlimited`. A pending row
   shows `unavailable` for its limit instead of `unlimited`.
5. The snapshot is read before the database transaction, and the sampler and
   running-container locks are taken after it is rolled back; no transaction
   is held while rendering.
6. Test name `TestAdminResourcesPageEmpty` satisfies R3's
   "UnknownOrEmpty"; `TestAdminResourcesPageRequiresAdmin` is separate from
   the combined page test as the Tests list names it.
