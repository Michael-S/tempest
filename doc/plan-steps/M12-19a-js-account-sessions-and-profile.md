# M12-19a - Build the JS active-sessions and account-profile pages

Milestone: M12 - JavaScript web client migration
Plan item: M12.19a
Depends on: M12-03
Blocks: M12-19b, M12-20
Size: one day
Status: planned

## Context

These two pages already use root-host JSON HTTP routes (no capnp):

- `GET /account/sessions` -> `{"sessions":[{id, idPrefix, current, createdAt,
  lastSeenAt, userAgent, remoteAddr}]}` with the current session first.
- `POST /account/sessions/{id}/revoke`; `POST /account/sessions/revoke-all`
  (both redirect/JSON; the shell uses fetch and reloads the list; the old
  shell shows `confirm` prompts `sessions.revoke_confirm` and
  `sessions.revoke_all_confirm`).
- `GET /account/profile` -> `{"displayName", "handle", "pronouns", "avatarUrl",
  "emailNotifications"}`.
- `POST /account/profile` JSON with the same fields; server validates
  (`handle`/`displayName` rules) and returns a specific `{"error": ...}` on
  validation failure.
- `POST /account/avatar` multipart form field `image` (no Content-Type set by
  the client; browser sets the boundary); success means refresh the profile
  so the new avatar URL is picked up. Avatar URL is stable with
  `Cache-Control: max-age=3600`, so the shell appends `?v=<counter>` after an
  upload (`AvatarVersion`).

Go shell behaviour/views:

- `internal/browser/main/messages_account.go`: `LoadAccountSessions`,
  `RevokeAccountSession`, `RevokeAllAccountSessions`, local removal of a
  revoked row (`AccountSessionRevoked`) before/with the refresh.
- `internal/browser/main/profile.go`: `AccountProfile` state,
  `LoadAccountProfile`, `EditAccountProfileField` (fields `displayName`,
  `handle`, `pronouns`, `emailNotifications`), `SaveAccountProfile` (posts JSON;
  on error sets `AccountProfileError` and clears saved; on success sets saved
  and profile), `UploadAvatar` (FormData `image`; on success bumps
  `AvatarVersion` and reloads profile; on failure sets profile error),
  `AccountProfileFailed`; view `viewAccountProfile`:
  `div.account-profile`, header `nav.account_profile`, loading
  `common.loading`, `.error-notice.account-profile__error`,
  `.account-profile__saved` (`profile.saved`), optional
  `img.account-profile__avatar` (`width=64 height=64`, alt displayName,
  src with `?v=N` when version > 0), fields with labels/inputs:
  `profile-display-name`/`name=displayName` `maxlength=64`,
  `profile-handle`/`name=handle` `maxlength=32` + help `profile.handle_help`,
  `profile-pronouns`/`name=pronouns` select options neutral/male/female/robot
  (labels `profile.pronoun_*`), `profile-email-notifications` checkbox
  `emailNotifications` + help `profile.digest_help`, `profile-avatar` file
  input `accept="image/png,image/jpeg,image/webp"` + help `profile.avatar_help`,
  and `button.account-profile__save` (`common.save`).
- `viewAccountSessions` in `view_account.go`: `div.account-sessions`, header
  `nav.active_sessions`, help `sessions.revoke_help`, loading, empty
  `sessions.empty`, `ul.account-sessions__list`, each
  `li.account-session` (plus `--current` for current) with
  `.account-session__browser` (fallback `sessions.unknown_browser`),
  `.account-session__id` (`sessions.session_id` with prefix),
  optional `.account-session__address`, signed-in/last-seen lines
  (`sessions.signed_in`, `sessions.last_seen`, local `YYYY-MM-DD HH:MM`),
  `.account-session__current` (`sessions.this_device`) for current, otherwise
  `button.account-session__revoke` (`common.revoke`) with confirm; when any
  non-current row exists show `button.account-sessions__revoke-all`
  (`sessions.revoke_all`) with confirm.

## Goal

With `WEBUI_SHELL=js`, `#/account/sessions` lists live sessions and revokes
one or all others, and `#/account/profile` loads/edits/saves the profile and
uploads an avatar, with the same endpoints, payloads, confirm texts, classes
and error handling.

## Requirements

R1. Sessions page:
   - State `accountSessions`, `accountSessionsLoaded`; on route enter load
     `GET /account/sessions` (same-origin credentials); fill rows and flag.
   - Render exact classes/fields above; time fields from RFC3339 strings
     (existing route sends strings) rendered in local time
     `YYYY-MM-DD HH:MM`, empty/zero time omitted (match `time.IsZero` behavior;
     treat empty string as zero). Session ids are only displayed as
     `idPrefix` plus the full id used in the revoke request; never put the
     full current id in text.
   - Revoke one: confirm `t("sessions.revoke_confirm", idPrefix)` then POST
     `/account/sessions/{encodeURIComponent(id)}/revoke`, remove the row
     locally and reload the list; error appends.
   - Revoke all: confirm `t("sessions.revoke_all_confirm")` then POST
     `/account/sessions/revoke-all`, reload; the current session remains.
   - Visitor behavior: the old route is account-only; if `!hasUser`, the
     sidebar hides the link. If reached anyway, show the visitor notice/error
     pattern used by the old shell (server returns 401/403; render the error
     and no stale rows).

R2. Profile page:
   - State `accountProfile` (`displayName`, `handle`, `pronouns`, `avatarUrl`,
     `emailNotifications`), `accountProfileLoaded`, `accountProfileError`,
     `accountProfileSaved`, `avatarVersion`; on route enter GET profile.
   - Field edits update local state and clear saved/error (matching
     `EditAccountProfileField`). Pronouns select values exactly
     `neutral|male|female|robot`.
   - Save: POST `/account/profile` with JSON of the five fields (booleans as
     JSON booleans); success sets `saved` and refreshes profile; failure sets
     the server's `error` message inline and clears saved (specific message,
     not a generic network text, when the body has `error`).
   - Avatar upload: file input change (guard files length > 0) builds
     `FormData` with field `image`, POST `/account/avatar` without manually
     setting Content-Type (browser boundary); success increments
     `avatarVersion` and reloads profile; failure sets profile error.
   - Render the exact classes/labels/attrs above; avatar `src` appends
     `?v=<avatarVersion>` only when version > 0 (use `&`/`?` correctly if the
     URL already has a query; profile URL is expected query-less but handle
     both). Do not render avatar when url empty.
   - Visitor behavior: account pages are user-only; sidebar hides them for
     `isAnonymous`; render an error/notice without crashing if reached.

R3. Tests in `internal/server/embed/jstest/account_pages.test.js`:
   - sessions list rendering/current row/no revoke on current, revoke-one and
     revoke-all payloads/confirms/reload, empty/loading/error;
   - profile load/edit/save payload and error/saved states, pronouns options,
     avatar version query, FormData field name, upload success/failure;
   - visitor gating/no stale rows.

## Design

These are existing JSON routes; use the same `apiFetch` wrapper (or a plain
fetch helper for FormData) with `credentials: "same-origin"`. The bridge's CSRF
requirement does not apply to these legacy routes, but sending the stored
`X-Tempest-CSRF` header is harmless; do not fail if bootstrap has not been
done because these routes are only reached after bootstrap anyway. Mirror the
`fetchJSONEndpoint` error extraction: parse `{"error":...}`, otherwise use a
localized fallback; a network failure uses `errors.request_failed`.

## Steps

1. Add sessions state/view/actions and wire `#/account/sessions`.
2. Add profile state/view/actions (including avatar upload) and wire
   `#/account/profile`.
3. Add `account_pages.test.js`; run the JS suite.
4. Manually smoke-test (if available): revoke a second session, edit/save
   profile, upload avatar; record it.
5. Run the Definition of done, commit on
   `step/M12-19a-js-account-pages`, flip the index row, merge to `main`.

## Tests

JS: `account_pages.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-19a: add JS active sessions and account profile pages` on branch
  `step/M12-19a-js-account-pages`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- The avatar upload must not set `Content-Type` yourself; the browser must add
  the multipart boundary. Send the `FormData` directly as the body.
- Session revocation must not revoke the current session via the single-row
  button (the old view omits the button on current); the server's revoke-all
  keeps the current session.
- Profile save errors are field validation messages from the server; show the
  server text verbatim, not a generic failure, so the user can fix the input.
- `emailNotifications` is a boolean in JSON, not the string "true"/"false"
  that the old Go model stored internally; convert at the boundary.
- The sessions list timestamps are RFC3339 strings from the existing route;
  parse with `Date` and render local time; an unparseable/empty value should
  be omitted, not rendered as "Invalid Date".
- Do not put full session ids in the DOM text; only use them in the request
  path. `idPrefix` is what the old view shows.
