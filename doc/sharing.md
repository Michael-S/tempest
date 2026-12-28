# Sharing

Tempest supports two ways to give another account access to a grain:

- a **sharing link** (bearer URL; no account needed to open it);
- a **named grant** (an account id with a permission set).

Access is the union of every grant an account has for the grain from any link
it redeemed and any named grant given to it. The grain owner always has full
access. Apps declare their permissions and roles in their manifest; the share
dialog lists the app's non-obsolete permissions and roles.

A grain can also have per-view keyring entries created by `SessionContext.openView`:
each saved view has its own keyring id, optional title (falling back to the grain
title) and permission set, and belongs to one account's keyring. The grain's root
view is its primary entry (keyed by the grain id); dropping a saved view removes
only that entry and leaves the grain in place, while trashing or deleting the
grain hides or cascades every saved view.

The shell's grain list shows every saved view as its own row: opening a saved
view (`#/view/<viewId>`) starts the app session from that saved `UiView`
capability, and the row can be renamed or dropped (`POST /shell/api/views/...`)
without touching the grain, its container or other accounts' views. Root rows
keep the grain URLs (`#/grain/<grainId>`) and the existing grain lifecycle
actions.

Sharing remains grain-level: links and named grants attach the grain, not an
individual saved view. A saved view's Share action opens the grain's share
dialog (`#/share-grain/<grainId>?view=<viewId>`) with a visible note that
sharing applies to the whole grain; per-view sharing is a documented
limitation.

## Sharing links

A link is created from the grain's share dialog: pick a role or custom
permission set (bounded by what you hold), add an optional note, and optionally
choose an expiry (never, 1 day, 7 days, or 30 days). The link is shown once,
in the form:

```
https://<root>/#/shared/<token>
```

Only `sha256(token)` is stored, so the URL cannot be displayed again after it is
created. Redeeming a link:

- attaches the grain to the redeemer's keyring with the link's permissions
  (unioning with permissions already held);
- returns the grain immediately without needing a resync;
- rejects unknown, expired, revoked, and tampered tokens with the same message:
  "this link has expired or been revoked".

Links are per grain and can be listed and revoked from the **Shared** page
(`#/sharing`). Revoking a link stops new redemptions. It does **not** remove
access that someone already redeemed — their keyring grant remains until removed
separately. A link created with an empty permission set is allowed only when
you genuinely hold no permissions; otherwise the server refuses to create a
useless link.

An organization's "disallow outside collaboration" policy suppresses link
creation for grains owned by its members, and redemption is re-checked for
every redeemer (see [Users](users.md)).

## Named grants

The share dialog's People section lets a grain owner (or an admin) add an
account by exact email address or by handle/display-name prefix, choose a
permission set or role, and later remove the grant. Account lookup privacy:

- exact email/handle matches work for any caller;
- prefix matches on handle or display name return at most 10 results and only
  for accounts with role `user` or higher;
- email addresses are shown only to admins or for an exact address search.

Each grant is stored per `(grain, grantee, grantor)`, so two grantors can give
different permission sets to the same person and each grantor can revoke their
own. Only the owner (or an admin) may add or remove grants; a grantee cannot
re-grant. Removing a named grant takes effect on the grantee's next request or a live
session's next permission check; the recipient's grain list reflects the change
on its next load. An
organization's outside-collaboration policy refuses a grant to a non-member
when the owner's organization disallows it.

Removing a named grant does not affect a separate link-derived grant, and
revoking a link does not remove a named grant.

## Revocation timing and open capabilities

Permission changes (named grant removal, link revocation for future
redemptions, organization policy changes) are enforced on the next request /
permission resolution. A grain app connection that is already open is no
longer a blind spot: the platform tracks the capabilities it handed to the app
(session context, tied and claimed capabilities, restored saved views,
`shareCap` membranes, session `Identity`) in a per-server revocation registry
(M17-16). Removing a named grant, revoking a session, disabling or deleting an
account, dropping or deleting a saved view, and trashing or purging a grain
revoke the matching capabilities, so the app's next RPC on that connection
fails with a clear permission/revoked error rather than waiting for the
connection to close or for the 5-second tie-permission cache to expire. The
share dialog's live permission subscription still pushes the updated
permission set.

The unavoidable boundary is a call already in flight when revocation lands: it
may still complete, and the capability stays in the peer's capability table
until the connection closes (capnp cannot un-export a capability), but every
later call is refused. The tracked capability's inner references are released
at revocation. See the implementation notes in `doc/plan-steps/` and
`doc/develop/api-compat.md`.

## Inbound email addresses

When inbound mail is enabled by an administrator, each grain owner can give a
grain a public email address. Open the grain's **Settings** page and use the
**Inbound email** panel to:

- copy the current address (`<random>@<INBOUND_MAIL_DOMAIN>`);
- **Rotate address** to revoke it and create a new one — the old address stops
  resolving immediately and cannot be restored;
- **Disable address** to stop accepting mail, and **Enable address** to create
  a fresh one later.

The address is owner-only: shared viewers (named grants and link redeemers) do
not see the panel, and the owner-only routes `/grain/{id}/mailbox` (GET) and
`/grain/{id}/mailbox/rotate`, `/enable`, `/disable` (POST with the session's
`X-Tempest-CSRF` header) return 403 for anyone else. When an administrator has
disabled inbound mail server-wide, the panel explains that instead of showing
controls. Messages delivered to the address appear in the grain's inbox; see
[Configure](configure.md) for the SMTP listener and limits.

## Guest identities

A visitor who opens a share link without logging in is given a temporary
account automatically:

- The account is named "Anonymous <id>" (a short suffix derived from the
  account id), has role `visitor`, no login credential, and appears in the
  admin users list. Admins can disable or delete it like any visitor account.
- The identity persists in that browser via a 30-day cookie; the cookie is the
  identity. Clearing cookies (or logging out) discards it and a new visit mints
  a new anonymous account. At most 10 new guest accounts are minted per remote
  IP per hour; further requests get HTTP 429 until the window passes (the
  limiter is in memory and resets on restart).
- A guest can open and use shared grains (subject to organization policy) but
  cannot create sharing links; the shell hides the account-only navigation and
  the "Share access" item for guests.
- **A guest can save its progress into a named account (M17-21).** The guest
  banner and account pages offer **Save your progress**, which records a
  15-minute sealed intent. The next login (dev, email link confirmation, LDAP,
  invite signup with the checkbox, or an OAuth/OIDC/SAML provider redirect via
  the sealed auth-state cookie) carries the guest id through; after login the
  shell opens `#/account/convert`, previewing what will move and any per-grain
  conflicts. Confirming moves the guest's account-scoped rows (grains, keyring
  entries and their sturdyRefs, grants in both directions, organization
  memberships, packages, API tokens, activity, ongoing notifications, published
  sites, transfers) and re-attributes audit/settings/group-role/invite rows to
  the target, then deletes the guest account and revokes its sessions and
  capabilities in one transaction. One audit row records `account.convert` (the
  login created the target account) or `account.merge` (the target existed).
  Cancel keeps the login to the target and leaves the guest untouched; plain
  logins without the CTA or signup checkbox never merge automatically. The
  target's role never changes, and merging is refused for a disabled guest or
  a disabled target. Conflict policy: the target's existing row wins; duplicate
  keyring entries and grants union their permission strings; a grant whose
  grantee is the target is dropped; duplicate organization membership keeps the
  target row including a removal marker; published-site and notification-id
  collisions keep the target row.

Anonymous sessions also go through the normal session table and revocation
machinery, so logging out revokes the session and does not resurrect the guest
on the next request.

## API tokens

API tokens let a script or CLI reach a grain's HTTP API without a browser
session. Create one on the shell's **API tokens** page (`#/api-tokens`):

- choose a **grain** (the token reaches only that grain) or **account-wide**
  (the request names the grain);
- pick the permission set the token may use (bounded by what you hold; an
  account-wide token has no fixed set and follows your live permissions);
- optionally set an expiry in days (0 means never);
- choose one **delivery form**, `host` or `bearer`.

The plaintext token is shown once at creation; only its sha256 is stored.
A token accepts exactly one delivery form, and a token presented in the other
form is refused (never retried):

- **host**: the token is the leading host label, for example
  `https://<token>.<BASE_URL host>/path`. A grain token needs no other
  identifier; an account-wide token requires the grain header below.
- **bearer**: send `Authorization: Bearer <token>` to the root host with the
  app's path (`https://<BASE_URL host>/path`). For an account-wide token add
  `X-Tempest-Grain: <grainId>`.

A valid token request is served through the grain's HTTP API with the token's
permissions, without reading or setting any browser cookie. The shell's capnp
API and shell routes are not reachable through a token (`/_capnp-api` is 404).
Requests are limited to 600 per minute per token (429 after that); the token's
last-used time is updated at most once per minute, and every 100th request per
token writes an `apitoken.use` audit row. Revoking a token takes effect on the
next request; expired tokens, disabled accounts, trashed grains, unknown
tokens and the wrong delivery form all answer the same generic 403.

Token hosts answer CORS preflights with `Access-Control-Allow-Origin: *`
(`Allow-Headers: Authorization, Content-Type, X-Tempest-Grain`, `Max-Age:
600`), since a token host has no cookies to leak. Bearer responses on the root
host deliberately do not get a wildcard origin.

**Privacy trade-off:** a host-delivered token appears in the URL, so it is
visible in browser history, proxy logs, DNS queries and TLS SNI. For sensitive
deployments prefer the `bearer` delivery form over TLS, which keeps the token
in an HTTP header rather than the hostname. Never log tokens: audit rows and
log lines carry only a hash prefix.

```sh
curl -H 'Authorization: Bearer <token>' -H 'X-Tempest-Grain: <grainId>' \
  https://<BASE_URL host>/api/items
```

```sh
curl 'https://<token>.<BASE_URL host>/api/items'
```
