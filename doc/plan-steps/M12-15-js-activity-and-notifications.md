# M12-15 - Build the JS activity feed, bell and notification strip

Milestone: M12 - JavaScript web client migration
Plan item: M12.15
Depends on: M12-03, M12-05, M12-14
Blocks: M12-20
Size: one day
Status: planned

## Context

M12-14 provides the activity/notifications bridge endpoints. The Go shell's
behaviour is in `internal/browser/main/messages_account.go` and
`view_account.go`:

- Starting at `LoginSessionResult`, if `HasUser()`, the shell starts one poll
  chain: `LoadActivity{Since:0}`, then after each result waits
  `activityPollInterval = 30 * time.Second` and sends `LoadActivity{Since:
  ActivityNext}` (one chain per page load; navigating to `#/activity` does not
  start another).
- `ActivityResult` replaces the feed when `since == 0`, otherwise prepends new
  events de-duplicated by id and caps the feed at `activityFeedCap = 200`;
  sets `ActivityLoaded`, updates `ActivityNext`, updates `UnreadActivity`
  (a failed count leaves the previous count), and replaces
  `OngoingNotifications` only if the notification fetch succeeded.
- `MarkActivityRead` is sent on clicking an unread item (`if !entry.Read`) and
  its reply marks the item read and sets the unread count from the server.
- `DismissNotification` removes the strip entry only after the server call
  succeeds (`NotificationDismissed`).
- Views: sidebar `a.activity-bell` with `nav.activity_count` (user-only);
  `viewActivity`: header `activity.title`, loading `common.loading`, empty
  `activity.empty`, groups by grain in first-appearance order
  (`section.activity-grain` with `h3` grain title and `ul.activity-list`);
  each item `li.activity-item` (plus `activity-item--unread`) containing an
  `<a href="#/grain/<id>[/path]">` with title and `span.activity-time`
  (`YYYY-MM-DD HH:MM` local); clicking an unread item marks read and
  navigates. `viewOngoingNotifications`: `.ongoing-notifications role=status`
  with `ul.ongoing-notifications__list`, one `li.ongoing-notification` per
  entry: grain title link `#/grain/<id>`, `grain.ongoing_label` with caption
  (fallback `grain.ongoing`), and a `button.ongoing-notification__dismiss`
  (`common.dismiss`). The strip renders above page content whenever the list
  is non-empty.

## Goal

With `WEBUI_SHELL=js`, a logged-in user has a working unread bell, a 30 s
activity+notification poll chain started once at login, an activity feed page
grouped by grain with mark-read on click/navigation, and the ongoing
notification strip with dismiss, matching the existing classes/strings and
state rules.

## Requirements

R1. State/actions:
   - State: `activityFeed`, `activityLoaded`, `activityNext`, `unreadActivity`,
     `ongoingNotifications`, `activityPolling`/generation guard.
   - Start the poll chain exactly once when bootstrap reports `hasUser` (and
     on retry after a login returns `hasUser`); visitors never poll.
   - `pollActivity(since)` fetches `GET /shell/api/activity?since=<since>` and
     `GET /shell/api/notifications` (one tick refreshes both; if the
     notifications request fails, keep the previous strip rather than
     clearing it; if the activity request fails, append an error and do not
     advance the cursor). Apply the same replace-vs-merge/cap/de-dupe rules as
     `ActivityResult`, update `ActivityNext`, `unreadActivity`,
     `activityLoaded`; schedule the next tick in 30 s via `setTimeout` after
     completion (never overlap).
   - `markActivityRead(id)` posts `POST /shell/api/activity/read` with
     `{"ids":[id]}`, sets that entry `read=true` and updates
     `unreadActivity` from the reply; called only for unread entries and after
     navigation begins (optimistic navigation is fine, error appends).
   - `dismissNotification(id)` posts
     `POST /shell/api/notifications/<encodeURIComponent(id)>/dismiss`; remove
     the entry on success, leave it and append error on failure.
   - Navigating to `#/activity` only switches focus; it must not start a
     second poll chain (match the `Navigate` comment in `message.go`).

R2. Views:
   - Sidebar bell link: `a.activity-bell href="#/activity"` labelled with
     `nav.activity_count` and `unreadActivity`; only for non-anonymous user
     sessions (see `sidebarNavLinks` gating in `view_account.go`: anonymous
     visitors return early before the activity link).
   - Ongoing strip rendered above the page content (before demo/guest banners
     or at the top as in `view.go` ordering: `viewOngoingNotifications` is
     prepended to content nodes) when non-empty; dismiss button wired.
   - `#/activity` page: exact classes/grouping/links/times as above. Use local
     time `YYYY-MM-DD HH:MM` (zero-padded) from `created` Unix seconds; empty
     and loading texts; click handler marks read when unread then lets the
     anchor navigate to `#/grain/<id>[/path]` (the path is `strings.TrimLeft`
     equivalent; empty path -> `#/grain/<id>`).
   - `activity-item--unread` class reflects `read`.

R3. Tests in `internal/server/embed/jstest/activity.test.js`:
   - poll chain starts once for a user, not at all for a guest; second tick
     uses `since=next` and never overlaps; failure keeps cursor/strip;
   - `since=0` replace vs merge de-dupe/cap behaviour (translate the Go rules);
   - bell count label, activity page groups/order/unread class/time format,
     click marks read with the endpoint payload and navigates;
   - strip renders only when non-empty, caption fallback, dismiss success vs
     failure;
   - navigating to `#/activity` does not start a second chain.

## Design

Use an async tick function with a generation counter instead of the Go tea
timer command: `setTimeout` schedules the next tick only after the current
tick's `Promise.all` settles, and a generation check drops results after a
re-bootstrap/logout (a future logout step can stop the chain). The stub DOM
in tests should provide timers or, better, expose the tick function so tests
call it directly (avoid real 30 s timers).

## Steps

1. Add the activity state/actions and polling helper.
2. Implement the bell, activity page and notification strip views.
3. Add `activity.test.js`; run the JS suite.
4. Manually smoke-test (if available): read count updates, item click marks
   read, strip dismiss; record it.
5. Run the Definition of done, commit on
   `step/M12-15-js-activity`, flip the index row, merge to `main`.

## Tests

JS: `activity.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-15: add JS activity feed, bell and notification strip` on branch
  `step/M12-15-js-activity`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Only start the poll chain for `hasUser`; a guest has no `UserSession`
  capability and the bridge returns 403. Do not poll and spam errors.
- Never overlap ticks; schedule after the request resolves. Navigation to the
  activity page must not create a second chain (the old code explicitly notes
  this in `Navigate`).
- A failed notifications fetch must leave the strip as-is; a failed activity
  fetch must not advance `activityNext`. Mirror the `NotificationsFetched`/
  `Unread: -1` semantics even though the bridge may fail the whole request:
  catch the request error and preserve prior state.
- Activity titles/bodies/captions are app-provided; render with `textContent`.
- Mark-read is idempotent server-side, but send it only for unread entries to
  match the old shell; the reply's unread count is authoritative.
