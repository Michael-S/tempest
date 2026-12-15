# Sharing

Tempest supports two ways to give another account access to a grain:

- a **sharing link** (bearer URL; no account needed to open it);
- a **named grant** (an account id with a permission set).

Access is the union of every grant an account has for the grain from any link
it redeemed and any named grant given to it. The grain owner always has full
access. Apps declare their permissions and roles in their manifest; the share
dialog lists the app's non-obsolete permissions and roles.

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
permission resolution. A grain app connection that is already open may keep the
capability reference it was handed until the connection closes; the platform
re-checks grants on session creation and via the tie-to-user membrane on live
calls, and the share dialog's live permission subscription pushes the updated
permission set. Refer to the implementation notes in `doc/plan-steps/` for the
exact residual gap around capabilities handed to an already-open capnp
connection.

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
- **Logging in later does not merge the guest's grains into the new account.**
  Account conversion was not implemented for release 1. Grains opened as a
  guest remain accessible to the guest identity (until its cookie is cleared),
  not to the account you subsequently log in with; redeem the link while logged
  in if you want the grain on your real account.

Anonymous sessions also go through the normal session table and revocation
machinery, so logging out revokes the session and does not resurrect the guest
on the next request.
