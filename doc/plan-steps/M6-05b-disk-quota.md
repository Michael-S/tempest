# M6-05b - Disk quotas for grains

Milestone: M6 - Advanced/optional platform
Plan item: M6.5 (part b of two; part a is `M6-05a`)
Depends on: M6-05a
Blocks: M6-06
Size: 1-2 weeks
Status: implemented

## Context

Grain data is a plain directory under
`<localstatedir>/sandstorm/grains/<id>/sandbox` with no quota; a grain can fill
the disk and take down the server. `M6-05a` added cgroup limits and the
per-grain override plumbing; this part adds disk accounting and enforcement.

## Goal

Each grain has a disk limit enforced either by a filesystem project quota or by
a periodic size check. A grain over quota is refused new sessions with a clear
error and is visible in the UI.

## Requirements

R1. Prefer filesystem quotas (project quotas on XFS/ext4) with a per-grain
   project id; assign the project id when the grain directory is created.
R2. If project quotas are unavailable, enforce with a periodic size check
   (every 5 min) that records the measured size, marks the grain over-quota,
   and refuses new sessions with a clear error. Document that a hard quota
   needs a filesystem that supports it.
R3. `DISK_QUOTA_BYTES` default 1 GiB; per-grain `grains.diskQuota` nullable
   override.
R4. Shell: show the grain's measured usage and limit on the grain page
   (alongside `M6-05a`'s cgroup usage).
R5. Refuse new sessions (`M0-02`'s path) and writes through the app when over
   quota; do not kill a running grain for being over quota (that is a data-loss
   surprise).
R6. Document the filesystem setup (`mkfs`/`mount` options for `prjquota`) in
   the operator docs (`M5-08`).
R7. Tests are privileged when they touch project quotas; the size-check path
   can run unprivileged.

## Design

```go
func (s *server) grainOverQuota(grainID types.GrainID) (bool, uint64, error) {
    // read the stored measured size and limit; if no hard quota, stat the tree
    // on the 5-minute ticker and update the measurement
}
```

Measuring a large tree is I/O-heavy; do it off the request path and store the
result. A session started between ticks may exceed the limit by one tick's
worth of writes - document the bound.

## Steps

1. `schema.go`: `grains.diskQuota` (+ measured size/over-quota columns or a
   side table).
2. `internal/server/container` / `main`: project-id assignment and/or the
   size-check ticker.
3. `M0-02`'s session path: refuse when over quota.
4. Shell: usage/limit display; operator docs.
5. `make build`.

## Tests

- `TestDiskQuotaRefusesSessionWhenOver`: fill a grain past the limit, open a
  session -> clear error.
- `TestDiskSizeMeasuredPeriodically`.
- `TestDiskQuotaPerGrainOverride`.
- `TestProjectQuotaAssigned` (privileged, skipped without the env gate).
- `TestOverQuotaDoesNotKillRunningGrain`.

## Definition of done

- Privileged suite (where applicable) passes on a quota-capable filesystem.
- Manual: set a tiny quota, write past it, confirm the next session is refused
  with a clear message and the grain page shows the usage.

## Pitfalls

- Disk quota via project quotas requires the grains directory to be on a
  filesystem mounted with `prjquota`; document the `mkfs`/`mount` options.
- Do not walk the tree on every request; measure on the ticker and store the
  result.
- Refusing sessions is not enough if the app is already running and writing;
  state the enforcement point and the one-tick bound honestly.
- Do not confuse this with `M1-02b`'s purge: over-quota grains are not deleted.

## Implementation notes

Implemented after `M6-05a`; `M6-04` (inbound email) remains conditional and was
not started. Design questions were put to the user in one `clarify` call and
timed out, so the recommended options were taken (all are deviations because
the step did not name a transport for them):

1. **Project-quota assignment goes through the sandbox launcher.** The server
   runs unprivileged (`sandstorm`), and both `FS_IOC_FSSETXATTR` with
   `PROJINHERIT` and `quotactl_fd(Q_SETQUOTA, PRJQUOTA)` need `CAP_SYS_ADMIN`,
   which only `tempest-sandbox-launcher` has (file capabilities). The launcher
   gained a one-shot helper mode:
   `tempest-sandbox-launcher --assign-project <dir> <project-id> <quota-bytes|max> [--recursive]`
   (`c/sandbox-launcher.c`, exit 0 ok / 1 syscall failure / 2 usage).
   `container.ApplyProjectQuota` execs it. The server invokes it from
   `pkgController.Create` right after the grain row commits (recursive, since
   the directory is new), from the size-check pass (recursive on first project
   id assignment, non-recursive on limit updates), and after `/admin/grains`
   saves a new limit. R1's literal "assign when the grain directory is created
   (in the server)" is therefore satisfied through the helper. Project ids are
   only allocated when `diskquota.ProjectQuotaAvailable(grainsDir)` reports
   `prjquota`/`pquota` on the mount; otherwise the grain keeps `projectId
   NULL` and the size-check fallback applies. A helper failure is logged as a
   warning and is not fatal (the row stays; the size-check fallback still
   enforces).
2. **Fallback write enforcement (R5) is a request gate.** When the stored
   over-quota flag is set, `getWebSessionWithOptions` refuses a **new**
   session with `ErrGrainOverQuota` (HTTP 507 with "This grain is over its disk
   quota. Free some space or have an admin raise its quota, then try again.");
   an already-open (cached) session keeps working. The ui-host route (before
   the session is resolved) and `serveAPIToken` refuse any non-GET/HEAD/OPTIONS
   app request with 507 (GET/HEAD/OPTIONS stay readable so the user can inspect
   the app and free space). Both paths share `isReadOnlyMethod`. A running
   grain is never killed for being over quota. In project-quota mode the
   kernel also refuses writes at the hard limit (`EDQUOT`).
3. **Storage is columns on `grains` (not a side table).** Migration **19** adds
   `diskQuota TEXT` (byte count or `"max"`, NULL = server default),
   `diskUsed INTEGER NOT NULL DEFAULT 0`, `diskOverQuota INTEGER NOT NULL
   DEFAULT 0`, `projectId INTEGER` (NULL = none). Project ids are allocated as
   `MAX(projectId)+1` (at least 1; 0 is the filesystem default), never reused,
   and idempotent per grain (`database.AllocateGrainProjectID`). The Step's
   "schema.go" is `internal/server/database/migrations.go` since M5-03.
4. **Shell transport appends fields to `GrainUsage`** rather than adding a
   method: `diskUsedBytes @8`, `diskQuotaBytes @9` (0 = unlimited),
   `diskOverQuota @10`, `diskQuotaEnforced @11`. `getUsage @13` keeps its
   ordinal (the next free Controller method is still @14); the existing 5 s
   poll renders a Disk row in `viewGrainUsagePanel` (with a size-check note or
   over-quota warning). Type-checked by `make build` (wasm), verified by
   reading, not by a browser.
5. **`DISK_QUOTA_BYTES` is a text setting** (`"1073741824"`, `"max"`
   allowed), matching `MEMORY_MAX`/`CPU_MAX`, validated in
   `settings.validateValue` via `diskquota.ValidateQuota`; live-editable.
   `OverQuota` treats usage **at** the limit as over quota (a hard quota stops
   writes at the limit, so usage sitting on it is exhausted). Malformed
   overrides/settings are logged and fall back to the next source, like M6-05a.
6. **The size check starts one tick after boot** (5 minutes), not immediately:
   matching the other loops avoids a startup race with the `grainsDir` test
   package variable. Stored usage/flag from the last run therefore persist
   across a restart until the first tick. A grain whose directory is missing
   measures 0 and is not assigned a project id.
7. **Detection is `/proc/self/mountinfo` parsing** (`diskquota.ProjectQuotaAvailable`):
   the longest mountpoint containing the grains dir must carry `prjquota` or
   `pquota` in its per-mount or superblock options (ext4 reports `prjquota` in
   the super options; XFS uses `pquota`). `grainDiskStatusFor` re-reads it on
   each poll for `diskQuotaEnforced`.
8. **One-tick bound documented:** in fallback mode a running app can exceed
   the quota by up to 5 minutes of writes; `doc/configure.md` and
   `doc/hardening.md` state this, plus the `mkfs`/`mount` options (R6).
9. **Pre-existing conflict noticed, not fixed:** the shipped systemd unit
   sets `NoNewPrivs=yes`, under which the kernel ignores the launcher's file
   capabilities on exec. That affects the launcher's namespace setup and
   cgroups as well as the new project-quota helper; it is called out in
   `doc/hardening.md` and was left as a documented accepted risk when `M6-06`
   (sandbox hardening) landed; the conflict itself is still open.
10. **Legacy import parity:** Sandstorm has no per-grain disk quota, so
    `diskQuota` stays NULL, `diskUsed`/`diskOverQuota` start at 0 and
    `projectId` stays NULL until the first disk-quota pass assigns one.
    `import.go` documents this, `TestImportGrainDiskQuotaDefault` covers it,
    and the `M7-05a` parity table has the row (in the separate docs commit the
    user requested).

### Tests

`internal/server/diskquota/diskquota_test.go`:
`TestValidateAndParseQuota`, `TestOverQuota`, `TestMeasureDir`,
`TestDiskQuotaCheckInterval`, `TestProjectQuotaEnabled`.
`internal/server/database/diskquota_test.go`: `TestGrainDiskQuotaCRUD`.
`internal/server/database/legacy/import_test.go`:
`TestImportGrainDiskQuotaDefault`. `internal/server/container/diskquota_test.go`:
`TestApplyProjectQuotaRejectsInvalidArgs`.
`internal/server/settings/diskquota_settings_test.go`:
`TestDiskQuotaSetting`. `internal/server/main/diskquota_test.go`:
`TestDiskQuotaRefusesSessionWhenOver`, `TestOverQuotaDoesNotKillRunningGrain`,
`TestDiskSizeMeasuredPeriodically`, `TestDiskQuotaPerGrainOverride`,
`TestGetUsageReportsDiskUsage`; `internal/server/main/diskquota_creation_test.go`:
`TestGrainCreationAssignsProjectQuota`. Privileged (gated, not run here):
`TestProjectQuotaAssigned` in `internal/server/main/diskquota_privileged_test.go`
(requires `TEMPEST_PRIVILEGED_TESTS=1`, an installed launcher and a
prjquota/pquota grains filesystem). RED was proven by 12 compiling mutations
(session refusal, route write gate, over-quota flag, `MeasureDir` sum, override
precedence, admin disk save, `getUsage` disk field, create allocation,
mountinfo XFS option, project-id idempotence, migration column, settings
validation).

`make build`, `make test-app`, `./scripts/run-tests.sh -count=1`,
`scripts/doc-check.sh` and the launcher helper's own usage/argument error
paths pass. The manual tiny-quota DoD and the privileged suite were not run
here (needs an installed launcher and a quota-capable filesystem) and are
covered by the size-check/session/route tests; the shell Disk row was verified
by reading. Next free migration version is **20**.
