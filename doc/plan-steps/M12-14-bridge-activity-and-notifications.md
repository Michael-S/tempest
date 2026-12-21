# M12-14 - Add the activity and ongoing-notification bridge

Milestone: M12 - JavaScript web client migration
Plan item: M12.14
Depends on: M12-02
Blocks: M12-15
Size: one day
Status: implemented

## Context

The activity feed and ongoing-notification strip are capnp `UserSession`
methods in `internal/server/main/external-api.go`:

- `Activity(since)` -> `results.Events` (id, grainId, grainTitle, path,
  threadPath, typeId, title, body, created Unix seconds, read) plus `next` (the
  highest event id returned; `activityPageLimit = 200`). Lists newest first.
- `UnreadCount()` -> count of unread activity rows.
- `MarkActivityRead(ids)` -> marks the given ids read and returns the new
  unread count (`database.Tx.MarkActivityRead` + `UnreadActivityCount`).
- `OngoingNotifications()` -> rows from `tx.OngoingNotificationsForAccount`
  (id, grainId, grainTitle, caption, created Unix seconds).
- `DismissNotification(id)` -> deletes the row only when it belongs to the
  caller's account (`tx.DeleteOngoingNotification`), then
  `s.stayAwakes.cancel(id)` if owned; unknown/foreign/already-ended ids are a
  silent no-op. The row is not exposed as a capability.

Only a user-role session has these methods (visitors get no `UserSession`);
the shell starts the poll chain from `LoginSessionResult` only when `HasUser()`
(`messages_account.go`).

## Goal

The bridge exposes JSON endpoints for the activity page/unread count, marking
activity read, listing ongoing notifications and dismissing one, with the same
user-role gate, row visibility (account-scoped) and ordering as the capnp
methods.

## Requirements

R1. Add `internal/server/main/shell_bridge_activity.go` with (all
   session-gated; mutations also CSRF; require the user role, returning 403
   JSON for a visitor/guest):

   - `GET /shell/api/activity?since=<uint64>` (default 0; reject negative or
     non-integer with 400): returns
     ```json
     {"events":[{"id":0,"grainId":"...","grainTitle":"...","path":"...",
       "threadPath":"...","typeId":0,"title":"...","body":"...",
       "created":0,"read":false}],
      "next":0,"unread":0}
     ```
     using the same database queries as `Activity`/`UnreadCount` (extract or
     reuse the existing helper; `created` Unix seconds). Do not let a failure
     of the unread query zero the count: the old shell leaves the previous
     badge on a count error (`Unread: -1` in `LoadActivity`). For the bridge
     either return an error for the whole request or make `unread` optional
     (`*int`); choose the same fail-whole-request behaviour and document it
     (simpler and honest), but keep the `next` cursor semantics (highest id
     returned, starts at `since`).

   - `POST /shell/api/activity/read` body `{"ids":[0,1]}`: marks those ids read
     for the caller's account via `tx.MarkActivityRead(accountID, ids,
     time.Now())` and returns `{"unread":N}` (the recomputed
     `UnreadActivityCount`). Empty ids is a no-op returning the current count.

   - `GET /shell/api/notifications`: returns
     `{"notifications":[{"id":"...","grainId":"...","grainTitle":"...",
     "caption":"...","created":0}]}` using
     `tx.OngoingNotificationsForAccount(accountID)`, ordered as the database
     returns (mirror the capnp method).

   - `POST /shell/api/notifications/{id}/dismiss`: runs the same
     `tx.DeleteOngoingNotification(accountID, id)` and `s.stayAwakes.cancel(id)`
     only when owned (reuse a helper extracted from `DismissNotification`);
     returns 200 `{}` for owned, unknown, foreign and already-ended ids alike.

R2. Do not change the capnp `UserSession` methods or `ExternalApi.dismissNotification`;
   share the underlying code via helpers where extraction is simple.

R3. Tests in `internal/server/main/shell_bridge_activity_test.go`:
   - `TestShellActivity`: seed unread and read events for two accounts; assert
     ordering, all DTO fields, `next`, `unread`; since cursor returns only newer
     events; visitor 403.
   - `TestShellMarkActivityRead`: marks ids, returns updated unread count, a
     second call is idempotent, another account's id is not marked/visible.
   - `TestShellNotifications`: list fields/order; dismiss removes only the
     caller's notification and calls the stay-awake cancel seam (observe via
     existing test seam or assert the row is gone and a second dismiss is a
     no-op); visitor 403.

R4. Document endpoints/DTOs in `doc/develop/shell-bridge.md`.

## Design

These endpoints are direct adapters; the only security-sensitive pieces are
the account scoping and the user-role gate. Account ids come from the session
credential (`tx.CredentialAccount`), never from the request. The activity feed
cursor is an opaque `uint64`; treat an unparseable query as 400 rather than
silently starting at 0.

## Steps

1. Add the helper extraction and the four handlers/routes.
2. Add the Go tests and doc section.
3. Run the Definition of done, commit on
   `step/M12-14-bridge-activity`, flip the index row, merge to `main`.

## Tests

Named in R3: `TestShellActivity`, `TestShellMarkActivityRead`,
`TestShellNotifications`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(Activity|MarkActivityRead|Notifications)' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Commit `M12-14: add shell bridge activity and ongoing-notification endpoints`
  on branch `step/M12-14-bridge-activity`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- A guest/visitor has a live session; gate activity/notifications on the user
  role (the old shell has no `UserSession` for visitors). Returning 403 is
  correct; do not return an empty 200 the UI might treat as "no activity".
- Dismiss is account-scoped and silent for unknown ids; do not turn it into a
  404 (the app may cancel between polls, and the old RPC deliberately no-ops).
  On dismissal, call `stayAwakes.cancel(id)` only when the row was owned and
  deleted; otherwise a foreign app's keepalive could be released.
- `next` must advance only to the highest id returned, not to the current
  server time/max; the cursor contract is documented in `capnp/external.capnp`.
- `created` is Unix seconds; zero stays zero (JS renders unknown/epoch handling
  later), and `typeId` is uint16 - JSON numbers are safe for these.
- Do not query settings inside a transaction opened for activity; no settings
  are needed here.

## Implementation notes

- Status: implemented. New `internal/server/main/shell_bridge_activity.go`
  defines the four handlers and DTOs; routes are registered in
  `shell_bridge.go` (`GET /shell/api/activity`,
  `POST /shell/api/activity/read`, `GET /shell/api/notifications`,
  `POST /shell/api/notifications/{id}/dismiss`).
- Shared helpers extracted so the capnp and bridge surfaces cannot drift:
  `listActivityPage` in `external-api.go` (used by `UserSession.activity` and
  the bridge; returns the page plus the cursor starting at `since` and
  advancing only to the highest returned id) and
  `dismissOngoingNotification` (used by `ExternalApi.dismissNotification` and
  the bridge; deletes with the account in the predicate, commits, then calls
  `stayAwakes.cancel(id)` only when a row was actually owned and deleted).
  `requireShellUserRole` in the new file gates all four handlers on
  `CredentialRole` encompassing `RoleUser` (403 JSON for visitors/guests).
- `unread` failures fail the whole activity request (the chosen R1 option)
  rather than returning a zero or stale badge. The unread count and lists are
  read in the same transaction as the role check and query, with no settings
  read inside it.
- Deviation 1 (minor validation): `since` is parsed with `strconv.ParseUint`
  and values above `MaxInt64` are rejected with 400, because activity row ids
  and `ActivityForAccount`'s `since` argument are `int64`; a larger uint64
  cursor cannot be represented and would otherwise wrap negative. Negative,
  non-integer and out-of-range values are all 400.
- Deviation 2 (minor structure): dismissal checks the user role in a short
  read transaction, rolls it back, then calls the shared helper which opens
  its own transaction; the capnp method keeps its single transaction shape
  through the same helper.
- Tests: `internal/server/main/shell_bridge_activity_test.go` with
  `TestShellActivity` (ordering, all DTO fields, next/unread, since cursor
  in the middle and at the end, malformed/negative/out-of-range since,
  account scoping, visitor 403, no-session 401),
  `TestShellMarkActivityRead` (only caller ids marked, recomputed unread,
  idempotence, empty/missing ids no-op, another account's id untouched, CSRF
  and role gates, bad body) and `TestShellNotifications` (fields/order,
  account scoping, visitor 403, owned dismiss releases the stay-awake handle
  and cancels the app, repeat/unknown ids are 200 no-ops, foreign dismiss
  leaves the row and keepalive alone, CSRF required).
- RED proven by 7 compiling mutations: role gate removed, cursor not
  advanced, mark-read account replaced, cancel on non-owned dismissal, delete
  without account predicate, mark-read CSRF check skipped, and notification
  listing using an empty account. Each failed the named tests and was
  restored.
- DoD: `go test ./internal/server/main -run
  'TestShell(Activity|MarkActivityRead|Notifications)' -count=1` passes;
  `./scripts/run-tests.sh -count=1` passes; `make build` passes;
  `./scripts/doc-check.sh` passes (67 commands, 300 references). Endpoints and
  DTOs are documented in `doc/develop/shell-bridge.md`. No manual browser
  check applies to this bridge-only step. No schema change, no legacy-import
  parity mapping. `M12-15` has since been implemented, and `M12-16` has since
  been implemented; `M12-17` has since been implemented, `M12-18` has since
  been implemented, `M12-19a` has since been implemented, and `M12-19b` has
  since been implemented; `M12-21` and `M12-22` followed and closed the M12
  plan.
