# M4-06a - Activity feed

Milestone: M4 - App platform APIs
Plan item: M4.6 (part a of two; part b is `M4-06b`)
Depends on: M4-02a, M3-03 (identity), M1-02b (purge loop)
Blocks: M4-06b, M4-05
Size: 3-4 days

## Context

`capnp/activity.capnp` exists and is unused: `ActivityEvent` with `path`,
`thread`, `notification`, `type`, `users` (each with `identity`, `mentioned`,
`subscribed`, `canView`), `ActivityTypeDef`, `NotificationDisplayInfo`.
`SessionContext.activity` and `SandstormApi.backgroundActivity` are stubs, and
there is no feed UI or badge.

Email and ongoing notifications are `M4-06b`.

## Goal

Apps can post activity; each recipient gets a row, the shell shows a bell with
an unread count and a feed grouped by grain, and opening an item marks it read
and links back into the grain.

## Requirements

R1. Table:

```sql
CREATE TABLE IF NOT EXISTS activity (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  grainId TEXT NOT NULL, accountId TEXT NOT NULL,   -- accountId = recipient
  path TEXT NOT NULL DEFAULT '', threadPath TEXT,
  typeId INTEGER NOT NULL, title TEXT NOT NULL, body TEXT,
  createdAt INTEGER NOT NULL, readAt INTEGER
);
```

   One row per recipient (fan-out on write), because read state is per user.
R2. `SessionContext.activity`: build an `ActivityEvent` from the args, resolve
   `users[].identity` to account ids (snapshot + type-assert `identityImpl`,
   `M3-03`), and insert rows for: mentioned users, subscribers, and (when
   `notifySubscribers`/`autoSubscribeToGrain`) the grain owner. Respect
   `canView`: do not notify a user who cannot access the grain.
R3. `SandstormApi.backgroundActivity`: same, with `accountId` = owner only.
R4. `ActivityTypeDef`: check `capnp/activity.capnp:109-190` and the manifest for
   a delivery path; if there is none, fall back to `typeId` + a generic title.
   Do not invent a schema change.
R5. Shell: a notification bell with an unread count, a feed page grouped by
   grain, mark-read on open, and click-through to `grain/<id><path>`.
   Poll `UserSession.activity @6 (since :UInt64) -> (events, next)` every 30s
   (websockets would be nicer; polling is acceptable and simpler).
R6. Retention: delete activity older than 90 days (piggyback on the purge loop
   from `M1-02b`).
R7. Filter on read as well as write: a recipient who lost access to the grain
   must not see its title or path.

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

1. `schema.go`: `activity` table (+ migration helper).
2. `queries.go`: insert/list/markRead, unread count, retention delete.
3. `internal/server/main/activity.go`: conversion + recipient resolution.
4. `session-context.go`: `Activity`; `sandstorm-api.go`: `BackgroundActivity`.
5. `capnp/external.capnp`: `UserSession.activity`, `unreadCount`.
6. Shell: bell, feed.
7. `make build`.

## Tests

- `TestActivityFanOutToMentioned`.
- `TestActivitySkipsUsersWithoutAccess`.
- `TestActivityDedupesRecipients`.
- `TestUnreadCount`.
- `TestMarkRead`.
- `TestActivityRetention`.
- `TestFeedFiltersLostAccess`.

## Legacy import parity

Sandstorm's activity log is not part of the supported export; do not import it.
Add a `M7-05` row: "activity history is not imported; it restarts empty".

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with an app that posts activity (ttrss does for new articles), the
  bell shows a count and the feed links back into the grain.

## Pitfalls

- `Identity` capabilities are not comparable; resolve to account ids immediately
  and never store the capability.
- `activity.users[].canView` is the app's claim; verify against the real
  permission model before notifying, or you leak the existence of grains.
- The feed must not leak grain titles to users who lost access: filter on read,
  not only on write.
- Fan-out on write means a busy grain writes N rows; cap the recipients per
  event (e.g. 100) and log when truncating.
