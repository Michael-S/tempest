# M17-21 - Guest account conversion and merge

Milestone: M17 - Sandstorm parity completion
Plan item: M17.21
Depends on: M2-03, M3-01, M3-02
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

Anonymous visitor accounts and keyring aggregation exist (`internal/server/
main/anonymous.go`, `database/queries_accounts.go`), and sharing links create
visitor sessions. Sandstorm lets a guest convert to a named account while
retaining grains/shares. Tempest has no `convertAnonymous`/`mergeAccounts`
equivalent. Line numbers are as of Tempest commit `a50921a`.

What exists today:

- `mintAnonymousSession` (`internal/server/main/anonymous.go`) creates a guest
  as a `visitor` account with a short profile name `"Anonymous <suffix>"`, a
  non-login credential of type `anonymous` (`types.AnonymousCredential`, via
  `AddAnonymousAccount`), a `sessions` row through `startSession`, and a 30-day
  `SameSite=Strict` cookie (`session.WriteCookieMaxAge`). `session.UserSession.
  IsAnonymous()` reports the anonymous credential. There is no separate "guest"
  column. Guests can own grains, keyring entries, grants (as owner and
  grantee), published sites, activity, transfers, private packages and org
  memberships.
- Login paths resolve/create/link the target account before writing the target
  session cookie: `completeLogin` (`internal/server/main/auth.go`) for providers
  (Google, GitHub, OIDC, SAML) and invite provider flows; `loginWithCredential`
  for dev and email-token login; `finishFormAuth` for LDAP; `handleSignupSubmit`
  for `/signup/{token}`. `completeLogin` currently returns only
  `(session.UserSession, error)`; `startSession` (`internal/server/main/
  sessions.go`) returns only `(session.UserSession, error)`; `loginWithCredential`
  returns only `bool`. All login handlers write the target cookie and redirect to
  `/` themselves.
- The guest cookie is `SameSite=Strict`, so it is **not** sent on cross-site
  provider/SAML callbacks. Provider flows carry state in a sealed
  `SameSite=Lax` cookie: `internal/server/auth/state.go` (`WriteStateCookie`/
  `ReadStateCookie`) over `session.AuthState` and `cookie.AuthState` in
  `internal/capnp/cookie.capnp`; `AuthState` fields end at `nonce @5`, so the next
  free ordinal is `@6`. `auth.NewState(inviteToken)` is shared by `beginAuth` and
  `beginFormAuth`, which read the invite token from the same-site request.
- The signup page (`internal/server/main/invites.go`, `templates/signup.html`,
  `signupPageData`) has no guest-conversion controls. Its provider links are
  `/login/{{.Type}}?invite={{$.Token}}`.
- Schema (from `internal/server/database/migrations.go` and later migrations;
  next free migration version is **26**): accounts(id, role, profile,
  disabledAt, emailNotifications), credentials(accountId, login, type, scopedId,
  PK(type, scopedId)), grains(ownerId), keyringEntries(accountId, sha256,
  grainId, objectId, viewTitle, isRoot, appPermissions, UNIQUE(id, accountId),
  partial unique index on (accountId, grainId, objectId) WHERE grainId IS NOT
  NULL AND objectId IS NOT NULL), sturdyRefs(sha256 PK, ownerType, owner,
  grainId, objectId, ...), grants(grainId, granteeId, grantorId,
  appPermissions, note, createdAt, PK(grainId, granteeId, grantorId)),
  orgMembers(orgId, accountId, joinedAt, removedAt, PK(orgId, accountId)),
  invites(createdBy, usedBy), sessions(accountId), auditLog(actorId),
  activity(accountId), ongoingNotifications(id PK, grainId, accountId),
  settings(updatedBy), publishedSites(publicId PK, grainId, accountId, path,
  unique (grainId, path)), apiTokens(tokenHash PK, accountId, grainId),
  transfers(id PK, accountId), packages(ownerAccountId), groupRoleMap(
  confirmedBy).
- `database.DeleteAccount` (`internal/server/database/admin.go:316`) deletes or
  NULLs every account FK except `packages.ownerAccountId`: it refuses while
  grains remain (`ErrAccountHasGrains`) and clears credentials, sessions,
  keyring entries/userkeyring sturdyRefs, grants both directions, orgMembers,
  activity, ongoingNotifications, publishedSites, apiTokens, transfers,
  credentials, and NULLs auditLog.actorId/settings.updatedBy/
  groupRoleMap.confirmedBy/invites.createdBy/usedBy. Guest-owned private
  packages must therefore be moved before deleting the guest or the delete
  fails on the foreign key.
- Existing helpers to reuse: `tx.AccountSessionIDs(accountID)` and
  `tx.AccountDisabled(accountID)` (`database/admin.go`), `tx.AccountRole`,
  `tx.AccountProfile`, `tx.CredentialAccountID`, `s.writeAudit(tx, actor,
  action, target, detail)` (`internal/server/main/admin.go`),
  `s.revokeCapabilities(capFilter{sessionID: id})` (`capregistry.go`).
- The JS shell is the only web client. The guest banner is in
  `internal/server/embed/shell/views/shell.js` (`.guest-banner` with
  `.guest-banner__login`, both dispatch `ShowLogin`); the login form includes
  dev/email/token inputs and provider links `/login/<type>`. Account pages are
  shell routes in `views/account.js` (`account/sessions`, `account/profile`)
  backed by JSON under `/account/*`; `shell/api.js` `apiFetch` sends the
  per-session `X-Tempest-CSRF` token on every non-GET request (the server's
  `/account/*` routes currently rely on `rootOriginGate` plus the Strict cookie;
  the new conversion POSTs additionally verify the CSRF header with
  `requireShellCSRF`). `doc/sharing.md` currently states that logging in later
  does not merge a guest's grains and that conversion was not implemented for
  release 1.

Resolved design choices (all recommendations from the former
`design_choices.md` handoff, applied and deleted; do not recreate it):

1. **Explicit CTA and sealed intent cookies.** Add a "Save your progress" CTA
   to the shell guest banner and guest account notice. `POST /account/convert-intent`
   records the guest in a sealed 15-minute `tempest-convert-intent` cookie.
   Same-site logins (dev form, email-token POST, LDAP form, invite signup
   checkbox) read that intent cookie plus the live guest session cookie.
   Redirect providers (Google, GitHub, OIDC, SAML) copy the server-read guest
   account id from the same-site `/login/<type>` request into the sealed
   provider state cookie's new `guestAccountId @6` field at `beginAuth`/
   `beginFormAuth`. After any successful login with a valid guest intent, the
   server writes a sealed 15-minute `tempest-conversion-pending` cookie
   (`guestAccountId`, `targetAccountId`, `targetCreated`, `issuedAt`) and
   redirects to `/#/account/convert`. Logging in without the CTA (or without
   the signup checkbox) performs a normal login and leaves the guest account
   untouched.
2. **Confirmation in the shell.** The confirmation is the shell route
   `#/account/convert` backed by JSON endpoints `GET /account/conversion`,
   `POST /account/conversion/confirm` and `POST /account/conversion/cancel`.
   It shows a summary of what will move and any conflicts, with Convert/Merge
   and Cancel buttons. Cancel keeps the user signed in to the target account,
   leaves the guest account and resources untouched, and clears the pending
   cookie. The pending cookie expires after 15 minutes.
3. **Conflict policy (target wins, union permissions, one transaction).** Keep
   the target's existing row on collision; union `appPermissions` bit strings
   (`t`/`f` union) for duplicate keyring entries and grants; drop the guest
   duplicate and its userkeyring sturdyRef. A guest grant whose grantee is the
   target is dropped (no self-grant). Duplicate org membership keeps the target's row including its
   `removedAt`; guest private packages move to the target. A published-site
   collision on `(grainId, path)` and an ongoing-notification id collision keep
   the target row and report a conflict. The confirmation payload lists
   conflicts by grain; confirm commits all moves and the guest deletion in one
   transaction or nothing.
4. **Move every account-scoped row and attribution.** Move grains, keyring
   entries and their userkeyring sturdyRefs, both directions of grants,
   org memberships, packages ownership, API tokens, activity, ongoing
   notifications, published sites, transfers, and re-attribute `auditLog.actorId`,
   `settings.updatedBy`, `groupRoleMap.confirmedBy`, `invites.createdBy` and
   `invites.usedBy` to the target before the guest is deleted.
5. **Role safety and explicit admin merge.** Merging never changes the target
   account's role. A newly created target account keeps whatever role the
   existing login flow assigned (invite role, LDAP/group-mapped role, else
   visitor); the guest's visitor role never raises it. Explicit merge into any
   live, enabled named account is allowed, including an admin account, but
   only through the explicit confirmation page; there is no implicit merge.
   Disabled guests and disabled targets are refused; deleted targets do not
   exist.
6. **Guest disposal and session switch.** After moving rows, the same
   transaction deletes the guest account with the existing `DeleteAccount`
   conventions (no tombstone). Guest session ids are collected first; after
   commit each id is revoked in `session.Validator` (`MarkRevoked`) and its
   capabilities are revoked with `revokeCapabilities`. One audit row is written
   inside the transaction: action `account.convert` when the target account was
   created by the login that triggered conversion, `account.merge` when the
   target pre-existed; actor is the target account, target is the guest account
   id, detail holds the moved counts. The browser already holds the target
   session cookie written by the login; the old guest cookie is rejected because
   its session row is gone.

## Goal

A guest can convert to a named account (or explicitly merge into an existing
account) without losing grains they created, shares granted to them, keyring
entries, or other account-scoped resources. Conversion is initiated from the
shell guest banner or guest account notice, proves the target through the normal
login/provider/invite flow, shows a confirmation with move counts and conflicts,
offers Cancel, commits all moves atomically, switches the browser to the named
account, revokes the guest's sessions/capabilities, and audits the action.

## Requirements

R1. **Guest intent capture.** `POST /account/convert-intent` on the root host
   (session + `X-Tempest-CSRF`) accepts only a live anonymous guest session
   (`UserSession.IsAnonymous()` and `database.AccountIsAnonymous` true for the
   session account) and writes the sealed `session.ConvertIntent` cookie
   (`tempest-convert-intent`, 15-minute server-checked lifetime, `HttpOnly`,
   `SameSite=Strict`, `Secure` from `HTTPConfig.isHTTPS`). A non-guest returns
   403 `{"error":"only guest sessions can be converted"}`. It never accepts a
   client-supplied account id: the guest id comes from the live session cookie.
   `GET /account/conversion` returns 404 `{"error":"no pending conversion"}`
   when there is no pending conversion.

R2. **Carry the guest through every login path.**
   - Append `guestAccountId @6 :Text` to `cookie.AuthState` (generated code is
     gitignored) and `GuestAccountID string` to `auth.State` and
     `session.AuthState`; wire `WriteStateCookie`/`ReadStateCookie`. In
     `beginAuth` and `beginFormAuth`, when the same-site GET carries a valid
     conversion intent for the caller's live guest session, store that guest
     account id in the state cookie (`state.GuestAccountID`). Also accept the
     `?convert=1` flag on those GETs when it accompanies a live anonymous guest
     session (used by signup provider links), still resolving the guest id from
     the live session cookie, never from the query.
   - Same-site login completions (`/login/dev` POST, `/login/email/{token}`
     POST, LDAP form POST, `/signup/{token}` POST) resolve the guest from the
     live anonymous session cookie plus the sealed conversion-intent cookie.
     The email-token confirmation POST works this way even when the GET link
     arrived cross-site, because the form POST is same-site.
   - `completeLogin` must report the resolved target account id and whether it
     created a new account (`created=true` for invite and new-provider paths,
     `false` when an existing credential or verified-email-linked account was
     used). `startSession` must also return the resolved account id;
     `loginWithCredential` must return the account id and whether the credential
     was new (look up `CredentialAccountID` before `startSession`). Update the
     direct callers and tests (`saml_test.go` `completeLogin` calls,
     `capregistry_test.go`/`orgs_test.go` `startSession` calls, dev and email
     handlers).
   - After writing the target session cookie, every login path calls one helper
     `finishLoginRedirect(w, req, targetAccountID, targetCreated, guestAccountID)`:
     it clears the conversion-intent cookie, validates the guest still exists
     and is anonymous and the target is enabled, writes the sealed
     `session.PendingConversion` cookie (`tempest-conversion-pending`,
     `guestAccountId`, `targetAccountId`, `targetCreated`, `issuedAt`, 15-minute
     lifetime) and redirects to `/#/account/convert` when a guest conversion is
     pending; otherwise it redirects to `/`. A guest equal to the target never
     creates a pending conversion. Provider callbacks use `st.GuestAccountID`
     as the guest id; same-site logins use the intent/session helper.

R3. **Invite signup conversion control.** `GET /signup/{token}` renders a
   checkbox `name="convert" value="1"` labelled "Move my guest grains and shares
   into this account" when the request has a live anonymous guest session
   (`signupPageData.ConvertGuest`). `handleSignupSubmit` converts after
   creating the new account when `convert=1` and the POST still carries a live
   anonymous guest session; other error re-renders keep the field accurate.
   Provider buttons on the signup page keep `/login/<type>?invite=<token>`; a
   guest who used the shell CTA gets conversion through the intent cookie at
   `beginAuth`, while a guest who only sees the checkbox gets conversion for
   the name-signup form.

R4. **Database conversion/merge helpers in one transaction.** Add
   `internal/server/database/convert.go` with:
   - sentinel errors `ErrNotAnonymousAccount`, `ErrSelfConversion`,
     `ErrTargetDisabled`, `ErrNamedTargetRequired`, `ErrGuestDisabled`;
   - `AccountIsAnonymous(accountID) (bool, error)`: true only for an existing
     account with role `visitor` and a credential row `type='anonymous'`
     (non-login);
   - `MergeConflict{GrainID, Title, Kinds []string}` (kinds from `"keyring"`,
     `"grant"`, `"org"`, `"published"`, `"notification"`) and
     `MergeSummary` with JSON fields `grains`, `keyringEntries`, `grants`,
     `orgMembers`, `packages`, `apiTokens`, `activity`,
     `ongoingNotifications`, `publishedSites`, `transfers`, `conflicts`, plus a
     non-JSON `GuestSessionIDs []string`;
   - `PreviewAccountMerge(guestID, targetID) (MergeSummary, error)`: read-only
     counts of rows that would move and the conflict list;
   - `MergeAccountResources(guestID, targetID) (MergeSummary, error)`: moves
     the rows in the caller's transaction using the conflict policy in Design;
   - `ConvertAnonymousAccount(guestID, targetID) (MergeSummary, error)`:
     validates the source/target, calls `MergeAccountResources`, then
     `DeleteAccount(guestID)` in the same transaction, returning the summary
     including `GuestSessionIDs` collected before deletion.
   All three validate `guest != target` (`ErrSelfConversion`), guest exists and
   is anonymous (`ErrNotAnonymousAccount` / `ErrNoSuchAccount`), guest is not
   disabled (`ErrGuestDisabled`), target exists and is a named account (has at
   least one login credential; `ErrNamedTargetRequired` if anonymous) and is
   not disabled (`ErrTargetDisabled`), and return no partial changes on error.
   No SQL outside `internal/server/database/`.

R5. **Conflict and move rules (implement exactly).** Snapshot guest rows
   before mutating them so iterating over grants/keyrings cannot double-process
   a moved row.
   - **Grains:** `UPDATE grains SET ownerId = target WHERE ownerId = guest`;
     count rows moved.
   - **Keyring entries and userkeyring sturdyRefs:** for each guest entry, look
     for a target entry with the same `grainId` and `objectId` treating
     nullable object ids as equal (root entries have `objectId IS NULL` and
     `id = grainId`; do not rely on the partial unique index which excludes
     null object ids). On collision, union `appPermissions` into the target
     entry (`unionPermissions`: for each position up to the longer length, `t`
     if either side has `t`, otherwise `f`; missing positions are `f`; do not
     shorten a permission string), delete the guest entry and its userkeyring
     sturdyRef (`DELETE FROM sturdyRefs WHERE sha256 = ? AND ownerType =
     'userkeyring'`), record conflict kind `keyring` for that grain. Otherwise
     update the entry's `accountId` to target and its sturdyRef's `owner` to
     target (ownerType `userkeyring`); count moved entries.
   - **Grants:** drop rows where both grantee and grantor are the guest. For
     guest-as-grantee rows: if a target row with the same `(grainId, grantorId,
     granteeId=target)` exists, union `appPermissions` into the target row
     keeping the target's note/createdAt and delete the guest row, conflict kind
     `grant`; else update `granteeId` to target and count. For guest-as-grantor
     rows: if `granteeId == target`, delete the row (self-grant); else if a
     target row `(grainId, granteeId, grantorId=target)` exists, union
     permissions, keep the target row and delete the guest row, conflict kind
     `grant`; else update `grantorId` to target and count.
   - **Org memberships:** if the target is already a member of the org, keep
     the target's row unchanged (including `removedAt`) and delete the guest
     row, conflict kind `org`; else update `accountId` to target and count.
   - **Packages:** `UPDATE packages SET ownerAccountId = target WHERE
     ownerAccountId = guest`; count.
   - **API tokens:** update `apiTokens.accountId` to target; count.
   - **Activity:** update `activity.accountId` to target; count.
   - **Ongoing notifications:** if the target already has the same row id,
     delete the guest row and record conflict kind `notification` for its
     grain; else update `accountId` to target and count.
   - **Published sites:** if the target already has a published site for the
     same `(grainId, path)`, keep the target row and delete the guest row,
     conflict kind `published` for that grain; else update `accountId` to
     target and count.
   - **Transfers:** update `transfers.accountId` to target; count.
   - **Attribution columns:** update `auditLog.actorId`, `settings.updatedBy`,
     `groupRoleMap.confirmedBy`, `invites.createdBy` and `invites.usedBy` from
     guest to target.
   - **Guest session ids** are read with `AccountSessionIDs(guest)` before the
     guest row is deleted and returned in `MergeSummary.GuestSessionIDs`.
   Conflict entries aggregate per grain (one entry per affected grain with the
   sorted kinds) and carry the grain's current title (or the grain id when no
   title row is readable).

R6. **HTTP confirmation and confirmation endpoints.** Register on the root host
   in `internal/server/main/server.go` (next to the other `/account/*` JSON
   routes):
   - `GET /account/conversion`: requires a live session and a valid pending
     cookie for that session's account; returns 404 `{"error":"no pending
     conversion"}` for a missing/expired/mismatched cookie or a guest that is
     no longer anonymous; 403 for a disabled target. On success returns JSON
     `{"mode":"convert"|"merge","counts":{...},"conflicts":[...]}` where `mode`
     is `convert` when `PendingConversion.TargetCreated` and `merge` otherwise,
     `counts` uses the `MergeSummary` JSON names, and `conflicts` is the
     preview list.
   - `POST /account/conversion/confirm`: requires live session + `X-Tempest-CSRF`
     + matching pending cookie; begins one transaction, calls
     `ConvertAnonymousAccount`, writes one audit row in the same transaction
     (`s.writeAudit(tx, targetAccountID, action, string(guestAccountID),
     detail)`; `action` is `account.convert` for `TargetCreated` or
     `account.merge` otherwise; `detail` is
     `grains=N keyring=N grants=N orgs=N packages=N conflicts=N`), commits, then
     for every id in `GuestSessionIDs` calls `MarkRevoked` and
     `revokeCapabilities(capFilter{sessionID: id})`, clears the pending cookie,
     and returns 200 `{"ok":true,"mode":"convert"|"merge","counts":{...}}`.
     Database failures roll the whole transaction back and return 500
     `{"error":"could not convert your guest account"}`; a missing cookie is
     404; a guest that ceased to be anonymous is 409 `{"error":"guest account
     can no longer be converted"}`; a disabled target is 403.
   - `POST /account/conversion/cancel`: requires live session + `X-Tempest-CSRF`,
     clears the pending cookie idempotently, returns 200 `{"ok":true}`.
   - `POST /account/convert-intent` as R1.
   All are session-gated JSON routes (guest session accepted only by
   `convert-intent`; the others require the target session). Root origin gate
   and body limits apply; POST bodies are empty/small. The pending cookie is
   bound to `TargetAccountID == session account`, so another account's cookie
   cannot drive conversion.

R7. **Role safety and audit semantics.** Explicit merge is allowed into any
   live enabled named target, including an admin. The target's role never
   changes. A new target created by the login keeps the role that login flow
   assigned (`creationRole`: invite role, LDAP/group-mapped role, else
   visitor). Guests always have role visitor. Disabled/deleted guest or target
   accounts are rejected; a pending conversion for a target that is later
   disabled returns 403. Every confirmed conversion writes exactly one audit
   row in the conversion transaction; cancellation writes none.

R8. **Session/cookie switch and guest disposal.** Confirming deletes the guest
   account in the same transaction after moving rows, revokes all guest session
   ids in `session.Validator` and through `revokeCapabilities`, clears the
   pending cookie, and leaves the target session cookie in place (the login
   handler already wrote it; for merge the target session is the authenticated
   session). The old guest cookie must be rejected on its next use (its session
   row is gone and the validator was told). A browser that only held the old
   guest cookie may mint a fresh guest on its next bootstrap; it must not see
   the converted resources. The guest account row is not kept as a tombstone.

R9. **Shell UI and signup flow.** Add a "Save your progress" button
   (class `guest-banner__keep`, key `guest.keep_progress`) beside the guest
   banner's Log In button and in the guest notice on the account page. Clicking
   it calls `POST /account/convert-intent` and then shows the existing shell
   login form (`ShowLogin`); provider links, dev/email/LDAP forms and token
   input then proceed with conversion. Add shell route `account/convert`
   (`#/account/convert`) that loads `GET /account/conversion`, renders a
   heading, a mode-specific explanation (`convert` vs `merge`), the counts, the
   conflict list when present, a Confirm button (`Convert`/`Merge`) and Cancel.
   Confirm calls `POST /account/conversion/confirm` and on success reloads `/`
   (`window.location.assign("/")` guarded for Node tests); Cancel calls
   `POST /account/conversion/cancel` and navigates to `#/`. Missing/expired
   pending conversion (404) shows no page and navigates `#/`. The signup
   template's checkbox (R3) is wired and all new strings are added to
   `internal/browser/intl/locales/en.json` (regenerate with
   `go generate ./internal/browser/intl/...`) and any new JS literal/class/id/
   module specifier is added to `internal/server/embed/jstest/string-allowlist.
   txt`.

R10. **Tests and docs.** Implement the tests listed below (plus focused helper
   tests), update `doc/sharing.md` (replace the "logging in later does not
   merge" paragraph with the conversion/merge flow and limitations),
   `doc/users.md` (guest conversion/merge and audit actions) and
   `doc/develop/shell-bridge.md` (the new JSON endpoints and pending/intent
   cookies). No database schema change, so no legacy-import mapping (see
   Legacy import parity).

## Design

### Cookies and schema

`internal/capnp/cookie.capnp`:

- Append to `AuthState`:
  `guestAccountId @6 :Text;` — the guest account id carried through a provider
  redirect when the login started with a conversion intent, empty otherwise.
  Cookies written before this field existed unseal with an empty string.
- Add:
  ```
  struct ConvertIntent {
    guestAccountId @0 :Text;
    issuedAt @1 :Int64;   # Unix seconds; server enforces the 15 minute window
  }
  struct PendingConversion {
    guestAccountId @0 :Text;
    targetAccountId @1 :Text;
    targetCreated @2 :Bool;
    issuedAt @3 :Int64;
  }
  ```
  These are separate structs with their own ordinals; append-only rules apply
  to the existing `AuthState` (`@6` is the next free field). Generated
  `*.capnp.go` files are gitignored and regenerated by `make build`; never
  commit them.

`internal/server/session/conversion.go` adds Go payload wrappers modeled on
`session/authstate.go`: `ConvertIntent` and `PendingConversion` structs with
matching `capnp` tags, `Unseal` pointer methods, `Seal` value methods and
`CookieName()` returning `tempest-convert-intent` and
`tempest-conversion-pending`; constants `ConversionIntentTTL = 15 * time.Minute`
and `PendingConversionTTL = 15 * time.Minute`. Cookies are written with
`session.WriteCookieMaxAge` (Path `/`, HttpOnly, SameSite=Strict, Secure from
`isHTTPS`) and cleared with `session.ClearCookie`. The server always checks
`issuedAt` against `time.Now()` (a client can replay a cleared Max-Age).

### Server conversion flow

New `internal/server/main/conversion.go` (handlers + helpers; keep SQL out of
it). Helpers:

- `guestSessionAccountID(req)`: read the user-session cookie with
  `readUserSession`; return its account id only when the session is anonymous
  and a read transaction confirms `AccountIsAnonymous`; otherwise empty. Never
  creates an account and never touches the response.
- `guestConversionIntent(req)`: unseal the `ConvertIntent` cookie, enforce the
  15-minute window, and return its `GuestAccountID` only if it equals
  `guestSessionAccountID(req)`; otherwise empty.
- `finishLoginRedirect(w, req, targetAccountID, targetCreated, guestAccountID)`:
  clear the intent cookie; when `guestAccountID` is non-empty, differs from the
  target and a short read transaction confirms the guest is still anonymous and
  the target enabled, write the `PendingConversion` cookie (TTL 15 minutes) and
  redirect `/#/account/convert`; otherwise redirect `/`. Both use
  `http.StatusSeeOther`. This is the single redirect tail for dev, email, LDAP,
  provider and signup logins.

Login integration points:

- `internal/server/auth/state.go`: add `GuestAccountID` to `auth.State` and
  `session.AuthState`; copy it in `WriteStateCookie`/`ReadStateCookie`.
- `internal/server/main/auth.go`: in `beginFormAuth` and `beginAuth`, after
  `auth.NewState`, set `st.GuestAccountID` from `s.guestConversionIntent(req)`,
  or from `s.guestSessionAccountID(req)` when the query has `convert=1` (the
  flag is only a hint; the id always comes from the sealed cookie/live session).
  In `finishAuth`/`finishFormAuth`, pass the guest id from the state cookie to
  `finishLoginRedirect`.
- `completeLogin` returns `(session.UserSession, types.AccountID, bool, error)`
  (account id and `created`); `loginWithInvite` returns the same shape with
  `created=true`; `finishLogin` returns the account id; `startSession` returns
  `(session.UserSession, types.AccountID, error)`. Update all callers and the
  three `saml_test.go` calls.
- `loginWithCredential` returns `(accountID types.AccountID, created, ok bool)`
  and writes the target cookie itself; determine `created` by checking
  `CredentialAccountID` for the credential before `startSession`. Dev login
  (`server.go`) and email login (`email_login.go`) call `finishLoginRedirect`
  with `s.guestConversionIntent(req)`.
- `handleSignupSubmit` (`invites.go`) calls `finishLoginRedirect` with
  `targetCreated=true` and the guest account id from the live anonymous session
  when the checkbox value `convert` is `1`.

Pending conversion confirmation uses `database.PreviewAccountMerge` for `GET`
and `ConvertAnonymousAccount` for `POST confirm`; after commit it revokes each
guest session id and its capabilities. `POST cancel` only clears the cookie.
All POSTs verify the per-session CSRF token with `requireShellCSRF`; requests
are also subject to `rootOriginGate`.

### Database merge

`internal/server/database/convert.go` owns all SQL. `validateMerge(tx, guest,
target)` implements the R4 checks; `MergeAccountResources` snapshots guest rows
into Go slices first, applies R5 in a fixed order (grains, keyring entries,
grants, org members, packages, api tokens, activity, ongoing notifications,
published sites, transfers, attribution), and returns the same counts/conflicts
shape as `PreviewAccountMerge` (share conflict detection and count logic between
preview and merge so the confirmation shown is what commits).
`ConvertAnonymousAccount` calls `MergeAccountResources` and then
`DeleteAccount(guest)`; since grains and packages have already moved,
`DeleteAccount` succeeds and clears the anonymous credential, guest sessions,
leftover rows and any remaining accounting references. `DeleteAccount` does not
delete packages by itself, which is why package ownership must move first.
`unionPermissions` is a small unexported helper in this file with its own table
test.

### Shell and templates

`internal/server/embed/shell/views/shell.js` adds the `guest-banner__keep`
button and `state.js` gains `startGuestConversion()` (POST intent, dispatch
`ShowLogin` on success, `GuestConversionFailed` with the error otherwise).
`views/account.js` adds `registerRoute("account/convert", ...)` with a cached
view (same WeakMap pattern as sessions/profile), renders mode text, counts,
conflicts and Confirm/Cancel buttons, and `maybeLoadAccountRoute` loads the
preview on entering the route; `state.js` gains `loadAccountConversion`,
`confirmGuestConversion`, `cancelGuestConversion` and message handlers
(`ConversionPreviewLoaded`, `ConversionPreviewFailed`, `ConversionConfirmed`,
`ConversionFailed`). Confirm success reloads `/`; cancel and missing preview
navigate `#/`. The guest account notice gains a "Save your progress" button.
The signup template adds the checkbox when `.ConvertGuest`; `T` keys are added
to `en.json` and regenerated, and new DOM literals go in the JS string
allowlist.

## Steps

1. Append the `cookie.capnp` field/structs; add `session/conversion.go` wrappers
   and the `AuthState` field wiring; run `make build` to regenerate capnp Go
   code (gitignored).
2. Add `internal/server/database/convert.go` helpers, conflict/move rules,
   validation and tests.
3. Add `internal/server/main/conversion.go` handlers and helpers; wire login
   completion/redirect in `auth.go`, `sessions.go`, `email_login.go`,
   `server.go` dev login, `invites.go` signup and signup template; register
   the four `/account/*` routes in `server.go`. Update existing direct
   `completeLogin`/`startSession`/`loginWithCredential` callers and tests.
4. Add the shell CTA, `#/account/convert` page, state actions/messages,
   string allowlist and `en.json` keys; run `go generate
   ./internal/browser/intl/...`.
5. Add the named and supporting tests; prove RED with mutations on the key
   guards (pending-cookie binding, guest-anonymity check, session revocation,
   conflict union, target role guard, DeleteAccount call, conversion-intent
   match); update docs in the code commit.

## Tests

Named tests in `internal/server/main/conversion_test.go`:

- `TestGuestConversionPreservesOwnedGrainAndShare` — a guest owns a grain with
  a keyring root entry, grants access to another account, has a published site
  or package and an org membership; after convert (via login + confirm) the
  target owns them, grants still resolve for the other account, and the guest
  account row is gone.
- `TestGuestMergeMovesGrantsWithoutDuplicates` — guest and target both hold a
  grant for the same grain from the same grantor with different permission
  strings; after merge there is one row with the unioned bits and the target's
  note/createdAt; guest-granted rows move, a guest-granted-target self-grant is
  dropped, no duplicate PK rows.
- `TestGuestConversionRequiresAuthenticatedTarget` — confirm without a live
  target session returns 401; a pending cookie for another target account or
  session is rejected 404/403; `POST /account/convert-intent` refuses a
  non-guest session (403); a forged client id/guest id is never accepted.
- `TestGuestMergeCannotEscalateRole` — merging a visitor guest into a `user`
  or `admin` target leaves the target's role unchanged; a new account created
  by an invite gets the invite role and a new provider account gets visitor;
  no implicit conversion occurs on a plain login without the CTA/intent.
- `TestGuestConversionSwitchesSessionAndRejectsOldDesktopSession` — after
  confirm the target cookie reaches authenticated endpoints and sees the moved
  grains; the old guest session cookie is rejected (401/cleared) and its
  capabilities are revoked; pending cookie is cleared.
- `TestGuestMergeConflictReportedWithoutPartialCommit` — preview reports the
  keyring/grant/org/publication conflicts; a forced failure during confirm
  (e.g. a temporary SQLite trigger aborting `DELETE FROM accounts`) rolls back
  every move so both accounts and rows remain intact; a successful confirm
  commits all moves and the audit row together.

Additional tests in `internal/server/database/convert_test.go` and
`internal/server/main/conversion_test.go`:

- `TestUnionPermissions` (table: empty, `t`/`f` union, unequal lengths).
- `TestPreviewAccountMergeCounts` (counts match the rows actually moved by
  `MergeAccountResources`).
- `TestMergeHandlesAllAccountForeignKeys` (packages.ownerAccountId, transfers,
  settings.updatedBy, auditLog.actorId, groupRoleMap.confirmedBy, invites
  attribution; `DeleteAccount` is called only after packages move).
- `TestConversionPendingCookieValidation` (expired issuedAt, mismatched target,
  guest no longer anonymous).
- `TestConversionIntentRequiresLiveGuestSession` (guest session plus matching
  sealed cookie only; cross-account cookie fails).
- `TestProviderConversionCarriesGuestIDInState` (beginAuth/beginFormAuth puts
  the guest id in the sealed state cookie; callback uses it; absent without
  intent).
- `TestSignupConvertCheckbox` (checkbox rendered for a live guest, omitted
  otherwise; POST `convert=1` converts, no checkbox leaves guest untouched).
- `TestConversionRoutesRequireCSRF` (POST confirm/cancel/intent without
  `X-Tempest-CSRF` return 403).
- JS tests in `internal/server/embed/jstest/account_pages.test.js` /
  `shell_view.test.js`: guest banner keep button calls convert-intent then
  shows login; conversion page renders counts/conflicts and Confirm/Cancel
  calls the right endpoints; missing preview navigates home.

## Legacy import parity

No database schema change (no migration; next free version stays **26**) and
no new tables/columns, so `internal/server/database/legacy/import.go` is
unchanged and no `M7-05a` parity row is added. Imported accounts are already
named (login credentials, not anonymous-credential guest identities) and have no
guest-conversion history; the conversion helpers only accept anonymous source
accounts.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- The guest cookie is `SameSite=Strict` and is not sent on cross-site provider
  or SAML callbacks. The guest id must travel in the sealed `AuthState` cookie
  (`guestAccountId @6`, `SameSite=Lax` like the existing provider state) for
  redirect providers; do not try to read the guest session cookie in the
  provider callback.
- The conversion intent must be server-recorded and matched to the live guest
  session (`ConvertIntent.GuestAccountID == session account`). Never accept a
  guest id, target id or "convert" boolean from a request body/query as proof;
  `?convert=1` is only a hint and still resolves the guest from the live
  session. Clear the intent cookie on every completed login and on cancel;
  enforce the 15-minute window on `issuedAt`.
- The pending conversion cookie is bound to `TargetAccountID == session
  account`; another account cannot use it. Its `TargetCreated` flag determines
  the audit action and `mode`; do not infer mode from profile text.
- Keep the conversion move, audit row and guest delete in one transaction owned
  by the confirm handler. `MergeAccountResources`/`ConvertAnonymousAccount`
  should not call `db.Begin` themselves; callers pass `tx`. A failure must roll
  the whole thing back (no partial moves). Close any read transaction before
  beginning a write transaction, and do not read layered settings inside a
  transaction.
- `DeleteAccount` does not clear `packages.ownerAccountId`; move guest packages
  to the target before calling it or the guest delete fails on the FK. It also
  refuses while grains remain, so grains must move first. Collect
  `AccountSessionIDs(guest)` before deletion and call `MarkRevoked` /
  `revokeCapabilities(capFilter{sessionID: id})` after commit.
- `keyringEntries` has a partial unique index that excludes NULL `objectId`;
  root entries use `objectId IS NULL` and `id = grainId`. Conflict detection
  must compare nullable object ids explicitly, or root entries will collide at
  update time. `grants` has PK `(grainId, granteeId, grantorId)`; snapshot
  guest rows before updating so a moved grant is not processed twice.
- `orgMembers` PK collisions must preserve the target's row including
  `removedAt`; never resurrect a removed member by moving the guest row over
  it. Permission strings are `t`/`f` bit strings of the app's permission set;
  union by position without shortening, and keep the target's note/createdAt on
  grant collisions.
- `completeLogin`, `startSession` and `loginWithCredential` signature changes
  touch existing tests and callers: update the three `completeLogin` calls in
  `saml_test.go`, the `startSession` calls in `capregistry_test.go` and
  `orgs_test.go`, and the dev/email handlers. `handleSignupSubmit` has several
  error re-renders of `signupPageData`; keep `ConvertGuest` accurate on all of
  them and update `templates_test.go` only if a template variable list changes
  (the signup template already exists).
- Email magic-link GET from an external mail client arrives cross-site and
  carries no Strict guest/intent cookies; the conversion is decided on the
  same-site confirmation POST. Provider signup conversion requires the CTA
  intent cookie (or `?convert=1` with a live guest session) at `beginAuth`;
  the invite signup checkbox covers the name-signup POST.
- `shell/api.js` sends `X-Tempest-CSRF` only after bootstrap sets it; `/account`
  POST handlers that require it return 403 for requests without the header
  (including raw curl tests — use the bootstrap/csrf helper in tests).
  `rootOriginGate` rejects cross-site POSTs; tests using `httptest` must set the
  Origin or omit it as documented in existing origin tests.
- `doc/sharing.md` still says conversion is not implemented; update it and
  `doc/users.md`/`doc/develop/shell-bridge.md` in the code commit. New shell
  strings require `en.json` entries plus `go generate
  ./internal/browser/intl/...`, and new class/id/query literals require the JS
  string allowlist entry or `TestJSNoHardcodedStrings` fails. In `dom_stub.js`
  `button.click()` does not submit a form; tests for the signup checkbox must
  dispatch the form submit event.

## Implementation notes

Implemented on branch `step/M17-21-guest-account-conversion` (merged into
`main`).

- `internal/capnp/cookie.capnp` appends `AuthState.guestAccountId @6` and adds
  `ConvertIntent` / `PendingConversion`; the generated `cookie.capnp.go` is
  gitignored and regenerated. `internal/server/session/conversion.go` holds the
  sealed wrappers and `ConversionIntentTTL`/`PendingConversionTTL` (15 minutes).
  `auth.State`, `session.AuthState`, `WriteStateCookie` and `ReadStateCookie`
  carry `GuestAccountID`.
- `internal/server/database/convert.go` adds the sentinel errors,
  `AccountIsAnonymous`, `MergeConflict`, `MergeSummary`,
  `PreviewAccountMerge`, `MergeAccountResources` and
  `ConvertAnonymousAccount`, sharing one R5 move implementation. Preview runs
  that logic inside a SQLite savepoint and rolls it back, so the preview counts
  and conflicts equal what confirm commits and no observable row changes.
- `internal/server/main/conversion.go` adds `guestSessionAccountID`,
  `guestConversionIntent`, `guestForAuthStart`, `finishLoginRedirect`, pending
  cookie validation and the four `/account/*` handlers. `completeLogin` and
  `loginWithInvite` return `(session, accountID, created, error)`,
  `startSession` returns `(session, accountID, error)`, `loginWithCredential`
  returns `(accountID, created, ok)`; dev, email, LDAP, provider/SAML callbacks
  and signup all finish through `finishLoginRedirect`. `handleSignupSubmit`
  resolves the live guest before its transaction and keeps `ConvertGuest`
  accurate on every error re-render.
- Shell: `guest-banner__keep` "Save your progress" in the guest banner and both
  guest account notices, `#/account/convert` route/view, `state.js` actions and
  message handlers (`startGuestConversion`, `loadAccountConversion`,
  `confirmGuestConversion`, `cancelGuestConversion`), `router.js` route,
  `en.json` keys and JS allowlist entries; `templates/signup.html` renders the
  `convert` checkbox when `.ConvertGuest`.
- Docs updated: `doc/sharing.md`, `doc/users.md`, `doc/develop/shell-bridge.md`,
  `doc/roadmap.md`. No database schema change (no migration; next free version
  stays **26**), so `internal/server/database/legacy/import.go` and the
  `M7-05a` parity table are unchanged.

### Deviations

1. **Organization-membership conflicts have no grain.** R4/R5 describe
   conflicts per grain, but an org membership has no grain; the implementation
   reports it as `MergeConflict{GrainID: "", Title: <org name, or org id when
   unreadable>, Kinds: ["org"]}` while grain conflicts stay aggregated per
   grain with sorted kinds and the grain title (fallback to grain id).
2. **Guest-as-grantee from the target is also dropped as a self-grant.** R5
   specifies dropping the guest-as-grantor row whose grantee is the target;
   symmetrically, a guest-as-grantee row whose grantor is the target is dropped
   too, so a merge never creates a new target->target grant row.
3. **Published-site and notification-id collision branches are defensive.**
   `publishedSites_grain_path` is globally UNIQUE on `(grainId, path)` and
   `ongoingNotifications.id` is the primary key, so two accounts cannot hold
   the same published site and two rows cannot share a notification id. The
   merge code keeps the target row and reports the conflict if either
   invariant is ever relaxed; `TestPublishedSiteCollisionConflict` drops the
   unique index inside its test transaction to exercise the published branch,
   while the notification branch cannot be exercised without a schema change.
4. **`?convert=1` is only a hint.** At `beginAuth`/`beginFormAuth` the guest id
   always comes from the sealed intent cookie or the live guest session, never
   the query. `finishLoginRedirect` clears the intent cookie on every complete
   login, including normal logins with no guest.
5. **Provider/SAML callbacks read the guest id only from the sealed state.**
   `finishAuth`/`finishFormAuth` pass `st.GuestAccountID` to
   `finishLoginRedirect` (the Strict guest cookie is not sent cross-site);
   same-site handlers resolve it from the intent cookie plus the live guest
   session, and invite signup uses the live guest session when `convert=1`.
6. **`loginWithCredential` `created` determination.** It checks
   `CredentialAccountID` in a read-only transaction before `startSession` and
   returns the account id `startSession` resolves from `CredentialAccount`.

### Tests

- `internal/server/database/convert_test.go`: `TestUnionPermissions`,
  `TestPreviewAccountMergeCounts`, `TestMergeHandlesAllAccountForeignKeys`,
  `TestConvertValidationErrors`, `TestAccountIsAnonymous`,
  `TestPublishedSiteCollisionConflict`.
- `internal/server/main/conversion_test.go`:
  `TestGuestConversionPreservesOwnedGrainAndShare`,
  `TestGuestMergeMovesGrantsWithoutDuplicates`,
  `TestGuestConversionRequiresAuthenticatedTarget`,
  `TestGuestMergeCannotEscalateRole`,
  `TestGuestConversionSwitchesSessionAndRejectsOldDesktopSession`,
  `TestGuestMergeConflictReportedWithoutPartialCommit`,
  `TestConversionPendingCookieValidation`,
  `TestConversionIntentRequiresLiveGuestSession`,
  `TestProviderConversionCarriesGuestIDInState`,
  `TestSignupConvertCheckbox`, `TestConversionRoutesRequireCSRF`.
- JS tests in `internal/server/embed/jstest/shell_view.test.js` and
  `account_pages.test.js` cover the guest CTA (intent POST then login), the
  conversion page (modes, counts, conflicts, confirm reload, cancel and
  missing-preview navigation) and the guest account notice CTA.
- RED proven by seven mutations: pending-cookie target binding, guest-anonymity
  check, guest-session revocation, keyring permission union, target-role
  preservation, the `DeleteAccount` call and conversion-intent/session match.
  The restored tree passes `make build`, `./scripts/run-tests.sh -count=1
  -timeout 30m`, `./scripts/run-js-tests.sh` (190 pass) and
  `./scripts/doc-check.sh`; the manual browser/launcher DoD was not run and is
  covered by the Go and JS tests.
