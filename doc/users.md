# Users, roles, invites, and organizations

Tempest accounts have one of three roles:

- **visitor** — can view and interact with grains shared with them; cannot
  install apps or create grains, and cannot create sharing links unless they own
  the grain.
- **user** — can additionally install apps (privately for themselves), create
  grains, and create sharing links.
- **admin** — full server administration: the `/admin` pages, global package
  installs, user management, organizations, and settings.

A new account created by a plain dev login or an unredeemed invite falls back to
`visitor`; an invite carries the role it was created with. Anonymous guests are
visitor accounts with no login credential (see [Sharing](sharing.md)).

## Guest conversion and merge

A guest identity can be converted into a named account (or explicitly merged
into an existing one) without losing grains, shares, keyring entries or other
account-scoped resources (M17-21):

- Click **Save your progress** in the guest banner or on the guest account
  page, then log in through any normal path (dev form, email link
  confirmation, LDAP form, invite signup checkbox, or a provider redirect).
  After login the shell shows `#/account/convert` with a preview of what will
  move and any conflicts.
- **Convert** commits every move and deletes the guest account in one
  transaction, revokes the guest's sessions and app capabilities, and records
  one audit row: `account.convert` when the login created the target account,
  `account.merge` when the target pre-existed. **Cancel** keeps you signed in
  to the target account and leaves the guest untouched.
- The target's role never changes: an existing user or admin keeps its role,
  a new invite account keeps the invite role, and a new provider account is a
  visitor. Disabled guests and disabled targets are refused; plain logins
  without the CTA or signup checkbox never merge implicitly.
- Conflict policy is target-wins with permission unions for duplicate keyring
  entries and grants; see [Sharing](sharing.md) for the full move list and
  rules.

## Login methods

- **Dev login** at `/login/dev`: enter a dev name. Useful for testing; the name
  is the credential. Dev accounts have no password. This feature is disabled
  by default (`DEV_LOGIN_ENABLED=false`); set `DEV_LOGIN_ENABLED=true` in
  `/opt/tempest/tempest.conf` or `/admin/settings` to enable it. With it off, `/login/dev`
  returns 404 and the shell hides the dev login form.
- **Email** when SMTP is configured: enter an email address on the login page
  and open the emailed login link (`/login/email/<token>`). The link opens a
  confirmation page; clicking the button there logs you in. The link is
  single-use and expires.
- **Google / GitHub OAuth** when the client id and secret are configured:
  buttons appear on the signup/login pages. Callback URLs are
  `<OAUTH_REDIRECT_BASE or BASE_URL>/login/{google,github}/callback` and must
  match the provider registration exactly. The OAuth settings are
  restart-required.
- **Generic OpenID Connect** when `OIDC_ENABLED=true` and the issuer, client id,
  client secret and redirect base are configured: the provider's discovery
  document (`<OIDC_ISSUER_URL>/.well-known/openid-configuration`) supplies the
  authorization, token, userinfo and JWKS endpoints unless the explicit
  `OIDC_*_ENDPOINT` settings are set. The callback URL is
  `<OAUTH_REDIRECT_BASE or BASE_URL>/login/oidc/callback`. ID tokens are
  verified against the provider's JWKS (`iss`, `aud`, `exp`, `nbf` and the
  nonce are checked), and only a verified email claim may link to an existing
  account. Credentials are stored as `<issuer>|<sub>`; no provider tokens are
  stored. `OIDC_DISPLAY_NAME` sets the button label. All OIDC settings are
  restart-required; missing or invalid settings disable the provider with one
  startup warning.
- **LDAP** when `LDAP_ENABLED=true` and `LDAP_URL`, `LDAP_BASE_DN` (plus the
  other `LDAP_*` settings) are configured: `/login/ldap` (linked from the login
  and signup pages) renders a username/password form. Each login binds to the
  directory with the submitted password and discards it; only the user's DN is
  stored as a `ldap` credential. TLS is mandatory (`ldaps://` or
  `LDAP_STARTTLS=true`) unless `LDAP_ALLOW_INSECURE=true` is set explicitly,
  which logs one startup warning; certificates are verified against the system
  roots. A directory outage prevents LDAP login (the failure is generic and
  does not reveal directory errors). All LDAP settings are restart-required;
  missing or invalid settings disable the provider with one startup warning.
- **SAML 2.0** when `SAML_ENABLED=true` and the IdP configuration is complete
  (`SAML_IDP_METADATA_URL`/`SAML_IDP_METADATA_FILE`, or the explicit
  `SAML_IDP_ENTITY_ID` + `SAML_IDP_SSO_URL` + `SAML_IDP_CERT` triple):
  `/login/saml` starts an SP-initiated, signed AuthnRequest and the IdP posts
  the response to `<BASE_URL>/login/saml/callback`. The SP metadata document
  is served at `<BASE_URL>/saml/metadata` on the root host only; register it
  with the IdP. The SP signing key and certificate are persisted at
  `<localstatedir>/sandstorm/saml-sp.key` (mode 0600) so the metadata stays
  stable across restarts. Only the HTTP-Redirect SSO endpoint is used.
  Signatures are mandatory: the Response and its single Assertion are checked,
  an unsigned assertion is rejected even when the Response is signed, and
  encrypted assertions are not supported. `Destination`, `InResponseTo`,
  `Audience`, `Issuer`, `NotBefore`/`NotOnOrAfter`, and `IssueInstant` are
  validated; clock skew is bounded at 2 minutes and the maximum issue delay is
  5 minutes. Each AuthnRequest ID is stored server-side for 10 minutes and
  consumed once before validation, so a replayed response is refused. The
  `RelayState` must equal the sealed state value; the invite token comes only
  from that sealed state cookie, never from an IdP-supplied `RelayState` or
  form field. Credentials are stored as `saml` with the scoped id
  `<IdP entityID>|<subject id>`, where the subject id is `SAML_NAMEID_ATTR` or
  the assertion's NameID (transient NameIDs are rejected). A signed
  assertion's email attribute is authoritative for account linking. All SAML
  settings are restart-required; missing or invalid settings disable the
  provider with one startup warning, and an enabled configuration or metadata
  failure writes a `saml.config` audit row and log entry (never a certificate
  or private key).

### Group-to-role mapping (LDAP and SAML)

`/admin/ldap` edits mappings from directory/IdP group values (`LDAP_GROUPS_ATTR`
or `SAML_GROUPS_ATTR` values, matched exactly, often full DNs) to Tempest
roles. Precedence:

- The highest matching role wins.
- A mapping to `admin` is **not** effective until an admin confirms it once on
  `/admin/ldap`; deleting or re-adding the mapping requires a new confirmation.
  Confirmations and every directory/IdP-driven role change are written to the
  audit log (`ldap.role` or `saml.role`).
- Group membership is refreshed at every login. A login with no matching
  mapping sets the account's role to `visitor`, so removing a user from a
  directory/IdP group demotes them on their next login. The last enabled admin
  is never demoted automatically: the login succeeds and keeps the `admin`
  role, with a warning and an audit row.
- An invite's role is used on creation (a mapped role may raise it, never
  lower it); unmapped new accounts get the invite's role or `visitor`.

See [Configure](configure.md) for the SMTP, OAuth, OIDC, LDAP and SAML
settings.

## Invites

Invites are single-use signup links. Each has a role, an optional note, an
optional email address, and an optional expiry (the CLI default is 7 days; 0
means never). The token is shown once; only its hash is stored.

Create one from the CLI, for the bootstrapping admin or automation:

```sh
sudo -u sandstorm env BASE_URL=https://tempest.example.com ./_build/tempest-make-invite --role admin
```

Flags for `./_build/tempest-make-invite` are `--role visitor|user|admin`
(default `user`), `--email ADDRESS`, `--note TEXT`, and `--expiry-days N`
(default 7, 0 = never). The command prints the `/signup/<token>` URL; that URL
is the only copy of the token.

Admins can also create and revoke invites at `/admin/invites`. If SMTP is
configured, creating an invite with an email address also sends the link (in
demo mode email is disabled and the link is shown for manual copying). Revoking
an unused invite makes its link stop working; an already-used invite is marked
used.

An invite link accepts a dev name on the signup form, or the invitee can
continue with a configured login provider (Google, GitHub, generic OIDC, LDAP,
or SAML) with `?invite=` carried through the login state. An existing account
signing in with a provider is linked by a verified email address when the email
matches another credential; otherwise a new account is created with the
invite's role.

## Creating an account directly

For development or recovery, `tempest-make-user` inserts an account and a login
credential directly into the database:

```sh
./_build/tempest-make-user --type email --id alice@example.com --role user
./_build/tempest-make-user --type dev --id 'Alice Dev Admin' --role admin
```

`--role` accepts `visitor`, `user`, or `admin`. For email accounts, the user
signs in through the email login link; for dev accounts, through `/login/dev`
with the same name. The binary is built into `_build/` by `make` and is not
installed by `make install`.

For manual testing, `tempest-dev-login` (also built into `_build/`, not
installed) lists accounts with their roles and login credentials, and mints a
login link or session cookie for a chosen account:

```sh
./_build/tempest-dev-login list
./_build/tempest-dev-login token alice@example.com
./_build/tempest-dev-login token -cookie id_bob
```

`token` prints a single-use `/login/email/<token>` link when the account has
an email login credential; otherwise (or with `-cookie`) it inserts a live
session and prints the `sandstorm-user-session` cookie value. The `ACCOUNT`
argument may be an account id, email address, login credential name (such as
a dev name), display name, or handle.

## Administering users

Admins use `/admin` (linked from the shell's Administration nav item):

- **Users** (`/admin/users`): search by exact email or handle, or by prefix for
  role user and above; change a role, disable or enable an account, or delete
  an account. Disabling blocks new logins and revokes all existing sessions
  immediately. Role changes apply to the target's next page load/session check;
  an open `AdminSession` call re-reads the role immediately.
- **Delete user:** deleting offers two modes. **Transfer** moves the account's
  grains to the acting admin; **delete** permanently purges the account's grains
  (stopping containers first). Deleting also removes credentials, sessions,
  keyring entries, grants in both directions, organization memberships, and
  user-keyring sturdyRefs, and clears attribution on audit/settings rows and
  invites (the invites themselves are kept). Deleting refuses while grains
  remain unless you choose a grain mode.
- **Audit log** (`/admin/audit`): every administrative mutation is recorded
  with the actor, action, target, and detail. Entries older than one year are
  removed by the hourly maintenance purge; the one-year retention is fixed and
  not configurable. Admin forms require a per-session CSRF token.
- **Settings** (`/admin/settings`): effective configuration, source, live
  edits, and an SMTP test (see [Configure](configure.md)).
- **Apps** (`/admin/apps`): installed packages, grain counts, uninstall.

## Organizations

An organization groups accounts by a single verified email domain (for release
1, one domain per organization; matching is exact and case-insensitive, so
`a@sub.example.com` does not match `example.com`).

- **Membership** is derived from verified email addresses: the `email` login
  credential, or a provider-verified email applied at login. Membership is
  synced at every login and backfilled for existing accounts at server startup.
  A provider-only account joins on its next login. Removing a member in the
  admin page records the removal and prevents the next login from re-adding
  them; they keep their own grains and receive no automatic grant changes.
- **Disallow outside collaboration:** when enabled on an organization, a grain
  owned by a member cannot be granted to a non-member, sharing links cannot be
  created for it, and links minted earlier stop redeeming for non-members
  (checked at redemption). Guests are never members, so they get a "log in to
  continue" refusal under this policy.
- **Branding and terms:** admins upload a logo and splash image and set terms
  of service / privacy policy URLs for the organization (`/admin/orgs`). The
  public routes `/org/logo` and `/org/splash` serve the images; the signup and
  dev-login pages show them when the invitee's email domain or an `?org=` hint
  identifies the organization. Branding files live under
  `<localstatedir>/sandstorm/orgs/`.
- **Org admins:** a server admin can designate an account as an organization
  admin on that organization's `/admin/orgs/{id}` page. An org admin manages
  that organization's members (remove, or re-add a removed member whose
  verified email still matches the domain), logo/splash, terms/privacy links,
  and outside-collaboration policy, and sees only their organizations at
  `/admin/orgs` and only their organizations' audit entries at `/admin/audit`.
  They gain no server-admin powers: changing an organization's name or domain,
  creating or deleting organizations, designating org admins, changing server
  roles, managing apps or settings, and viewing other organizations remain
  server-admin only. Removing an org admin designation never deletes the
  account or its grains, and membership stays derived from verified email
  domains (there is no manual add of an unverified member). Server admins
  retain full access to every organization.

Existing accounts are matched on the next login/startup backfill; changing an
organization's domain does not retroactively remove existing members, and only
new logins are matched against the new domain. See the parity notes in
[Migrate from Sandstorm](migrate-from-sandstorm.md) for how imported organizations
map.