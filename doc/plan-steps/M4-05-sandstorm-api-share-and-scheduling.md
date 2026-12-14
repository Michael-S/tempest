# M4-05 - SandstormApi: shareCap, shareView, stayAwake, backgroundActivity, schedule

Milestone: M4 - App platform APIs
Plan item: M4.5
Depends on: M4-03a, M4-03b, M4-06a (activity), M2-01
Blocks: nothing
Size: 4-5 days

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
   `NewSharingToken` with the caller's permissions, or the view's
   `deniedPermissions` applied), return
   - `sharedView`: the same `UiView` capability (permissions are enforced at
     `newSession`, not by wrapping - see the long comment in
     `capnp/grain.capnp` about why filtering wrappers are wrong)
   - `link`: a `ViewSharingLink` server whose `getRoleAssignment` returns
     `allAccess` or the selected role, and `getPetname` returns the display info
     title. Keep it in memory; it is not persistent unless the cap is.
R2. **shareCap**: return
   `exc.New(exc.Unimplemented, "SandstormApi.shareCap", "shareCap is not supported; use SessionContext.offer or shareView")`.
   Document in `doc/powerbox.md`. Do not return a fake capability.
R3. **stayAwake**: implement a keepalive refcount in `ContainerSet`:
   - `Acquire(grainID) (handleID, error)` increments; `Release(handleID)`
     decrements
   - while the count > 0, the container is not eligible for the idle shutdown
     added in `M6-05`/`M4-05` (today there is no idle shutdown, so the count is
     bookkeeping plus the notification)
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
