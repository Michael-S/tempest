# M4-05 - SandstormApi: shareCap, shareView, stayAwake, backgroundActivity, schedule

Milestone: M4 - App platform APIs
Plan item: M4.5
Depends on: M4-03a, M4-03b, M4-06a (activity), M2-01
Blocks: nothing
Size: 4-5 days
Status: implemented (2026-12-13, `main`)

## Context

Four methods in `capnp/grain.capnp` remain stubs after `M4-03`. (A fifth,
`backgroundActivity @9`, was implemented by `M4-06a` and is listed only so this
step does not re-implement it.)

- `shareCap @2 (cap, displayInfo) -> (sharedCap, link)` - a revocable membrane
  around a capability plus a `SharingLink` the app can hand out itself.
- `shareView @3 (view) -> (sharedView, link :ViewSharingLink)` - same for a
  `UiView`, with role/permission attenuation.
- `stayAwake @7 (displayInfo, notification) -> (handle)` - keep the grain running
  with no user attached; the handle ends it.
- `backgroundActivity @9 (event)` - post an activity event not attributed to a
  user.
- `schedule @11 ScheduledJob` - run a callback later, persistently.

The plan says: implement the semantics, or return a *well-defined* "unsupported"
error per method, so apps probing them do not see raw `Unimplemented`.

## Goal

`shareView`, `stayAwake` and `schedule` work for the
compatibility matrix; `shareCap` returns a documented `Unimplemented` with a
message explaining the alternative (because almost no app uses it and a correct
membrane is a large sub-project). `backgroundActivity` already works
(`M4-06a`); it is verified here, not rebuilt.

## Requirements

R1. **shareView**: create a sharing token for the grain (`M0-04`'s
   `NewSharingToken` with the app's permissions for the view, i.e. every
   permission the view advertises minus the view's `deniedPermissions`; there
   is no user session behind `SandstormApi`, so the grain itself is the sharer),
   return
   - `sharedView`: the same `UiView` capability (permissions are enforced at
     `newSession`, not by wrapping - see the long comment in
     `capnp/grain.capnp` about why filtering wrappers are wrong)
   - `link`: a `ViewSharingLink` server whose `getRoleAssignment` returns
     `allAccess` or the selected role, and `getPetname` returns the display info
     title. Keep it in memory; it is not persistent unless the cap is.
R2. **shareCap**: return
   `exc.New(exc.Unimplemented, "SandstormApi.shareCap", "shareCap is not supported; use SessionContext.offer or shareView")`.
   Document in `doc/powerbox.md`. Do not return a fake capability. (This was
   the M4-05 behaviour; M17-14 has since replaced the stub with the
   schema-faithful in-memory revocable membrane, below.)
R3. **stayAwake**: implement a keepalive refcount in `ContainerSet`:
   - `Acquire(grainID) (handleID, error)` increments; `Release(handleID)`
     decrements
   - while the count > 0, the container is not eligible for idle shutdown.
     No idle-shutdown step exists in this plan (`M6-05` is cgroup limits and
     disk quota), so today the count is bookkeeping plus the notification; a
     future idle-shutdown step must consult `ContainerSet.KeepaliveCount`.
   - return a `Util.Handle` whose release decrements; also register the
     `OngoingNotification` in the activity feed (`M4-06b`, which owns ongoing
     notifications) so the owner can cancel it, which calls `Release`
   - non-persistent (schema says so)
R4. **backgroundActivity**: already implemented by `M4-06a` — it records the
   event against the grain owner only (`sandstorm-api.go`, `recordActivity`
   with `onlyOwner`), covered by `TestBackgroundActivityNotifiesOwner` in
   `activity_test.go`. Do not re-implement or re-test it here; running the
   existing test is enough.
R5. **schedule**: persistent scheduler.
   - table `scheduledJobs(id INTEGER PRIMARY KEY, grainId TEXT, name TEXT,
     callbackObjectId BLOB, whenNs INTEGER, slackNs INTEGER, period TEXT,
     nextRunNs INTEGER, lastRunNs INTEGER, failures INTEGER)`
   - on `schedule`: `save()` the callback (`M4-03` semantics) to get an object
     id, insert the row, compute `nextRunNs`
   - a scheduler goroutine (one per server) wakes every 30s, selects due jobs,
     ensures the grain's container is running (start it if needed), calls
     `MainView.restore(objectId)` then `Callback.run()`
   - `cancelFutureRuns = true` -> delete the row; a thrown "disconnected"
     exception -> retry with backoff; other exceptions -> increment `failures`,
     after 5 notify the owner (`M4-06b`'s ongoing notifications) and stop
   - `slack` semantics: honour `minimumSchedulingSlack` (5 min) and the
     "0 means 1/8 of the interval" rule from the schema
   - one-shot jobs delete themselves after running
R6. All five methods log at debug and must not leak capability contents.
R7. `schedule` must survive a server restart: the scheduler reads from the DB
   on startup, not from memory.

## Design

```go
type keepalive struct {
    mu sync.Mutex
    n  map[types.GrainID]int
}
```

Scheduler loop:

```go
for {
    select {
    case <-ctx.Done(): return
    case <-time.After(30 * time.Second):
        due, _ := db.DueJobs(time.Now())
        for _, j := range due { s.runJob(j) }
    }
}
```

`runJob` must not hold the state mutex while starting a container.

## Steps

1. `capnp/grain.capnp`: nothing (methods exist).
2. `internal/server/main/sharing.go`: `shareView`, `sharingLinkImpl`, `shareCap`
   stub with message.
3. `containerset.go`: keepalive refcount.
4. `internal/server/main/schedule.go`: table access, loop, job execution.
5. `schema.go`: `scheduledJobs` table.
6. `sandstorm-api.go`: wire the five methods.
7. `make build`.

## Tests

- `TestShareViewCreatesTokenWithCallerPermissions`.
- `TestShareViewLinkRoleAssignment`.
- `TestShareCapReturnsUnimplementedWithMessage` (assert the message mentions
  `offer`).
- `TestStayAwakeHandleKeepsCount` and `TestReleaseDecrements`.
- `TestStayAwakeCancelViaNotification`.
- `TestBackgroundActivityRecorded` — already satisfied by `M4-06a`'s
  `TestBackgroundActivityNotifiesOwner` (activity_test.go); do not add a
  second test over the same path.
- `TestScheduleOneShotRunsAndDeletes`.
- `TestSchedulePeriodicReschedules`.
- `TestScheduleCancelFutureRuns`.
- `TestScheduleSurvivesRestart`: insert a due row, construct a new server, run
  one tick, job executes.
- `TestScheduleMinimumSlackRejected` (slack < 5 min -> error).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with Wekan, `stayAwake` keeps it running after closing the tab;
  a scheduled job (use a test app endpoint) fires.

## Pitfalls

- `stayAwake`'s handle is `Util.Handle`, a capability; if the app drops it
  without calling `release`, the refcount leaks. Add a 24h safety expiry that
  logs a warning.
- The scheduler starting containers can cause a thundering herd at boot. Stagger
  due jobs by a few seconds each.
- `schedule` stores the callback's `AppObjectId`, which is app-defined and only
  meaningful to that app version. If the grain is upgraded (`M1-08`), the old
  object id may be invalid - `MainView.restore` will throw; treat that as
  "cancel the job" and log it, do not retry forever.
- `shareView` returning the same `UiView` capability is correct per the schema's
  design note; do not build a filtering wrapper.
- `backgroundActivity` events must not be attributed to a user; the activity
  schema has an `actor`/`users` distinction (`capnp/activity.capnp:70-107`).

## Implementation notes

Implemented on `main` (branch `step/M4-05-share-and-schedule`, fast-forwarded).
`backgroundActivity` was left exactly as `M4-06a` wrote it; its existing test is
the check (R4).

New and changed code:

- `internal/server/main/sharing.go` (new): `ShareView` (`sandstormApiImpl`,
  `sharing.go:28-102`), `ShareCap` (`:103-109`), the `ViewSharingLink` server
  `viewSharingLinkImpl` (`:161-216`) with its two `util.Assignable` value types,
  and `viewShareInfo` (`:110-134`).
- `internal/server/main/stayawake.go` (new): `keepaliveRegistry`
  (`:30-107`) and `stayAwakeRegistry` (`:109-256`).
- `internal/server/main/schedule.go` (new): `Schedule` (`:52-136`), the loop
  (`:171-200`), job execution (`:214-297`), failure/backoff bookkeeping
  (`:298-361`) and `grainMainView` (`:438-452`).
- `internal/server/main/sandstorm-api.go`: `Save` now delegates to
  `savePersistentCap` (`:70-158`), which `Schedule` reuses; `StayAwake`
  (`:383-418`) replaced its stub. `copyCapnpStruct` (`:178-189`) copies the
  object id out of the `save()` results before they are recycled.
- `internal/server/main/containerset.go`: `keepalive`/`stayAwakes` fields,
  `Acquire`/`ReleaseKeepalive`/`KeepaliveCount` (`:65-90`), and the registry is
  handed to each container's `SandstormApi`.
- `internal/server/main/server.go`: the registry wiring, `scheduleLoop` start,
  schedule stop in `Release` (`:975-986`), `stayAwakes.close()`.
- `internal/server/main/purge.go`: the hourly loop calls
  `stayAwakes.expireStale` (24 h safety expiry).
- `internal/server/database/schema.go`: `scheduledJobs` (+ `nextRunNs` index).
- `internal/server/database/scheduledjobs.go` (new): `ScheduledJob`,
  `InsertScheduledJob`, `DueScheduledJobs`, `ScheduledJobsForGrain`,
  `UpdateScheduledJobRun`, `DeleteScheduledJob`,
  `CountScheduledJobsForObject`.
- `internal/server/database/queries.go`: `PermanentlyDeleteGrain` also deletes
  `scheduledJobs` rows.
- `doc/powerbox.md`: new "shareCap and shareView (M4-05)" section (R2).

Tests (`internal/server/main/sharing_schedule_test.go`):
`TestShareViewCreatesTokenWithCallerPermissions`,
`TestShareViewAppliesDeniedPermissions`, `TestShareViewLinkRoleAssignment`,
`TestShareViewLinkDropsRevokesToken`, `TestShareCapReturnsUnimplementedWithMessage`,
`TestStayAwakeHandleKeepsCount`, `TestReleaseDecrements`,
`TestStayAwakeCancelViaNotification`, `TestStayAwakeSafetyExpiry`,
`TestScheduleOneShotRunsAndDeletes`, `TestSchedulePeriodicReschedules`,
`TestScheduleCancelFutureRuns`, `TestScheduleSurvivesRestart`,
`TestScheduleMinimumSlackRejected`. RED was proven for the revoke-on-drop and
one-shot-delete behaviours by no-op'ing each and watching its test fail.

### Deviations (numbered)

1. **The stay-awake notification was in memory only; `M4-06b` closed this.**
   R3 asks `stayAwake` to register the `OngoingNotification` "in the activity
   feed (M4-06b)", but M4-06b was unimplemented here and owned that table, the
   `dismissNotification` route and the shell strip. This step's
   `stayAwakeRegistry` keeps
   `id -> {grain, caption, notification capability}` with a 24 h safety expiry
   (the step's Pitfalls) and exposes `register`, `cancel`, `release`,
   `notifications()`. **`M4-06b` has since** made `register` take an account
   and write the `ongoingNotifications` row, made every removal path (including
   `cancel`) delete it, and added `ExternalApi.dismissNotification` and
   `UserSession.ongoingNotifications` plus the shell strip; the registry now
   also holds a `database.DB`. Still not persistent: the table is cleared at
   startup, per grain.capnp.
2. **Dropping the `ViewSharingLink` revokes the token.** grain.capnp says the
   share "is automatically revoked if `link` is discarded"; the link's
   `Shutdown` deletes the `sturdyRefs` row. The step only required the two
   getters, but a link nobody can revoke is a security hole, not a shortcut.
3. **After five failed runs the owner is told through the activity table, not
   an ongoing notification.** `notifyJobDropped` writes one owner-only
   `activity` row (M4-06a's table) naming the job and the error, then the job
   is deleted. `M4-06b` kept it that way: an ongoing notification is what an
   app registers through `stayAwake`, and the scheduler is platform code with
   no `OngoingNotification` capability to hand it. The user-facing effect is
   an entry in the bell.
4. **`ContainerSet.Release` is `ReleaseKeepalive`.** R3 named
   `Acquire(grainID)`/`Release(handleID)` on `ContainerSet`, but `Release()`
   already shuts down every container. The methods are `Acquire`,
   `ReleaseKeepalive` and `KeepaliveCount`.
5. **`shareView` honours the organization link policy.** It calls the same
   `canCreateSharingLink` check the shell's sharing UI does (M3-08), so an app
   cannot mint a link for a grain whose org disallows outside collaboration.
   The step did not mention it; allowing the RPC to bypass the policy would be
   a hole.
6. **`schedule` forgets the saved callback when the last job using it is
   deleted.** `save()` records a `sturdyRefs` row; leaving it behind would put
   a one-shot job's callback in the owner's saved-capability list forever.
   `deleteScheduledJob` counts remaining jobs for the object id and deletes the
   grain's refs when the count reaches zero. A callback shared by several jobs
   (save dedupes by object id) is kept until the last one goes.
7. **Retry policy made explicit.** A `DISCONNECTED` failure backs off from 60 s,
   doubling to a 1 h cap; any other failure counts toward the 5-failure limit
   with the same backoff. A restore failure that is not `DISCONNECTED` is
   treated as "cancel the job" (the upgrade case in the Pitfalls). Container
   start failures are not counted as job failures: they retry on the next tick.
   The tick is 30 s, one job at a time, 2 s apart (`jobStagger`).
8. **R3's "idle shutdown added in M6-05" does not exist.** M6-05 is cgroup
   limits and disk quota; no step in the plan adds idle shutdown. The keepalive
   count is implemented (`ContainerSet.Acquire`/`ReleaseKeepalive`/
   `KeepaliveCount`) and is the counter a later idle-shutdown step must consult.
9. **Trashed grains keep their jobs.** A due job for a trashed grain is skipped
   without touching its row, so a restore within the retention window restores
   its schedule; a purge deletes both (row and data).

### Legacy import parity

`M4-05` adds one table, `scheduledJobs`. A Sandstorm export carries no
scheduled jobs (the callback is an app object id, meaningful only to the app
version that produced it), so there is no mapping to write; `import.go` is
unchanged and a migrated grain starts with an empty schedule. The parity table
in `M7-05a` gained a row saying so.

### Definition of done, manual part

`./scripts/run-tests.sh` and `make build` pass. The manual checks — Wekan
staying alive after the tab closes, and a scheduled job firing in a real app —
were **not run**: they need an installed `make install` layout with the sandbox
launcher, which this tree does not have. The behaviour is covered by the unit
tests above at the `SandstormApi` seam, not by an end-to-end browser check.

### Later change: shareCap (M17-14)

`M17-14` replaced the `shareCap` `Unimplemented` stub with the schema-faithful
in-memory revocable membrane in `internal/server/main/sharecap.go` (the schema
method has only `cap` and `displayInfo`; it returns a forwarding membrane and a
petname-bearing `SharingLink`, revokes on link drop/grain trash/owner change,
applies the org link policy and writes a `capability.share` audit row, and
creates no grant or token rows). `TestShareCapReturnsUnimplementedWithMessage`
was replaced by the M17-14 tests in `sharecap_test.go`; see
`M17-14-powerbox-share-cap.md`.
