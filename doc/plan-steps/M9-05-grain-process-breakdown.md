# M9-05 - Per-process memory breakdown inside a grain

Milestone: M9 - Resource monitoring
Plan item: M9.5 (option A4 from `doc/resource-monitoring-options.md`)
Depends on: M9-04 (admin resources page to link from)
Blocks: nothing
Size: 1-2 days
Status: implemented

## Context

A grain cgroup contains the sandbox init/launcher, `tempest-grain-agent`,
`sandstorm-http-bridge`, and the app process. `internal/server/cgroup/cgroup.go`
already resolves a grain's cgroup directory (`Dir(grainID)`) and validates
grain ids. `/proc` exposes `cgroup.procs`, and per-process
`/proc/<pid>/smaps_rollup` (`Pss`, `Rss`, `Private_Clean`, `Private_Dirty`) and
`/proc/<pid>/cmdline`, `/proc/<pid>/comm`. The server runs as the unprivileged
`sandstorm` user and grains inherit that uid (`doc/develop/sandbox.md`), so
the server can read those `/proc/<pid>` files on the host; inside the grain's
PID namespace the host pids in `cgroup.procs` are still visible from the
server's namespace.

M9-01 created `internal/server/resourcemon` with an injectable `ProcRoot`
(default `/proc`) for host tests. M9-04 added the admin Resources page and
its link surface. This step answers "which process inside the grain is using
the memory?" (app vs HTTP bridge/agent) using PSS (summed, not RSS, to avoid
double counting shared pages).

## Goal

`GET /admin/grains/{id}/resources` (admin-only) shows a grain's latest
memory sample plus a live per-process table for that grain: PID, name/command
line, PSS, RSS, private bytes, and summed totals. Missing processes/cgroup
degrade gracefully ("cgroup unavailable" / skipped rows), and only admins can
view it. No process contents/environment are read; command lines are shown
because they identify the bridge/agent/app, folded/truncated for safety.

## Requirements

R1. Add host-testable process-breakdown code in
   `internal/server/resourcemon/processes.go` (reusing `ProcRoot` from
   M9-01; make `ProcRoot` exported or a setter so tests can point it at a temp
   tree):
   ```go
   type ProcessUsage struct {
       PID          int    `json:"pid"`
       Name         string `json:"name"`
       Command      string `json:"command"`
       PSSBytes     uint64 `json:"pssBytes"`
       RSSBytes     uint64 `json:"rssBytes"`
       PrivateBytes uint64 `json:"privateBytes"`
   }
   type ProcessBreakdown struct {
       Available    bool           `json:"available"`
       Processes    []ProcessUsage `json:"processes"`
       TotalPSSBytes  uint64       `json:"totalPssBytes"`
       TotalRSSBytes  uint64       `json:"totalRssBytes"`
   }
   ```
   - `ReadGrainProcesses(grainID types.GrainID) (ProcessBreakdown, error)`:
     resolve `cgroup.Dir(grainID)`; if missing return `Available=false`, nil
     error; read `cgroup.procs` (missing/empty -> Available true, empty).
     For each line parse a positive integer PID; skip malformed lines.
     For each PID read:
     - `/proc/<pid>/comm` (trim newline; fallback `"?"` if missing);
     - `/proc/<pid>/cmdline` (NUL-separated args; replace control chars with
       spaces, join with spaces, truncate to a bounded length e.g. 200 bytes
       or 160 runes — make truncation UTF-8 safe; empty -> use Name);
     - `/proc/<pid>/smaps_rollup` (`Pss`, `Rss`, `Private_Clean`,
       `Private_Dirty`; sum Private_Clean + Private_Dirty as `PrivateBytes`;
       missing/unreadable/process-exited `os.IsNotExist` / ESRCH -> skip this
       PID, do not fail the whole breakdown). Do not read `/environ` or process
       memory.
   - Sort by PSS descending then PID ascending for stable output; compute
     totals by summing PSS and RSS over kept rows (document PSS is the
     non-double-counted number; RSS totals are informational).
   - Never accept a PID from a request; only PIDs read from the
     kernel-controlled `cgroup.procs` of a validated grain cgroup, and validate
     digits before building paths (no path traversal).

R2. Add an admin route + handler `GET /admin/grains/{id}/resources` in
   `internal/server/main/admin_resources.go` (or a new
   `admin_grain_resources.go`):
   - `requireAdmin`; validate/lookup grain via DB `tx.GrainInfo(grainID)`
     (404 for `database.ErrNoSuchGrain`/empty id; read in a short transaction
     and roll back before rendering); optionally read package/app info with
     `tx.GrainAppInfo` in the same transaction; owner display name if useful
     (same pattern as `admin_grains.go`).
   - Gather the grain's latest/peak sample from `s.resources.latest`/history
     (M9-03), call `resourcemon.ReadGrainProcesses(grainID)`, and if
     `Available=false` fall back to the configured limits wording from
     M9-02/M9-04.
   - Render `adminGrainResourcesTmpl` with title/id, owner, app info, latest
     sample fields (current/peak/max, anon/file, events), the process table
     (PID, name, command, PSS, RSS, private), totals, and links back to
     `/admin/resources` and `/admin/grains`. Use catalog keys in `en.json`
     for every string and `html/template` escaping; command lines are
     untrusted text and must be escaped.
   - Register the route in `server.go` next to the other `/admin/grains`
     routes (use `.Methods("GET")`; do not collide with the existing
     POST `/admin/grains/{id}/limits`).
   - Add a link on each row of `/admin/resources` to
     `/admin/grains/<id>/resources` (and optionally from `/admin/grains`).
   - New `en.json` keys (e.g. `admin.grain_resources.title/heading`,
     `admin.grain_resources.processes`, `admin.grain_resources.pid`,
     `admin.grain_resources.name`, `admin.grain_resources.command`,
     `admin.grain_resources.pss`, `admin.grain_resources.rss`,
     `admin.grain_resources.private`, `admin.grain_resources.total`,
     `admin.grain_resources.unavailable`, `admin.grain_resources.empty`);
     run `go generate ./internal/browser/intl/...`.

R3. Tests:
   - `internal/server/resourcemon/processes_test.go`:
     `TestReadGrainProcessesAggregatesAndSorts` — temp `ProcRoot` +
     temp `cgroup.BasePath`: `cgroup.procs` lists 2 pids; per-pid `comm`,
     `cmdline` (NUL-separated), `smaps_rollup` with PSS/RSS/private values;
     assert rows sorted by PSS, totals corrected, command formatting/truncation.
     `TestReadGrainProcessesSkipsVanishedAndMalformedPids` — missing pid dir
     and a non-numeric line are skipped, no error; valid rows remain.
     `TestReadGrainProcessesMissingCgroupIsUnavailable` — no cgroup dir ->
     `Available=false`, nil error.
     `TestReadGrainProcessesNeverReadsEnvOrFollowsEscape` — PIDs with weird
     cgroup.procs lines (`../1`, `-1`, `0`) skipped; no traversal.
   - `internal/server/main/admin_resources_test.go`:
     `TestAdminGrainResourcesPage` — admin 200 shows process row/total and
     grain title, non-admin 403, unknown grain 404, unknown/invalid grain id
     safe (404/400); `TestAdminGrainResourcesPageNoCgroup` shows unavailable
     note cleanly; no audit rows written.

R4. Documentation: add a sentence in `doc/troubleshoot.md` or
   `doc/develop/debugging.md` that `/admin/grains/<id>/resources` breaks a
   grain's memory down by process using PSS. Note command lines are shown to
   admins only. No schema change.

## Design

Reading `/proc/<pid>/smaps_rollup` for every process of every grain on a page
load is fine for a single admin diagnostic page; do not wire this into the
periodic sampler (M9-03), which should stay cheap. Handle races: a process can
exit between `cgroup.procs` and reading its files; skip `os.IsNotExist` and
ESRCH (permission errors on a pid that changed may also be skip-with-note; do
not leak host paths in the error UI).

PSS totals are the meaningful aggregate. RSS is shown per process for
familiarity; summing RSS would double-count shared pages (libc, Go runtime
mappings, etc.). Label the total as PSS.

`cmdline` is the only process content shown; never read environment or open
files. Escape it in the template; fold control chars before truncation. Cap
rows to a sane number (e.g. 200 processes) to bound page size if a grain has
many threads/processes; a thread is not listed separately by `cgroup.procs`
(only PIDs/tgids).

## Steps

1. `internal/server/resourcemon/processes.go` + tests (reuse `ProcRoot`;
   adjust M9-01's `ProcRoot` visibility if needed).
2. `internal/server/main/admin_resources.go` (or new file): handler,
   template, DB lookup, route registration, link from resources page.
3. `internal/browser/intl/locales/en.json` keys + `go generate`.
4. Tests + doc note.
5. Run checks; commit/merge; update status/index.

## Tests

- `TestReadGrainProcessesAggregatesAndSorts`
- `TestReadGrainProcessesSkipsVanishedAndMalformedPids`
- `TestReadGrainProcessesMissingCgroupIsUnavailable`
- `TestReadGrainProcessesRejectsNonNumericPids`
- `TestAdminGrainResourcesPage`
- `TestAdminGrainResourcesPageNoCgroup`
- `TestAdminGrainResourcesPageRequiresAdmin`

## Legacy import parity

No database schema or column change. The importer and `M7-05a` parity table
are untouched.

## Definition of done

- `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, and
  `scripts/ci-lint.sh` pass (including intlgen for the new template keys).
- Manual (if a real sandbox can run here): admin opens
  `/admin/grains/<id>/resources` for a running grain and sees init/agent/
  bridge/app rows with PSS; if no installed launcher/sandbox is available,
  say so and rely on temp-proc tests.
- Commit/merge as `M9-05: ...`; update `Status:` and `00-index.md`.

## Pitfalls

- Never construct `/proc/<pid>` from request input or unvalidated lines; only
  digits from `cgroup.procs` after `cgroup.ValidGrainID`/`Dir`. Reject
  `0`, negatives, leading `+`, or overly long strings.
- `/proc/<pid>/smaps_rollup` is Linux-specific and may be unreadable in
  restricted containers; skip unavailable PIDs and use `Available=false` only
  when the grain cgroup itself is absent.
- Do not read `/proc/<pid>/environ` or memory maps' file paths; only
  `comm`, `cmdline` and `smaps_rollup` summaries.
- A process can disappear between reads; treat ENOENT/ESRCH as skip.
- Transaction ordering: never hold the DB transaction while calling into
  `/proc` or the sampler; roll back before rendering like other admin pages.
- POST `/admin/grains/{id}/limits` already exists; the new GET route is a
  different path (`/resources`) and method, so no mux conflict, but keep the
  exact registration order style consistent.

## Implementation notes

Status: implemented on branch `step/M9-05-grain-process-breakdown` (2026-12-16).

What landed:

- `internal/server/resourcemon/processes.go`: `ProcessUsage`,
  `ProcessBreakdown`, `ReadGrainProcesses(grainID)`. Uses the existing
  exported `ProcRoot` and `cgroup.Dir`; `Available=false` (nil error) only
  when the grain cgroup directory is absent; missing `cgroup.procs` or an
  empty cgroup is `Available=true` with no rows. Pid lines must be plain
  positive decimals (no `+`, `-`, leading zero, traversal characters,
  over-long values); rows cap at 200. Per pid it reads only `comm`,
  `cmdline` and `smaps_rollup` (never `/environ` or map paths); control
  characters fold to spaces, `cmdline` truncates to 160 runes UTF-8-safely,
  missing `comm`/`cmdline` fall back to `?`/the name, and an unreadable or
  vanished smaps row is skipped. Sort is PSS descending then PID ascending;
  totals sum kept rows.
- `internal/server/main/admin_grain_resources.go`: admin-only read-only
  `GET /admin/grains/{id}/resources` (`requireAdmin`); DB lookup through
  `tx.GrainInfo`/`tx.GrainAppInfo`/`tx.AccountByID` in a transaction rolled
  back before reading the sampler history or `/proc`; 400 for an empty id,
  404 for an unknown grain; latest sample and history peak from
  `s.resources.history`; process table via `adminGrainResourcesTmpl`
  (`admin.grain_resources.*` keys, `html/template` escaping). Route
  registered in `server.go` beside `/admin/grains/{id}/limits`;
  `/admin/resources` grain rows link to the breakdown page.
- `internal/server/database/queries.go`: `Tx.GrainInfo` now maps
  `sql.ErrNoRows` to `ErrNoSuchGrain` (matching `GrainAppInfo` and R2's 404
  path).
- `internal/browser/intl/locales/en.json`: 15 new `admin.grain_resources.*`
  keys, normalized by `go generate ./internal/browser/intl/...`.
- `doc/troubleshoot.md`: documents `/admin/grains/<id>/resources`, PSS vs
  RSS, admin-only command lines, and the cgroup-unavailable wording.

Tests added: `internal/server/resourcemon/processes_test.go`
(`TestReadGrainProcessesAggregatesAndSorts`,
`TestReadGrainProcessesSkipsVanishedAndMalformedPids`,
`TestReadGrainProcessesMissingCgroupIsUnavailable`,
`TestReadGrainProcessesRejectsNonNumericPids`,
`TestReadGrainProcessesNeverReadsEnvOrFollowsEscape`) and
`internal/server/main/admin_resources_test.go`
(`TestAdminGrainResourcesPage`, `TestAdminGrainResourcesPageRequiresAdmin`,
`TestAdminGrainResourcesPageNoCgroup`). RED was proven by five compiling
mutations (sort direction, pid-0 acceptance, control-char folding, 404
mapping, resources-page link); the digit loop duplicates `ParseUint`'s
rejection and is not separately mutatable, so the pid-0 guard carries that
test.

Deviations:

1. R3 names `TestReadGrainProcessesNeverReadsEnvOrFollowsEscape` while the
   Tests list names `TestReadGrainProcessesRejectsNonNumericPids`; both were
   added (the former checks `/environ` is never surfaced and traversal lines
   are skipped, the latter checks every malformed pid line).
2. When the cgroup is absent the page renders `cgroup unavailable` and the
   existing no-sample/`grain.unlimited` wording rather than printing server
   default limits; limits shown with a sample come from that sample.
3. Command truncation uses 160 runes (R1 offered 200 bytes or 160 runes) and
   the process table caps at 200 rows.
4. `database.Tx.GrainInfo` was changed to return `ErrNoSuchGrain` on no rows
   so the handler's 404 path can use the documented sentinel.

Checks: `make build`, `./scripts/run-tests.sh -count=1`,
`scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
pass (shellcheck not installed on this host). The manual real-sandbox check
was not run (no installed launcher); the temp-proc/temp-cgroup tests cover
the same code path. No database schema change, so the legacy importer and
`M7-05a` parity table are untouched. `M9-06` has since been implemented
(`Depends on: M9-01, M9-04`, both implemented), closing the plan.
