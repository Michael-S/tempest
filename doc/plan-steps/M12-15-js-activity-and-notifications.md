# M12-15 - Build the JS activity feed, bell and notification strip

Milestone: M12 - JavaScript web client migration
Plan item: M12.15
Depends on: M12-03, M12-05, M12-14
Blocks: M12-20
Size: one day
Status: implemented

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

## Implementation notes

- Status: implemented. New `internal/server/embed/shell/views/activity.js`
  owns the `#/activity` route, the `BootstrapLoaded` poll start/stop hook and
  the `MarkActivityRead` action dispatch. New
  `internal/server/embed/shell/views/notifications.js` builds the ongoing
  notification strip (stable rows keyed by id, caption fallback
  `grain.ongoing`, `grain.ongoing_label`, dismiss button) and dispatches
  `DismissNotification`. `internal/server/embed/shell/state.js` carries the
  state fields (`activityFeed`, `activityLoaded`, `activityNext`,
  `unreadActivity`, `ongoingNotifications`, `activityPolling`,
  `activityInFlight`, `activityGeneration`), the actions `startActivityPoll`,
  `stopActivityPoll`, `pollActivity`, `markActivityRead` and
  `dismissNotification`, and the result message handlers (`ActivityResult`,
  `NotificationsFetched`, `ActivityRead`, `NotificationDismissed`).
  `views/shell.js` now labels the bell from `unreadActivity` and inserts or
  removes the strip as the first `.main-ui__content` child (above the demo and
  guest banners) only when the list is non-empty; `main.js` side-effect-imports
  `views/activity.js`.
- Polling: one chain starts only from `BootstrapLoaded` when the session has
  `hasUser`; a repeat bootstrap or `Navigate` to `#/activity` keeps the running
  chain. Each tick calls `GET /shell/api/activity?since=` and
  `GET /shell/api/notifications` in one `Promise.allSettled`, guards against
  overlap with `activityInFlight`, checks a module-monotonic generation stored
  in `state.activityGeneration` before applying replies, and schedules the next
  tick with `setTimeout(…, 30000)` only after the tick settles. An activity
  failure appends the error and keeps the cursor/feed; a notifications failure
  is silent and keeps the previous strip (mirroring the wasm shell's
  `Unread: -1` / `NotificationsFetched: false` semantics). The feed applies the
  same `since == 0` replace, otherwise de-dupe-by-id merge and 200-entry cap as
  `ActivityResult`.
- Activity page: header, loading/empty text, then `.activity-feed` with
  `.activity-grain` sections in first-appearance order, `li.activity-item`
  (plus `activity-item--unread` when unread), links
  `#/grain/<id>[/path]` (leading slashes trimmed; empty path omits the suffix),
  local `YYYY-MM-DD HH:MM` timestamps. Clicking an unread item dispatches
  `MarkActivityRead` (POST `{"ids":[id]}` with CSRF) and calls `router.navigate`
  like the wasm shell; already-read items navigate without a POST. The reply
  marks the entry read and sets `unreadActivity` from the server count.
- Deviations (minor): the placeholder `state.activity = {unread, items}` from
  the earlier scaffold was replaced by the R1 field names (`unreadActivity`,
  `activityFeed`, etc.) and `shell_view.test.js` was updated to set
  `state.unreadActivity`; activity DTOs are normalised on receipt (numeric
  cursors/ids, string text fields, boolean `read`) so rendering cannot see
  odd types; the strip mounts by insert/remove at the top of the content
  container rather than staying hidden. No bridge, schema or legacy-import
  change.
- Tests: `internal/server/embed/jstest/activity.test.js` has 8 cases covering
  guest/user chain start, repeat bootstrap and navigation non-duplication,
  cursor progression and non-overlap, failed activity/notifications preserving
  cursor/strip, since=0 replace vs merge/dedupe/cap, bell label and
  loading/empty/grouped page/time format/unread class, unread click payload +
  navigation and read-click no-op, strip visibility/placement/caption fallback,
  and dismiss success/failure including `encodeURIComponent` ids. RED proven by
  ten compiling mutations (replace-vs-merge, cap, dedupe, read-click guard,
  unread class, notifications failure, overlap guard, guest start guard,
  caption fallback, dismiss failure), each failing the expected case; the guest
  start guard is duplicated in the view hook and `startActivityPoll`, so the
  guest test was proven RED by mutating both. `./scripts/run-js-tests.sh`
  passes (94 tests; baseline 86), `./scripts/run-tests.sh -count=1 -timeout 30m`
  passes, `make build` passes and `./scripts/doc-check.sh` passes (67 commands,
  300 references). The manual browser check was not run (covered by the JS
  tests). No schema change, no legacy-import parity mapping.
- `M12-16` has since been implemented; `M12-17` has since been implemented;
  `M12-18` has since been implemented; `M12-19a` and `M12-19b` have since been
  implemented; `M12-21` and `M12-22` followed and closed the M12 plan.
