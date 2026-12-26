# M4-06a - Activity feed

Milestone: M4 - App platform APIs
Plan item: M4.6 (part a of two; part b is `M4-06b`)
Status: implemented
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
   Poll `UserSession.activity @5 (since :UInt64) -> (events, next)` and
   `unreadCount @6` every 30s (websockets would be nicer; polling is
   acceptable and simpler). Mark-read is `UserSession.markActivityRead @7`
   (a capnp method rather than an HTTP route; see Implementation notes).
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
5. `capnp/external.capnp`: `UserSession.activity @5`, `unreadCount @6`,
   `markActivityRead @7`, and the `ActivityInfo` struct.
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

## Implementation notes

Status: implemented in commit `M4-06a: activity feed ...` (step branch
`step/M4-06a-activity-feed`). Deviations are numbered below.

**Ordinals (correction to this step and to `M2-05`).** Cap'n Proto rejects a
skipped ordinal ("Ordinals must be sequential with no holes"), so
`UserSession @5` could not stay free for `M2-05`'s deferred `convertAnonymous`.
`activity` is therefore `@5`, `unreadCount @6`, `markActivityRead @7`
(`capnp/external.capnp:286`, `:302`, `:307`; the `ActivityInfo` struct is at
`:363`). If account conversion ever lands it appends a new ordinal after `@7`.
`Sessions` ordinals are untouched.

1. **Mark-read transport.** The step named only `activity` and `unreadCount` but
   R5 needs mark-read. It is `UserSession.markActivityRead @7`, not an HTTP
   route: the shell already holds a `UserSession`, so no new cookie/CSRF
   surface is needed. It returns the remaining unread count, so the badge
   never needs a second call.
2. **Title derivation.** `ActivityEvent` carries no title, so the stored title
   is `notification.caption`, else `thread.path`'s thread title, else the
   app's `ActivityTypeDef.verbPhrase`, else "Activity"
   (`internal/server/main/activity.go:188`). The type definitions come from
   the delivery path R4 asks about: the grain's cached
   `UiView.ViewInfo.eventTypes` (`GrainViewInfo`); a grain that never booted
   has no cached ViewInfo, and the fallback is used. `body` stays empty: the
   schema event has no body.
3. **Mentions could not arrive from a real app yet.** R2 resolves
   `activity.users[].identity` by snapshot + type-assert on `identityImpl`
   (`activity.go:147`), which is correct for any identity the platform minted,
   but no code path handed an `Identity` capability to an app at this step
   (`server.identityForAccount` existed and was unused; the powerbox picker
   offers grains only). App-driven mentions therefore resolved only once a
   contacts/powerbox-Identity feature existed; the tests inject an
   `identityImpl` directly. `M17-15` has since handed the acting user's
   `Identity` capability to apps in `UserInfo.identity`, so app-driven mentions
   of handed identities resolve end to end; a contacts/powerbox Identity source
   is still absent. `backgroundActivity` and the owner-notification
   path do not depend on it.
4. **Owner as recipient.** R2 lists the grain owner when the type sets
   `notifySubscribers` or `autoSubscribeToGrain`, and this is implemented
   literally: the owner is a recipient even when the owner is the actor. That
   is the only subscription state release 1 has. `M4-06b` did **not** add
   persisted subscriptions, so this is still the only source; it does exclude
   the actor from the *email* digest, which is the one place the distinction
   matters.
5. **`canView` is not trusted.** The app's flag is ignored for access: every
   non-owner recipient is re-checked with `lookupPermissions` and skipped on
   `ErrNoAccess` (any database error also skips), so a mention cannot leak the
   existence of a grain. Fan-out is capped at 100 recipients and logs the
   truncation (`activityRecipientCap`).
6. **Click-through honours the path.** R5 asks for `grain/<id><path>`; the
   shell previously always opened `_sandstorm-init` with `path=/`.
   `FocusGrainPath` (`internal/browser/main/message.go:2102`) records the path
   on `OpenGrain.Path`, and `viewGrainIframe` uses it, so an activity item
   lands on the event's location (the server's local-redirect check already
   accepts it).
7. **The "bell" is a nav link.** The shell ships no icon set, so the bell is
   an `Activity (N)` nav link with class `activity-bell` in the sidebar
   (`internal/browser/main/view.go:1481`), hidden for guest identities. The
   count is in the visible label, so it is also what a screen reader reads.

Post-step map:

- `internal/server/database/schema.go:437` — `activity` table and its two
  indexes (`activity_account`, `activity_createdAt`). No other schema change.
- `internal/server/database/queries.go` — `ActivityEntry`/`NewActivity`
  (around `:2897`), `InsertActivity :2928`, `activityVisibleTo :2959`,
  `ActivityForAccount :2984`, `UnreadActivityCount :3035`,
  `MarkActivityRead :3055`, `DeleteActivityBefore :3085`;
  `PermanentlyDeleteGrain` deletes the grain's activity (`:874`),
  `DeleteAccount` deletes the account's rows (`admin.go:329`).
- `internal/server/main/activity.go` — new: `recordActivity :42`,
  `accountIDForIdentity :147`, `activityTypeDef :173`, `activityTitle :188`,
  `localizedDefault :220`.
- `internal/server/main/session-context.go:309` — `Activity`.
- `internal/server/main/sandstorm-api.go:354` — `BackgroundActivity`.
- `internal/server/main/external-api.go` — `activityPageLimit :669`,
  `Activity :674`, `UnreadCount :710`, `MarkActivityRead :726`.
- `internal/server/main/purge.go:97` — `purgeActivityBefore`, called from
  `purgeLoop` with `activityRetention` (90 days).
- Shell: `internal/browser/main/message.go:2220` `activityPollInterval`
  (30 s), `LoadActivity :2230`, `ActivityResult :2321`, `MarkActivityRead
  :2365`, `ActivityRead :2398`; `LoginSessionResult.Update` starts the one
  poll chain; `Navigate` maps `#/activity` and splits the grain path.
  `viewActivity :1805` and `viewActivityItem :1851` render the feed grouped by
  grain (`view.go`). Model fields: `ActivityFeed`, `ActivityLoaded`,
  `ActivityNext`, `UnreadActivity`; `OpenGrain.Path`.

Read-side visibility (R7): `ActivityForAccount` and `UnreadActivityCount`
filter on ownership, a live keyring entry, or a grant, and skip trashed grains
(`grains.deletedAt IS NULL`); a purged grain has no join row. Read state lives
in the row, so a revoked recipient's rows simply stop being returned.

Hand-off to `M4-06b` (**now closed**): this part stored the recipient, not the
actor, and did not record whether a recipient was mentioned or merely
subscribed (R1's columns only). `M4-06b` appended `activity.actorId` and
`activity.mentioned` (with `addColumnIfMissing`) and `recordActivity` now fills
both; `UnreadMentionsForAccount` is the digest source that reads them.

Tests added (`internal/server/main/activity_test.go`): the seven named tests
(`TestActivityFanOutToMentioned`, `TestActivitySkipsUsersWithoutAccess`,
`TestActivityDedupesRecipients`, `TestUnreadCount`, `TestMarkRead`,
`TestActivityRetention`, `TestFeedFiltersLostAccess`) plus
`TestActivityNotifiesSubscribedOwner`, `TestActivityTitleFromTypeDef`,
`TestBackgroundActivityNotifiesOwner`, and
`TestActivityContextWithoutServer`. The access tests were proven red by
disabling the recipient access check and the read-side filter in one
temporary mutation (both failed), then restored.

Legacy import parity: no importable source (Sandstorm's activity log is not in
the supported export), so `import.go` is unchanged; the parity table in
`M7-05a` now says the feed restarts empty.

`./scripts/run-tests.sh` and `make build` pass (post-change), including
`GOOS=js GOARCH=wasm go build ./internal/browser/... ./cmd/webui/`. The manual
DoD item (ttrss posts activity, bell counts it and links back) was **not run**:
it needs an installed launcher and `spk`; the fan-out, cursor, read-state and
visibility paths are covered by the tests above, and the shell paths by
reading `message.go`/`view.go` (no browser run).
