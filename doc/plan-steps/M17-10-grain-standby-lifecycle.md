# M17-10 - Grain standby and wake-on-request lifecycle

Milestone: M17 - Sandstorm parity completion
Plan item: M17.10
Depends on: M4-05, M6-05a
Blocks: M17-11
Size: 3-4 days
Status: implemented

## Context

The server starts a grain container lazily and keeps it in
`state.containers.containersByGrainID` until restart/trash/purge
(`internal/server/main/server.go`, `ContainerSet`,
`dropGrainRuntime`). Sandstorm backgrounds idle grains and wakes them on the
next request; Tempest has `stayAwake`/`scheduledJobs` but no idle stop/wake
state. Line numbers are as of Tempest commit `9e1fb85`.

## Goal

Idle grains are suspended after a configurable timeout, release their process
and cgroup resources, and restart transparently on the next user request,
while stay-awake and scheduled-job grains stay running.

## Requirements

R1. Add settings `GRAIN_STANDBY_ENABLED` (default true), `GRAIN_STANDBY_TIMEOUT`
   (idle duration, default 30m; validate bounds), and optional per-grain
   override columns (`standbyTimeout`, `standbyDisabled`) via migration. Track
   last activity in memory per grain and expose it through DB or runtime
   state; do not write on every request (rate-limit persistence).
R2. Define idle as no requests currently in flight (no active web-session
   request, no RPC in flight), no `stayAwake` lease, and no running scheduled
   job for the timeout. An open browser tab or idle capability connection alone
   does not defer standby indefinitely: only requests in flight hold the grain
   awake. A `stayAwake` lease must not be suspended; when it expires, allow
   suspension.
R3. Implement a periodic sweep (cancel/done lifecycle, injectable clock) that
   chooses idle grains and stops them via the existing `dropGrainRuntime` path
   and `Wait`, recording state `asleep` without deleting data. Do not hold the
   server state lock while stopping/killing; handle a request racing the sweep
   by re-checking the container/state before kill or letting the next request
   start a fresh container.
R4. On the next authorized grain request, start the container as today from
   the restored database/package state; ensure session/cookie/tab handling
   transparently reconnects (a 503/retry is acceptable only if documented, but
   prefer waking before dispatch). A suspended grain's session must not cause
   a duplicate container.
R5. Never suspend during trash/purge/backup/update/restore/transfer handling;
   when a backup or update calls `dropGrainRuntime`, the standby state is
   consistent. On server shutdown, do not try to suspend grains one by one;
   clean up normally.
R6. Add a `GRAIN_STANDBY` audit/debug event or admin counter for suspended and
   running counts; never log secrets or grain titles unnecessarily.

## Design

Add a `standbyState` in `server`/`ContainerSet` with a `lastUsed` timestamp
updated on request dispatch and an in-flight request counter (not an
indefinite open-tab/lease marker), plus a `sleeping` set.
Use the existing container factory/starter seams so tests can inject a fake
container and observe kill/wake. The sweep loop belongs next to the resource
sampler with a snapshot of its settings and a done channel; tests use a
fake clock and `t.Cleanup` restore any package vars.

## Steps

1. Add settings/migration and runtime tracking.
2. Add idle sweep and race handling.
3. Wire wake-on-request paths (web session, shell API, app RPC).
4. Add tests and docs.

## Tests

- `TestStandbySweepSuspendsIdleGrainAndReleasesContainer`.
- `TestStandbyKeepsStayAwakeGrain`.
- `TestStandbyWakesOnNextAuthorizedRequest`.
- `TestStandbySkipsActiveRequestAndBusyOperation` (an idle open tab does not
  block suspension; an in-flight request does).
- `TestStandbyTimeoutOverrideAndDisable`.
- `TestStandbySweepDoesNotHoldStateLockWhileKill`.
- `-race` test for request/sweep race.

## Legacy import parity

Migration adds nullable standby override columns to `grains`; import them from
Sandstorm only if a matching source field exists, otherwise document "defaults
apply" and add a fixture asserting NULL defaults. No mail/other table change.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Privileged sandbox tests remain env-gated; unit tests use the container factory
seam and a fake clock.

## Pitfalls

- Do not kill a grain while holding the global state lock or while a request
  is acquiring its session; use a generation/valid check.
- A stayAwake lease that keeps a grain alive forever is a leak unless it
  expires/cleans up as documented.
- Persisting `lastUsed` on every request will write-heavy the DB; throttle it.
- Do not treat an open shell tab or capability connection as permanently busy:
  only requests in flight defer standby; an idle tab must suspend normally.

## Implementation notes

Implemented 2026-12-25.

Settings and schema: `GRAIN_STANDBY_ENABLED` (bool, default true) and
`GRAIN_STANDBY_TIMEOUT` (text, default `30m`, bounded to 1m..24h) are appended
to `capnp/settings.capnp`; `settings.ParseStandbyTimeout` and
`ValidateStandbyTimeoutSeconds` in `internal/server/settings/standby.go` share
the bounds with `settings.Validate`. Migration **23**
(`upgradeGrainStandby`) adds nullable `grains.standbyTimeout` (seconds) and
`grains.standbyDisabled` (1/0). `internal/server/database/standby.go` adds
`GrainStandbyOverride`, `Tx.GrainStandby`, `Tx.SetGrainStandby` and
`Tx.AllGrainStandby` (nil fields mean NULL = server default; the sweep reads
all overrides in one read transaction). Legacy parity: Sandstorm has no
per-grain standby fields, so both columns stay NULL; `import.go` documents it,
`TestImportGrainStandbyDefault` covers it, and the parity table /
`doc/migrate-from-sandstorm.md` row is in the docs commit. No other table
changed.

Runtime: `internal/server/main/standby.go` holds `standbyState` (in-memory
`lastUsed`, `inFlight` counter, `sleeping` set, injectable `now` clock, last
sweep result and `StandbyStats` counters). `server.standbyLoop` follows the
existing cancel/done lifecycle and starts from `newServer`; `Release` stops
and waits for it before containers and the database are released (R5).
`sweepStandbyOnce` snapshots settings and running grain ids, reads overrides in
one transaction, skips disabled grains, grains with a non-zero `stayAwake`
keepalive count, grains with requests in flight and grains idle for less than
the effective timeout, then suspends through `dropGrainRuntime` and `Wait`
outside every lock (`TestStandbySweepDoesNotHoldStateLockWhileKill` uses a
blocking bootstrap releaser). The override read uses `BeginTx(ctx)` so
`Release` can unblock a sweep waiting for a database connection; the
servermain `openTestDB` test helper now pins the in-memory pool to one
connection because background loops query on their own goroutine and each
`:memory:` connection is a separate empty database. A newly seen container is
recorded as active on
the first sweep and must then be idle for a full timeout. `consider` marks the
grain sleeping before the drop, and a drop that finds no container clears the
mark. `dropGrainData` forgets all state for a trashed or purged grain.
`ContainerSet.Start`, `getWebSession` (injected factory) and the shell create
path call `markRunning`, which clears sleeping and resets last-used, so the
next authorized request wakes the grain transparently with one fresh container
and no duplicate session. `beginGrainActivity` wraps the ui-host app requests,
API-token requests, scheduled job execution, inbound mail delivery and the
powerbox picker; an idle open tab or capability connection is not tracked and
does not defer standby. Trash, purge, backup, update, restore and transfer
handling drop the container through `dropGrainRuntime` before working, so the
sweep has nothing to suspend and never races them. R6 is a debug log line per
suspension (`grainID` only, no title or secrets) plus `server.StandbyStats()`
(running/sleeping counts, last sweep time and last suspended count).

Deviations/notes: (1) last activity is kept in runtime memory only, not
persisted to the database; a restart starts with fresh activity (R1 allows DB
or runtime state), so no per-request writes exist to throttle. (2) Timeout
bounds were chosen as 1 minute to 24 hours. (3) A running scheduled job counts
as an in-flight operation via `beginGrainActivity`; the sweep itself still
wakes a sleeping grain for a due job through the normal container start path.
(4) Shell/admin bridge requests that do not touch a container are not tracked
and do not wake a grain; the shell's app iframe request does. (5)
`TestStandbyWakesOnNextAuthorizedRequest` sets a tab id because the test calls
`getWebSession` directly (the HTTP handler assigns one first).
`TestStandbyRequestSweepRace` is the `-race` run; the manual/privileged DoD
was not run (needs an installed launcher and is covered by the fake-container
seam). M17-11 reused `Tx.GrainStandby`/`SetGrainStandby`,
`settings.ParseStandbyTimeout`/`ValidateStandbyTimeoutSeconds`,
`server.StandbyStats()` and the `grainStandbyStatus`/`isSleeping` helpers
(`settings.ParseStandbyOverride`/`FormatStandbyTimeout` and
`grainRuntimeState` were added by M17-11 on top of them).

Tests: `TestStandbySweepSuspendsIdleGrainAndReleasesContainer`,
`TestStandbyKeepsStayAwakeGrain`, `TestStandbyWakesOnNextAuthorizedRequest`,
`TestStandbySkipsActiveRequestAndBusyOperation`,
`TestStandbyTimeoutOverrideAndDisable`,
`TestStandbySweepDoesNotHoldStateLockWhileKill`,
`TestStandbyRequestSweepRace` (all in `internal/server/main/standby_test.go`),
plus `TestGrainStandbyCRUD`, `TestValidateGrainStandbyTimeout`,
`TestParseStandbyTimeoutDefault` and `TestImportGrainStandbyDefault`. RED was
proven by mutating the sweep, keepalive, in-flight, override, enabled and wake
mark sites. Definition of done run: `make build`; `./scripts/run-tests.sh`;
`./scripts/doc-check.sh`.
