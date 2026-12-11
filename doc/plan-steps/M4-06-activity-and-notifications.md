# M4-06 - Activity feed and notifications

Milestone: M4 - App platform APIs
Plan item: M4.6
Depends on: M4-03, M4-02
Blocks: M4-05, M4-07, M5-07
Size: 5-6 days

## Context

`capnp/activity.capnp` exists and is unused: `ActivityEvent` with `path`,
`thread`, `notification`, `type`, `users` (each with `identity`, `mentioned`,
`subscribed`, `canView`), `ActivityTypeDef`, `NotificationDisplayInfo`,
`OngoingNotification`.

`SessionContext.activity` and `SandstormApi.backgroundActivity` are stubs. There
is no notification UI, no badge, no email.

## Goal

Apps can post activity; the owner sees a feed and a badge; mentioned users get a
notification; an optional email digest is sent when SMTP is configured. Ongoing
notifications (e.g. "recording") appear and can be dismissed.

## Requirements

R1. Tables:

```sql
CREATE TABLE IF NOT EXISTS activity (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  grainId TEXT NOT NULL, accountId TEXT NOT NULL,   -- accountId = recipient
  path TEXT NOT NULL DEFAULT '', threadPath TEXT,
  typeId INTEGER NOT NULL, title TEXT NOT NULL, body TEXT,
  createdAt INTEGER NOT NULL, readAt INTEGER
);
CREATE TABLE IF NOT EXISTS ongoingNotifications (
  id TEXT PRIMARY KEY, grainId TEXT NOT NULL, accountId TEXT NOT NULL,
  caption TEXT NOT NULL, createdAt INTEGER NOT NULL
);
```

   One `activity` row per recipient (fan-out on write), because read state is
   per user.
R2. `SessionContext.activity`: build an `ActivityEvent` from the args, resolve
   `users[].identity` to account ids (snapshot + type-assert `identityImpl`,
   `M3-03`), and insert rows for: mentioned users, subscribers, and (when
   `notifySubscribers`/`autoSubscribeToGrain`) the grain owner. Respect
   `canView`: do not notify a user who cannot access the grain.
R3. `SandstormApi.backgroundActivity`: same, with `accountId` = owner only.
R4. `ActivityTypeDef`: the app defines types via `ViewInfo`? No - types come from
   the package manifest's `viewInfo`? Check `capnp/activity.capnp:109-190` and
   the manifest; if there is no delivery path, fall back to `typeId` + a generic
   title. Do not invent a schema change.
R5. Shell: a notification bell with an unread count, a feed page grouped by
   grain, mark-read on open, and click-through to `grain/<id><path>`.
   Poll `UserSession.activity @6 (since :UInt64) -> (events, next)` every 30s
   (websockets would be nicer; polling is acceptable and simpler).
R6. `SessionContext.getSharedPermissions`-style subscription is not needed here.
R7. Email: if `SMTP_*` is configured and the user has an `email` credential,
   send at most one email per hour per user, batching unread mentions. Template
   is plain text; include the grain title, the actor's display name, and a link.
   Opt-out flag on the account (`accounts.emailNotifications INTEGER DEFAULT 1`).
R8. Ongoing notifications: `stayAwake` (`M4-05`) registers one; the shell shows
   a dismiss button that calls `ExternalApi.dismissNotification(id)`, which
   releases the stay-awake handle.
R9. Retention: delete activity older than 90 days (piggyback on the purge loop).

## Design

Fan-out:

```go
func recordActivity(tx database.Tx, grain types.GrainID, ev activity.ActivityEvent) error {
    recipients := resolveRecipients(ev)   // mentioned ∪ subscribed ∪ owner
    for _, acct := range recipients {
        if !canView(tx, acct, grain) { continue }
        insertActivity(tx, grain, acct, ev)
    }
}
```

## Steps

1. `schema.go`: two tables + `accounts.emailNotifications`.
2. `queries.go`: insert/list/markRead, unread count, retention delete.
3. `internal/server/main/activity.go`: conversion + recipient resolution.
4. `session-context.go`: `Activity`; `sandstorm-api.go`: `BackgroundActivity`.
5. `capnp/external.capnp`: `UserSession.activity`, `unreadCount`,
   `dismissNotification`.
6. `internal/server/main/notify.go`: email batching goroutine.
7. Shell: bell, feed, dismiss.
8. `make build`.

## Tests

- `TestActivityFanOutToMentioned`.
- `TestActivitySkipsUsersWithoutAccess`.
- `TestActivityDedupesRecipients`.
- `TestUnreadCount`.
- `TestMarkRead`.
- `TestEmailBatching`: two mentions within an hour -> one email.
- `TestEmailOptOut`.
- `TestOngoingNotificationDismissReleasesStayAwake`.
- `TestActivityRetention`.

## Legacy import parity

Sandstorm's activity log is not part of the supported export; do not import it.
Add a `M7-05` row: "activity history is not imported; it restarts empty".

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with an app that posts activity (ttrss does for new articles), the
  bell shows a count, the feed links back into the grain, and an email arrives
  when SMTP is configured.

## Pitfalls

- `Identity` capabilities are not comparable; resolve to account ids immediately
  and never store the capability.
- Do not send email synchronously from the RPC handler - it blocks the app's
  call for the SMTP round trip. Queue and batch.
- `activity.users[].canView` is the app's claim; verify against the real
  permission model before notifying, or you leak the existence of grains.
- The feed must not leak grain titles to users who lost access: filter on read,
  not only on write.
- `OngoingNotification` is not persistent by design (schema comment); do not
  store the capability, store the id and re-register on restart from the app's
  `stayAwake` call.
