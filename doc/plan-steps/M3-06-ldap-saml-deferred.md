# M3-06 - LDAP and SAML 2.0 (DEFERRED - do not implement before v1.0.0)

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.6
Status: **deferred by decision 5 (2026-12-11)**
Size: deferred (not in the first release)
Depends on: M3-04
Blocks: nothing

## Why this file exists

The plan lists LDAP and SAML as M3 work. LDAP was deferred out of the first
release (decision 5) and later implemented as **M17-02**; SAML remains deferred
and is planned as **M17-03**. This file keeps the original design constraints
and the library notes for SAML.

This file records the design constraints so that when the work is scheduled it
does not require re-deriving them, and so nobody implements it early by mistake.

**Do not start this step before v1.0.0 ships.** If a deployment requires SSO for
the first release, stop and raise it - it changes the M3 estimate from 2 steps
to 4 and needs an explicit decision.

## What the framework already gives you

`M3-04` defines `auth.Provider` with `LoginURL`/`HandleCallback` and a registry.
`installAuthRoutes` installs exactly `GET /login/<type>` and
`GET /login/<type>/callback`; a provider with its own form (LDAP) must get that
form route either by extending `installAuthRoutes` with an optional
`FormPath()`, or by registering the form under a different path the provider
owns. Both LDAP and SAML fit the interface, with caveats:

- LDAP is not a redirect flow: the user submits a username/password form to us
  and we bind to the directory. Model it as a provider whose `LoginURL` returns
  the path of a form route the provider registers itself; `HandleCallback` does
  the bind. The `State`/PKCE machinery is present but unused.
- SAML is a redirect flow with its own request-id replay protection; use the
  `state` cookie for the `RelayState` and a separate signed `AuthnRequest` id
  store. Do not reuse PKCE.

## Design constraints to preserve when implementing

R1. **Credentials, not sessions, are the mapping.** `credentials(type='ldap',
   scopedId=<dn or uid>)`; never store passwords. Bind per login, discard.
R2. **Attribute mapping is configuration**, not code: `LDAP_ATTR_EMAIL`,
   `LDAP_ATTR_DISPLAY_NAME`, `LDAP_ATTR_GROUPS`; SAML equivalents for
   `NameID`, `email`, `displayName`, `groups`.
R3. **Group -> role mapping** is a table (`groupRoleMap(group TEXT, role TEXT)`)
   editable in the admin panel (`M3-07`), with the highest matching role
   winning. Unmapped users get `visitor` (or the invite's role, `M3-02`).
R4. **TLS is mandatory** for LDAP (`ldaps://` or StartTLS) and SAML; refuse
   plaintext binds unless `LDAP_ALLOW_INSECURE=true` is set explicitly, and log
   a warning at startup.
R5. **No auto-provisioning of admins.** A group mapping to `admin` requires the
   admin to confirm it in the UI once, and is logged to the audit log.
R6. **SAML**: validate `InResponseTo`, `Destination`, `Audience`, `NotBefore`/
   `NotOnOrAfter`, and the signature over the assertion (not just the response).
   Reject unsigned assertions even if the response is signed.
R7. **Logout**: SAML single logout is optional; LDAP has none. Local logout
   (`M3-01`) must always work.

## Library choices (for when it is scheduled)

- SAML: `github.com/crewjam/saml` (widely used, supports SP-initiated flows and
  metadata generation).
- LDAP: `github.com/go-ldap/ldap/v3` (direct bind, no ORM).

Both add a dependency and a CVE surface; pin versions and add them to
`make update-deps`.

## Definition of done (when scheduled)

Not applicable now. The gate for starting this work is: v1.0.0 shipped, and a
named deployment requires it.
