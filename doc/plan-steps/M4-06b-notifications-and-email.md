# M4-06b - Email notifications and ongoing notifications

Milestone: M4 - App platform APIs
Plan item: M4.6 (part b of two; part a is `M4-06a`)
Depends on: M4-06a, M3-07a (live settings)
Blocks: M4-07
Size: 2-3 days
Status: implemented (2026-12-13, `main`). See Implementation notes.

## Context

`M4-06a` stores activity and shows the feed. This part adds the two push-like
surfaces: batched email for mentions, and ongoing notifications (e.g.
"recording") that stay visible until dismissed. `M4-05` has landed and already
registers `stayAwake` notifications in an in-memory `stayAwakeRegistry`
(`internal/server/main/stayawake.go`: `register`, `cancel`, `release`,
`notifications`, 24 h safety expiry, no database row). This part owns the
persistent surface: move that registration into the `ongoingNotifications`
table, add the dismiss route, and make the shell strip call it. The seam is
`stayAwakeRegistry.register`/`cancel`; keep the keepalive release in one place
(`cancel` calls `OngoingNotification.cancel` and then drops the keepalive).

Post-`M4-06a` shape to build on: the `activity` table has
`grainId, accountId (recipient), path, threadPath, typeId, title, body,
createdAt, readAt`. It has **no actor and no mentioned/subscribed flag** —
`M4-06a` deliberately kept R1's columns. So this part must either append
`activity.actorId` and `activity.mentioned` (append-only `addColumnIfMissing`
is enough; the legacy import parity rule does not apply to columns with no
Sandstorm source) or send a digest for all unread rows. The schema comment on
`UserSession.activity` is the read contract.

## Goal

An optional email digest is sent when SMTP is configured, at most once per hour
per user, with an opt-out; ongoing notifications appear, can be dismissed, and
release the associated stay-awake handle.

## Requirements

R1. Email: if SMTP is configured (`settings` source, `M3-07a`) and the user has
   an `email` credential, send at most one email per hour per user, batching
   unread mentions. Template is plain text; include the grain title, the
   actor's display name (which requires the `activity.actorId` column this
   part adds), and a link.
R2. Opt-out flag on the account:
   `accounts.emailNotifications INTEGER DEFAULT 1` (nullable for imported
   accounts -> treat NULL as 1).
R3. Do not send email synchronously from the RPC handler; queue per user and
   batch. A single busy user must not block other recipients.
R4. Ongoing notifications: table

```sql
CREATE TABLE IF NOT EXISTS ongoingNotifications (
  id TEXT PRIMARY KEY, grainId TEXT NOT NULL, accountId TEXT NOT NULL,
  caption TEXT NOT NULL, createdAt INTEGER NOT NULL
);
```

   Register via a server method that `stayAwake` calls (today
   `stayAwakeRegistry.register`); it returns an id/handle whose release removes
   the row and the keepalive. `M4-05` already counts the keepalive per grain
   (`ContainerSet.Acquire`/`ReleaseKeepalive`), so this part adds the row and
   the dismissal, not a second counter.
R5. Shell: show ongoing notifications with a dismiss button that calls
   `ExternalApi.dismissNotification(id)`, which removes the row and releases the
   stay-awake handle.
R6. Ongoing notifications are not persistent by design (schema comment): store
   the id, not the capability; re-register on restart only when the app calls
   `stayAwake` again.
R7. All email content and notification captions are plain text (no HTML
   injection from app-provided titles).

## Design

```go
type mailItem struct { account types.AccountID; events []activityRow }
// notify.go: ticker (1 min) drains a queue, groups by account,
// skips users emailed within the last hour, sends one plain-text message.
```

Email failures are logged with the recipient id and provider error; never log
the body or the credential.

## Steps

1. `schema.go`: `ongoingNotifications`, `accounts.emailNotifications`.
2. `queries.go`: enqueue/list/mark-emailed, ongoing insert/delete.
3. `internal/server/main/notify.go`: batching goroutine + SMTP send.
4. `capnp/external.capnp`: `dismissNotification`.
5. Shell: ongoing notification strip + dismiss.
6. `make build`.

## Tests

- `TestEmailBatching`: two mentions within an hour -> one email.
- `TestEmailOptOut`.
- `TestEmailSkipsUsersWithoutEmailCredential`.
- `TestEmailFailureDoesNotBlockOthers`.
- `TestOngoingNotificationDismissRemovesRow`.
- `TestOngoingNotificationNotRestoredOnRestart`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: with SMTP configured, mention a user and receive one email for
  multiple mentions; register an ongoing notification from a test app, dismiss
  it, and confirm it disappears.

## Pitfalls

- Do not send email synchronously from the RPC handler - it blocks the app's
  call for the SMTP round trip. Queue and batch.
- SMTP settings are live (`M3-07a`); do not capture them at startup.
- `OngoingNotification` is not persistent; do not store the capability.
- Email is a privacy surface: only send to a verified `email` credential, and
  never include data the recipient cannot currently view.

## Implementation notes

Implemented on `main` (branch `step/M4-06b-notifications-and-email`) as one
commit plus this documentation pass. `./scripts/run-tests.sh` and `make build`
pass.

### What shipped, by file

- `internal/server/database/schema.go`: `ongoingNotifications` table (as R4
  specifies, plus an index on `accountId`), `accounts.emailNotifications`
  (`INTEGER DEFAULT 1`, added in place with `addColumnIfMissing`), and
  `activity.actorId` (nullable) / `activity.mentioned`
  (`NOT NULL DEFAULT 0`), the two columns this part was told it must append.
- `internal/server/database/queries.go`: `NewActivity.ActorID/Mentioned` and
  `InsertActivity` write them; `UnreadMentionsForAccount` (digest source,
  line 3142), `UnreadActivityCount`/others unchanged;
  `InsertOngoingNotification` (3207), `OngoingNotificationsForAccount` (3226),
  `DeleteOngoingNotification` (3257, account-scoped),
  `DeleteOngoingNotificationByID` (3276, registry paths),
  `DeleteAllOngoingNotifications` (3285, startup),
  `AccountWantsEmailNotifications` (3293, NULL = on),
  `SetAccountEmailNotifications` (3308). `PermanentlyDeleteGrain` and
  `DeleteAccount` also delete `ongoingNotifications` rows.
- `internal/server/main/notify.go` (new): `notifier` with `enqueue` (91),
  `enqueueAll` (101), `run` (108, one-minute ticker), `flush` (123, one
  goroutine per account + `WaitGroup`), `sendDigest` (147), `buildDigest`
  (243), `grainLink` (287), `foldLine` (297).
- `internal/server/main/stayawake.go`: `register` now takes `accountID` and
  inserts the row (131); `insertRow`/`deleteRow` (169/185); every removal path
  (`release`, `cancel`, `expireStale`, `close`) goes through `remove` (231),
  which drops the row. `newStayAwakeRegistry` takes the `database.DB`.
- `internal/server/main/sandstorm-api.go`: `StayAwake` resolves the grain owner
  and passes it to `register`; `BackgroundActivity` passes an empty actor.
- `internal/server/main/activity.go`: `recordActivity` takes `actor` and
  returns the explicit mentions (minus the actor) for the digest; rows store
  `actorId` and `mentioned`.
- `internal/server/main/session-context.go`: `Activity` commits, then calls
  `server.notifier.enqueueAll(mentions)` — never inside the transaction.
- `internal/server/main/config.go` unchanged; the notifier calls
  `SMTPConfigFromSettings(s.settings)` per send, so SMTP stays live.
- `internal/server/main/server.go`: `notifier`/`notifyCancel`/`notifyDone`
  fields, creation in `newServer`, startup `DeleteAllOngoingNotifications`,
  and `Release` waits for the notifier before closing the database.
- `capnp/external.capnp`: `ExternalApi.dismissNotification @7` and
  `UserSession.ongoingNotifications @8`, both contiguous with what was taken
  (`ExternalApi` @0-@6, `UserSession` @0-@7). New struct
  `OngoingNotificationInfo` (`id`, `grainId`, `grainTitle`, `caption`,
  `created`). **The next free `ExternalApi` method is @8 and the next free
  `UserSession` method is @9.**
- `internal/server/main/external-api.go`: `OngoingNotifications` (754) and
  `DismissNotification` (786).
- `internal/server/main/profile.go`: `accountProfileJSON.EmailNotifications`
  and `profileUpdate.EmailNotifications`; `profileJSON` takes the flag; the
  GET and POST handlers read/write it in the same transaction as the profile.
- Shell (`internal/browser/main`): model `OngoingNotifications` and
  `OngoingNotification`; `LoadActivity` also calls `ongoingNotifications` and
  reports it on `ActivityResult` (`Notifications`, `NotificationsFetched`);
  `DismissNotification`/`NotificationDismissed` messages; the strip
  `viewOngoingNotifications` in `view.go`; the profile page gains the
  "Email me when someone mentions me" checkbox (`profile.go`).
- Legacy importer: `import.go` documents why `accounts.emailNotifications` has
  no mapping (a Sandstorm export carries no such preference; the column keeps
  its default), and `import_test.go` gains
  `TestImportAccountsWantEmailNotifications`. The `M7-05a` parity table has a
  matching row.

### Decisions (the step file left them open)

These were put to the user with `clarify`; the form timed out, so the
recommended option was taken for each (recorded here so they can be reversed
cheaply):

1. **Where the shell gets ongoing notifications.** `UserSession.ongoingNotifications
   @8`, polled by the existing 30s activity chain, rather than an
   `ExternalApi` method or a `ServerEvents` push. It reuses the poll that
   already exists, and the data is per-account and cheap.
2. **Who owns an ongoing-notification row.** The grain owner.
   `SandstormApi.stayAwake` is per-container and carries no user session, so
   the owner is the only account the platform can attribute the notification to
   — the same reasoning `backgroundActivity` uses. A collaborator who is not
   the owner does not see another user's notification.
3. **Where the email opt-out lives.** A checkbox on the existing
   `/account/profile` page, carried by the same JSON body as the rest of the
   profile, rather than a DB-only column.

### Deviations (numbered)

1. **R1's "unread mentions" is a fixed hourly window, not a server-side cron
   per user.** `flush` runs every minute; `sendDigest` re-queues an account
   whose last digest is younger than `emailMinInterval` (one hour) and sends
   once the window has passed. Rows stay unread, so nothing is lost: the late
   digest simply lists everything accumulated. `lastSent` is in memory: the
   hour floor is a spam guard, not a durable promise, and a restart can at
   worst send one extra digest.
2. **"Do not send synchronously" is met by a queue plus one goroutine per
   account per flush**, waiting on a `WaitGroup` before the flush returns. A
   slow relay for one recipient cannot delay another (R3), and a test can
   observe every send deterministically.
3. **`stayAwake` resolves the owner before registering**, so `register` gained
   an `accountID` parameter (M4-05 called it `register(grainID, caption,
   notif)`). The registry now also holds a `database.DB`.
4. **The digest excludes self-mentions**: a row is written for the actor if the
   app mentions them, but the actor is never enqueued for email. R1 says
   "batch unread mentions" without addressing this; emailing a user about
   their own action is not what the surface is for.
5. **A failed send is logged and dropped** (the rows stay unread and the next
   mention re-queues the account) rather than retried every minute: a dead
   relay would otherwise produce one error per minute per recipient forever.
6. **Header/body values are folded to one line.** R7 asks only for plain text
   (no HTML injection); the subject also carries the grain title, so a CRLF in
   it would forge mail headers. `foldLine` removes control characters from
   every interpolated value. `TestEmailBodyIsPlainText` pins this.
7. **The row is cleared at startup, not at shutdown.** R6 says notifications
   are not persistent; a crash would skip a shutdown-time clear, so
   `newServer` deletes every row before serving. This is what
   `TestOngoingNotificationNotRestoredOnRestart` asserts.
8. **Dismissal is silent for unknown/foreign ids** (R5 says "removes the row
   and releases the stay-awake handle"), because a poll that crossed the app
   cancelling must not turn a click into an error. `cancel` is the shared
   release: it tells the app first (grain.capnp), then drops the keepalive,
   then deletes the row.
9. **The importer maps nothing for the new columns or tables.** None of
   `accounts.emailNotifications`, `activity.actorId/mentioned` or
   `ongoingNotifications` has a Sandstorm source; `import.go` says so at the
   account insert, and the `M7-05a` table has the row.

### Tests added

`internal/server/main/notify_test.go`: `TestEmailBatching`, `TestEmailOptOut`,
`TestEmailSkipsUsersWithoutEmailCredential`,
`TestEmailFailureDoesNotBlockOthers`, `TestEmailBodyIsPlainText`,
`TestOngoingNotificationDismissRemovesRow`,
`TestOngoingNotificationDismissOtherAccountNoOp`,
`TestOngoingNotificationAppCancelRemovesRow`,
`TestOngoingNotificationNotRestoredOnRestart`,
`TestOngoingNotificationsListing`. `internal/server/main/profile_test.go`:
`TestProfileEmailNotificationsOptOut`.
`internal/server/database/legacy/import_test.go`:
`TestImportAccountsWantEmailNotifications`.

RED was proven by mutation: making `DeleteOngoingNotification` a no-op fails
`TestOngoingNotificationDismissRemovesRow` (row and keepalive survive), making
the opt-out check a `false &&` fails `TestEmailOptOut`, and skipping the
startup clear fails `TestOngoingNotificationNotRestoredOnRestart`.

### Definition of done status

- `./scripts/run-tests.sh` passes; `make build` passes.
- The manual check (SMTP configured, one email for multiple mentions; a test
  app registering an ongoing notification and dismissing it) was **not run**:
  it needs an installed launcher and a relay. It is covered by the tests above
  at the same seams (real `SessionContext.activity` → real notifier → fake
  relay; real `SandstormApi.stayAwake` → real registry/row → real
  `ExternalApi.dismissNotification`). The shell strip was verified by reading
  `view.go`/`message.go`, not in a browser.

### Post-step line map (as of this commit)

- `internal/server/database/queries.go`: the new methods are at 3142-3327;
  `ActivityForAccount` 3014, `UnreadActivityCount` 3065, `MarkActivityRead`
  3085, `DeleteActivityBefore` 3115. `PermanentlyDeleteGrain` gained eight
  lines in its body.
- `internal/server/main/stayawake.go`: `register` 131-168, `remove` 231-249,
  `cancel` 212-230, `expireStale` 250-274.
- `internal/server/main/notify.go`: see the ranges above.
- `internal/server/main/external-api.go`: `OngoingNotifications` 754,
  `DismissNotification` 786.
- `internal/server/main/server.go`: the notifier field block is at 139-150;
  `newServer` wiring 214-242.
