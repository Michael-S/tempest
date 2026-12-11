# M6-05b - Disk quotas for grains

Milestone: M6 - Advanced/optional platform
Plan item: M6.5 (part b of two; part a is `M6-05a`)
Depends on: M6-05a
Blocks: M6-06
Size: 1-2 weeks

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
