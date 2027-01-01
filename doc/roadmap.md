This document contains a high-level roadmap for tempest development.

Step-by-step status lives in `doc/plan-steps/00-index.md`; keep this file in
sync with that index (and `doc/develop/api-compat.md` for app-facing gaps)
whenever a plan step lands or is added.

# Current status

The M19 best-practices review follow-up series (`M19-01`, implemented) comes
from the 2027-01-01 review of commit `a52f064`: it removed the unreferenced
legacy `spk` pkgdef emitter in `pkg/exp/spk` (and its private template), which
carried a `0644` directory mode and an unchecked close in dead code, and added
a guard test against its return. The
other findings of that review are Medium/Low and recorded in the report at
`~/Documents/projects/tempest-best-practices-review-2027-01-01.md`; see
"M19 Best-practices review follow-ups" in the plan index.

The M18 database concurrency and observability series (`M18-01` through
`M18-06`) follows the SQLite architecture review at commit `09a73b8`:
immediate write transactions and uniform busy retry (`M18-01`, implemented),
bounded bulk maintenance writes (`M18-02`, implemented), missing indexes with
a query-plan gate (`M18-03`, implemented), audit log retention purge (`M18-04`, implemented), database
contention metrics in `tempest stats` (`M18-05`, implemented), and SQLite dialect
quarantine with portability notes in `doc/develop/database.md` plus the dialect
gate (`M18-06`, implemented). SQLite stays the application database; no
engine switch is planned.

The M17 Sandstorm parity completion series (`M17-01` through `M17-29`) is
implemented: `M17-01` (generic OpenID Connect login provider),
`M17-02` (LDAP login and group-to-role mapping), `M17-03` (SAML 2.0 login),
`M17-04` (inbound email addresses and mailbox model), `M17-05` (inbound
SMTP delivery and grain mail routes), `M17-06` (inbound email shell
controls and admin mail page), `M17-07` (Sandstorm-compatible grain backup
format), `M17-08` (tokenized server-to-server grain transfers with
SSRF-pinned downloads, per-grain restore status and transfer policy settings)
and `M17-09` (grain transfer shell page, per-grain progress with retry, and
the `/admin/transfers` policy page), `M17-10` (idle grain standby with
transparent wake-on-request), `M17-11` (grain standby settings UI, admin
timeout controls and status), `M17-12` (full powerbox provider parity:
provider sessions, create-new/offer/manifest-API sources, quality/specificity
matching), `M17-13` (cross-grain powerbox offers and claim attenuation),
`M17-14` (`SandstormApi.shareCap` membrane), `M17-15` (Identity capability
handoff to app sessions), `M17-16` (prompt revocation of capabilities on
already-open app connections), `M17-17`/`M17-18` (per-view keyring rows and the
multi-view shell list/sharing UI), `M17-19` (legacy ApiSession session type,
legacy WebKey delivery and consumer-side powerbox ApiSession exposure) and
`M17-20` (UDP relay support in the IpNetwork capability), `M17-21` (guest
account conversion and explicit merge) and `M17-22` (Tempest's local `spk` CLI:
init, keygen, listkeys, getkey, pack, verify and unpack), `M17-23` (`spk` dev
proxy, publish and app-index query workflow), `M17-24` (admin system-log
download with single-use tokens at `/admin/logs`), `M17-25`
(organization-scoped administration with org admins, scoped `/admin/orgs` and
`/admin/audit`, member re-add and org-admin designation), `M17-26`
(self-contained signed release bundles, `tempest install`/`tempest uninstall`,
and the default update channel/trusted-key configuration), `M17-27`
(systemd/sysvinit/OpenRC service abstraction, `tempest install-service`, and
bounded log-file fallback for `tempest logs`), and `M17-28` (arm64/aarch64
sandbox seccomp filter and launcher build with architecture-neutral filter
tests), with `M17-29` closing the series via the parity audit and documentation
sync. It covers the remaining self-hosted gaps from the 2026-12-24 comparison:
generic OIDC, LDAP/SAML, inbound email, Sandstorm-format grain backups and
transfers, grain standby, multi-view keyrings, legacy ApiSession, guest
account conversion, admin system-log download, and the parity audit. See
"M17 Sandstorm parity completion" in the plan index; the design choices
recorded in `design_choices.md` are already applied to the step files.

All milestones in `doc/plan-steps/` through M18 are implemented; M19 has one
planned step (`M19-01`), and the other remaining items are listed under
"Remaining and deferred" below. The M16 accessibility audit
fix series (`M16-01` through `M16-06`) is implemented: it covers the
accessibility review of commit `763b228` — document language/viewport,
landmarks, skip link, route announcement and headings (`M16-01`), form labels
and keyboard submission (`M16-02`), live regions, row-action names and modal
background `inert` isolation (`M16-03`), admin-template accessibility
(`M16-04`), non-text contrast tokens and gate (`M16-05`), and the shell
label/heading regression gates with the recorded audit
(`M16-06`). The M12 JavaScript web client
migration shipped the no-dependency JavaScript shell under
`internal/server/embed/shell/` and removed the Go/WASM shell and its build
tooling. The M13 security audit hardening series (`M13-01` through `M13-09`) is
implemented: root-host Origin gate, CSRF-protected POST grain backup,
sandboxed SVG app/market icons, login-email rate limits, `?lang=` open
redirect fix, email-login CSRF confirmation, install-by-URL SSRF policy,
request body read deadlines and bounded restore uploads, and rate-limiter
eviction. The M14 security audit follow-up series (`M14-01` through `M14-05`)
is implemented: `M14-01` (deferred backup-download blob cleanup), `M14-02`
(streaming hidden-form backup download), `M14-03` (longer package-upload
body budget), `M14-04` (documented default-off opt-in for private-network
install-by-URL) and `M14-05` (one concurrent restore upload per account
alongside the global cap). The M15 HTTP/3 and QUIC series is implemented:
`M15-01` adds the opt-in UDP/QUIC listener on `HTTPS_PORT`
(`HTTP3_ENABLED`, default off, restart-required, shared TLS certificate path
and graceful-shutdown wiring); `M15-02` advertises HTTP/3 with `Alt-Svc` on
direct TLS responses, rejects `/_capnp-api` WebSocket upgrades over HTTP/3
with a clear 400 before any session side effect, and covers the handler chain
and wrappers over real HTTP/3 (including the 60 s request-body read deadline);
`M15-03` adds the end-to-end HTTP/3 journey over a real UDP socket and
certificate, certificate-rotation coverage, settings/config tests and the
operator documentation (`doc/tls.md` "HTTP/3 and QUIC",
`doc/troubleshoot.md`). The server
keeps serving HTTP/2 and HTTP/1.1 over TLS and HTTP/1.1 in plaintext on the
TCP listeners, plus opt-in HTTP/3 over QUIC; configuration details are in
`doc/configure.md`.
The sections below summarize the areas rather than tracking individual
checkboxes.

# App platform/APIs

Implemented app-facing platform features (see `doc/develop/api-compat.md`):

- Grain lifecycle: create, rename, trash, restore, permanent delete/purge,
  restart, app update (including app-ID replacements), backup download/restore,
  per-user app ownership, app uninstall and metadata UI.
- Sharing: link sharing tokens, named account grants, visitor sessions,
  permission resolution/enforcement, organizations and domain policy.
- Identity/session: profile fields, identity IDs, tab IDs, session revocation,
  logout, email login, OAuth (Google/GitHub), generic OIDC login, LDAP login,
  SAML 2.0 login, invites and signup.
- Powerbox: offer path, request path over keyring grains, platform IP network
  capability request, saved capability view/revoke on the grain settings page.
- Capability lifecycle: open/close/save/restore/drop/deleted views, `shareView`,
  `shareCap` (in-memory revocable membrane; no persisted row).
- Scheduling, activity feed, notifications, email digests, email from apps.
- WebDAV: all `web-session.capnp` HTTP methods, including `PROPFIND`,
  `PROPPATCH`, `MKCOL`, `COPY`, `MOVE`, `LOCK`, `UNLOCK`, and `ACL`.
- Network: IP network capability over TCP and UDP with per-grain limits, policy
  checks, and audit logging.
- Publishing and tokens: static public sites from `/var/www`, API tokens
  (grain-scoped or account-wide, host or bearer delivery).
- Market: signed app index and opt-in Sandstorm App Market index, install,
  update, reinstall, install-by-URL.
- Sandbox resources: cgroup v2 memory/CPU/PID limits, disk quotas, Cap'n Proto
  message limits, sandbox hardening, and x86_64 plus arm64/aarch64 seccomp
  allowlists with architecture-neutral filter tests.

Known app-facing gaps (tracked in `doc/develop/api-compat.md`):

- Generic `SessionContext.request` (unimplemented by design) and cross-grain
  powerbox offers are unsupported; consumer-side HTTP exposure of `ApiSession`
  is implemented (provider-side dispatch in M17-12, save/restore bridge flow in
  M17-19), while legacy WebKey delivery (`Basic`, `/.sandstorm-token/`) stays
  behind the default-off `API_TOKEN_LEGACY_AUTH` setting and legacy share-link
  WebKeys and query-string tokens are unsupported.
- Powerbox claim attenuation is partial and mints no SturdyRef; apps persist
  with `SandstormApi.save`.
- No contact picker/powerbox Identity source: apps receive the acting user's
  `Identity` capability in `UserInfo.identity`, so they can mention identities
  they were handed but cannot enumerate other accounts.
- Guest-to-account conversion (`convertAnonymous`/`mergeAccounts`).

# User interface

- Accessibility and responsive layout are in place (M7-03b) and the JavaScript
  shell gates run in `scripts/run-js-tests.sh` (M12-20); keep following
  the guidance in `doc/develop/accessibility.md`.
- Internationalization: shared catalog across the JavaScript shell and
  server-rendered pages, string extraction/CI gate, locale negotiation
  (M7-03a, M12-20). Only the English catalog ships today; adding a locale is
  one JSON file.
- Styling: palette, dark mode, and contrast checks are in place.
- Client: no-dependency plain ES modules embedded by the Go server with a
  session-authenticated JSON/SSE bridge (M12); no npm install, bundler or
  WASM module.

# User features

Implemented: install/update/uninstall apps, create/delete/restore/backup grains,
sharing and sharing links, market browsing, API tokens, published sites,
organizations, profile editing.

# Administrative features

Implemented: HTTPS setup (self-signed, explicit certs, ACME DNS-01 with lego),
user management, invites, admin apps/settings/SMTP test, organizations and
branding, organization-scoped org admins (M17-25), audit log.

# Remaining and deferred

- M3-06 LDAP/SAML login: both implemented (LDAP in M17-02, SAML 2.0 in
  M17-03; email links, Google/GitHub OAuth and generic OIDC also exist).
- M6-04 inbound email: implemented through M17-04 (addresses/storage) and
  M17-05 (SMTP delivery, MIME parsing, fetch/read/delete routes, and
  `HackEmailSession` delivery) and M17-06 (grain mailbox shell panel and
  `/admin/mail` status/policy page).
- M6-07 payments / hosted market / Oasis: out of scope.
- M7-02 hosted CI workflows: postponed; local `make check`, `scripts/ci-lint.sh`
  and the privileged/e2e scripts remain.
- Longer-term project goals from the README: support for init systems and
  operating systems beyond systemd and Linux. (The lighter front end goal was
  addressed by the M12 JavaScript shell; ARM64/aarch64 Linux support landed in
  M17-28.)
