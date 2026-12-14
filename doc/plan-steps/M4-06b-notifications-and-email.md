# M4-06b - Email notifications and ongoing notifications

Milestone: M4 - App platform APIs
Plan item: M4.6 (part b of two; part a is `M4-06a`)
Depends on: M4-06a, M3-07a (live settings)
Blocks: M4-07
Size: 2-3 days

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
